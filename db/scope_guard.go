package db

// 任务资产范围的归属校验。
//
// 背景（真实事故）：任务打到别的网站上去了。
//
//   worker 访问主站 → 页面里有第三方资源（min.io 的 JS、CDN、外链文档）
//   → worker 顺手看一眼 → insert_assets 登记 → AddAutoScope 无条件写入范围
//   → planner 看到"新资产" → 派意图去打
//   → 雪球，几十轮后主目标早被忘掉
//
// 实测三个任务：607 的 auto 范围 24 条（基线只有 cc.v6x8.com 一条），
// 其中混进了 play.min.io；614 auto 161 条 / 基线 4 条；616 auto 157 条 / 基线 1 条。
//
// 修法：自动入范围必须**归属于基线**。基线 = 该任务里 source 为 agent/manual
// 的那几条（用户在界面上填的、或创建任务时 seed 出来的），它们不受 auto 污染。
// 归属关系只有三种：
//   1. 域名同根域（admin.v6x8.com ⊂ v6x8.com）
//   2. IP 落在基线网段里
//   3. 域名等于基线域名
// 不满足就**直接丢弃**，不写范围 —— 对应资产仍然留在 assets 表里
// （worker 可以引用它做情报分析），但不会被当成攻击目标。

import (
	"log"
	"net"
	"os"
	"strings"
)

// publicHostSuffixes 是常见的"第三方基础设施"根域。即使某个任务真的把这类域
// 写进了基线（比如用户就是要测 MinIO 本身），自动扩展时也跳过 —— 从它们身上
// 顺手牵出来的外链几乎不可能是目标资产。
//
// 只收那些「一定是公共设施、绝不可能是客户自己资产」的。像 cloudflare.com
// 这种要谨慎：客户可能真有 CF 代理的站，但 client 资产是自己的域名而不是
// cloudflare.com 本身，所以列在这里是安全的。
var publicHostSuffixes = []string{
	// 对象存储 / 静态资源
	"min.io", "amazonaws.com", "aliyuncs.com", "myqcloud.com", "qiniucdn.com",
	"bcebos.com", "jdcloud-oss.com", "upyun.com", "cloudfront.net",
	// 代码托管 / 文档
	"github.com", "githubusercontent.com", "gitlab.com", "gitee.com",
	"readthedocs.io", "npmjs.com", "npmjs.org", "pypi.org", "golang.org",
	"mozilla.org", "w3.org", "schema.org", "json-schema.org",
	// CDN / 前端库
	"cdnjs.cloudflare.com", "jsdelivr.net", "unpkg.com", "bootstrapcdn.com",
	"googleapis.com", "gstatic.com", "fontawesome.com",
	// 分析 / 追踪 / 广告
	"google-analytics.com", "googletagmanager.com", "doubleclick.net",
	"facebook.net", "hotjar.com", "sentry.io", "segment.io",
	// 通用大厂
	"google.com", "microsoft.com", "apple.com", "adobe.com", "oracle.com",
	"cloudflare.com", "akamai.net", "fastly.net",
	// 证书 / 时间等基础设施
	"letsencrypt.org", "digicert.com", "sectigo.com",
}

// isPublicHost 判断一个域名是否属于公共基础设施。
func isPublicHost(domain string) bool {
	d := strings.ToLower(strings.TrimSpace(domain))
	if d == "" {
		return false
	}
	for _, suf := range publicHostSuffixes {
		if d == suf || strings.HasSuffix(d, "."+suf) {
			return true
		}
	}
	return false
}

// baseScopes 取该任务的基线范围（非 auto 的那些）。
//
// 只有 agent / manual 算基线：前者是创建任务时 seed 出来的目标站点，
// 后者是用户在界面上手填的。auto 是自己长出来的，不能拿它当判据。
func (s *AssetStore) baseScopes(taskID int64) ([]TaskScope, error) {
	rows, err := s.db.Query(`
SELECT id, task_id, kind, COALESCE(domain,''), COALESCE(net::text,''), COALESCE(source,'')
FROM task_scope
WHERE task_id=$1 AND source IN ('agent','manual')`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TaskScope, 0, 8)
	for rows.Next() {
		var ts TaskScope
		if err := rows.Scan(&ts.ID, &ts.TaskID, &ts.Kind, &ts.Domain, &ts.Net, &ts.Source); err != nil {
			return nil, err
		}
		out = append(out, ts)
	}
	return out, rows.Err()
}

// scopeBases 从 TaskScope 里抽出可比较的判据。
type scopeBases struct {
	roots map[string]bool // 根域
	nets  []*net.IPNet    // 网段
	ips   map[string]bool // 单个 IP
}

func loadScopeBases(bases []TaskScope) scopeBases {
	sb := scopeBases{roots: map[string]bool{}, ips: map[string]bool{}}
	for _, b := range bases {
		switch b.Kind {
		case "root_domain":
			if root := rootDomainOf(b.Domain); root != "" {
				sb.roots[root] = true
			}
		case "subdomain":
			// 子域基线 → 它的根域也认可（测 cc.v6x8.com 时顺手发现
			// api.v6x8.com 是正常的横向，不算跑偏）
			if root := rootDomainOf(b.Domain); root != "" {
				sb.roots[root] = true
			}
			if d := strings.ToLower(DomainKey(b.Domain)); d != "" {
				sb.ips["host:"+d] = true
			}
		case "ip":
			if n := parseCIDR(b.Net); n != nil {
				sb.nets = append(sb.nets, n)
			}
		case "cidr":
			if n := parseCIDR(b.Net); n != nil {
				sb.nets = append(sb.nets, n)
			}
		}
	}
	return sb
}

// belongs 判断一个新发现的域名/IP 是否归属于基线。
func (sb scopeBases) belongs(domain, ip string) bool {
	if d := strings.ToLower(strings.TrimSpace(domain)); d != "" {
		if sb.ips["host:"+DomainKey(d)] {
			return true
		}
		if root := rootDomainOf(d); root != "" && sb.roots[root] {
			return true
		}
	}
	if ipAddr := strings.TrimSpace(ip); ipAddr != "" {
		if parsed := net.ParseIP(ipAddr); parsed != nil {
			for _, n := range sb.nets {
				if n.Contains(parsed) {
					return true
				}
			}
		}
	}
	return false
}

func parseCIDR(s string) *net.IPNet {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if _, n, err := net.ParseCIDR(s); err == nil {
		return n
	}
	if ip := net.ParseIP(s); ip != nil {
		bits := 32
		if ip.To4() == nil {
			bits = 128
		}
		return &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}
	}
	return nil
}

// rootDomainOf 取注册域（example.co.uk → example.co.uk，a.b.example.com → example.com）。
//
// 不追求完美 PSL：只处理常见后缀（两级后缀表 + 单级），够用来判断"同根域"。
func rootDomainOf(host string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimSuffix(h, ".")
	if h == "" || net.ParseIP(h) != nil {
		return ""
	}
	parts := strings.Split(h, ".")
	if len(parts) < 2 {
		return h
	}
	// 常见二级后缀：co.uk / com.cn / net.cn / org.cn / gov.cn / com.hk / co.jp 等
	if len(parts) >= 3 {
		two := parts[len(parts)-2] + "." + parts[len(parts)-1]
		switch two {
		case "co.uk", "com.cn", "net.cn", "org.cn", "gov.cn", "com.hk", "com.tw",
			"co.jp", "com.au", "co.kr", "com.br", "co.in", "com.sg", "com.my":
			return strings.Join(parts[len(parts)-3:], ".")
		}
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

// AssetOutOfScope 是一条"越界资产"摘要，供上层拒绝派发时展示。
type AssetOutOfScope struct {
	ID     int64
	Type   string
	Domain string
	IP     string
}

// AssetsOutsideScope 返回给定资产里**不属于该任务基线**的那些。
//
// 这是 scope_guard 的第二道：autoScopeAllowed 只管"要不要写进 task_scope"，
// 但 planner 仍可以 add_intent(asset_ids=[出界资产]) 把活派给 worker ——
// 资产图是全局共享的，出界资产照样在 assets 表里看得见。派发端必须再查一次，
// 否则漂移照样能复现（审计报告 P0）。
//
// 任务没有基线时返回空（保持老行为：这类任务本来就靠 worker 自己摸范围）。
// debugScopeGuard 是排障开关（环境变量 ARTEX_SCOPE_DEBUG=1 打开）。
var debugScopeGuard = os.Getenv("ARTEX_SCOPE_DEBUG") == "1"

func (s *AssetStore) AssetsOutsideScope(taskID int64, assetIDs []int64) ([]AssetOutOfScope, error) {
	if taskID <= 0 || len(assetIDs) == 0 {
		return nil, nil
	}
	// 用 TaskScopeExpanded 而不是 baseScopes：后者只取 source IN
	// ('agent','manual')，看不见 kind=company 那一行展开出来的资产面。
	//
	// 后果是不对称：/api/.../scope（scopeRulesFromRows）走 TaskScopeExpanded，
	// 认为关联公司的资产在范围内；而这里的派发闸用 baseScopes，认为不在 ——
	// 于是 graph_overview 展开出的公司资产在 add_intent 时被误拦
	// （实测 TestGraphOverviewExpandsAssociatedCompanyScope 就是这么挂的）。
	bases, err := s.TaskScopeExpanded(taskID)
	if err != nil {
		return nil, err
	}
	if len(bases) == 0 {
		return nil, nil
	}
	sb := loadScopeBases(bases)
	if debugScopeGuard {
		log.Printf("[scope-debug] task %d bases=%d roots=%v nets=%d", taskID, len(bases), sb.roots, len(sb.nets))
		for _, b := range bases {
			log.Printf("[scope-debug]   kind=%s domain=%q net=%q source=%s", b.Kind, b.Domain, b.Net, b.Source)
		}
	}

	assets, err := s.GetByIDs(assetIDs)
	if err != nil {
		return nil, err
	}
	out := make([]AssetOutOfScope, 0, 4)
	for _, a := range assets {
		host := a.Domain
		ip := a.IP
		if isPublicHost(host) {
			out = append(out, AssetOutOfScope{ID: a.ID, Type: a.Type, Domain: host, IP: ip})
			continue
		}
		if !sb.belongs(host, ip) {
			out = append(out, AssetOutOfScope{ID: a.ID, Type: a.Type, Domain: host, IP: ip})
		}
	}
	return out, nil
}

// ScopeBelongsToBase 判断一条「准备加进 task_scope 的条目」是否归属于现有基线。
//
// 用途：add_task_scope 是 planner 主动扩大范围的工具。它写的是 source='agent'，
// 而 agent 行正是 autoScopeAllowed 认定的「可信基线」—— 等于 planner 可以
// 自己给自己发通行证（审计报告 P1#1）。
//
// 处理：同根域的子域（admin.x.com 之于 x.com）本来就在基线覆盖内，直接放行；
// 跨根域 / 跨网段 的扩展走 pending_scope 人工审批，批准后由人工以
// source='manual' 写入，这才是真正的基线。
func (s *AssetStore) ScopeBelongsToBase(taskID int64, kind, value string) bool {
	if taskID <= 0 {
		return false
	}
	bases, err := s.baseScopes(taskID)
	if err != nil {
		return false // 读不到基线 → 保守，走审批
	}
	if len(bases) == 0 {
		// 没有基线：这是任务的**第一次**划定范围。
		//
		// seed 只创建站点、不写 task_scope（server.go:2002 那条日志就是它
		// 解析失败时的提示），所以基线严格来说是 planner 第一次调
		// add_task_scope 时建立的。这里必须放行 —— 否则新任务永远建不了
		// 基线，后面所有归属校验都无参照，整个任务卡死。
		return true
	}
	sb := loadScopeBases(bases)

	switch kind {
	case "root_domain", "subdomain":
		return sb.belongs(value, "")
	case "ip", "cidr":
		ip := value
		if i := strings.IndexByte(ip, '/'); i >= 0 {
			ip = ip[:i]
		}
		return sb.belongs("", ip)
	case "company", "icp", "keyword":
		// 这三类无法用域名/网段直接比对，一律走审批。
		return false
	}
	return false
}
