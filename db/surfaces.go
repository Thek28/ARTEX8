package db

import (
	"fmt"
	"strings"
)

// 发现页左侧「攻击面」分类：把自由填写的 vulnclass 归到一组稳定的运营视角类别。
// 规则顺序有意义（先匹配先归属）：authz 必须排在 auth 前，否则 "unauthorized"
// 会先命中 "auth" 被算成认证面。
var findingSurfaceRules = []struct {
	Key      string
	Label    string
	Patterns []string
}{
	{"authz", "授权面（越权）", []string{"unauthorized", "unauth", "idor", "privilege", "access-control", "authz", "permission", "bola", "bfla", "越权", "未授权"}},
	{"auth", "认证面", []string{"auth", "login", "password", "credential", "brute", "session", "token", "jwt", "oauth", "sso", "mfa", "2fa", "captcha", "认证", "登录", "口令", "验证码"}},
	{"injection", "注入面", []string{"sql", "inject", "cmdi", "command", "rce", "exec", "ssti", "template", "xxe", "ldap", "nosql", "deserial", "代码执行", "命令执行", "注入"}},
	{"file", "文件面", []string{"file", "upload", "lfi", "traversal", "download", "path", "文件", "上传", "遍历", "下载", "读取", "写入"}},
	{"request", "请求面", []string{"ssrf", "csrf", "smuggl", "host-header", "crlf", "request", "redirect", "waf", "bypass", "evasion", "绕", "请求", "重定向", "绕过"}},
	{"cache", "缓存与 CDN", []string{"cache", "cdn", "poison", "deception", "缓存"}},
	{"logic", "业务逻辑", []string{"logic", "race", "price", "payment", "order", "coupon", "refund", "业务", "逻辑", "支付"}},
	{"api", "接口与文档面", []string{"api", "graphql", "swagger", "openapi", "docs", "actuator", "接口", "文档"}},
	{"client", "前端与客户端面", []string{"xss", "cors", "clickjack", "prototype", "dom", "front", "client", "前端", "客户端", "浏览器"}},
	{"infra", "服务与基础设施面", []string{"info", "leak", "config", "exposed", "redis", "docker", "k8s", "cloud", "service", "infra", "panel", "default", "misconfig", "信息", "泄露", "配置", "服务", "默认"}},
	{"other", "未分类", nil},
}

// FindingSurfaceCount 是「攻击面」卡片的一行。
type FindingSurfaceCount struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

// surfaceKeyFor 返回某 vulnclass 归属的攻击面 key（未知/空 → other）。
func surfaceKeyFor(vulnclass string) string {
	vc := strings.ToLower(strings.TrimSpace(vulnclass))
	for _, r := range findingSurfaceRules {
		for _, p := range r.Patterns {
			if strings.Contains(vc, p) {
				return r.Key
			}
		}
	}
	return "other"
}

// SurfaceKey 返回规则归类的攻击面 key（未命中 = other）。
func SurfaceKey(vulnclass string) string { return surfaceKeyFor(vulnclass) }

// surfaceCounts 把「vulnclass → 条数」聚合成固定顺序的攻击面列表。
// overrides 是模型自动归类结果（vulnclass → surface），优先于关键词规则。
func surfaceCounts(classCounts map[string]int, overrides map[string]string) []FindingSurfaceCount {
	sum := map[string]int{}
	for vc, n := range classCounts {
		surface := surfaceKeyFor(vc)
		if o, ok := overrides[vc]; ok && validSurfaceKey(o) {
			surface = o
		}
		sum[surface] += n
	}
	out := make([]FindingSurfaceCount, 0, len(findingSurfaceRules))
	for _, r := range findingSurfaceRules {
		out = append(out, FindingSurfaceCount{Key: r.Key, Label: r.Label, Count: sum[r.Key]})
	}
	return out
}

// surfaceWhereSQL 用与 surfaceKeyFor 完全相同的规则生成 SQL CASE，保证统计卡片和
// 列表筛选口径一致（规则只在这里定义一次）。arg 是调用方已追加的占位符序号。
func surfaceWhereSQL(arg int) string {
	// 模型自动归类（finding_surface_overrides）优先；没有覆盖才走关键词 CASE。
	var b strings.Builder
	b.WriteString("COALESCE((SELECT o.surface FROM finding_surface_overrides o WHERE o.vulnclass = f.vulnclass), (CASE")
	for _, r := range findingSurfaceRules {
		if r.Key == "other" || len(r.Patterns) == 0 {
			continue
		}
		b.WriteString(" WHEN ")
		for i, p := range r.Patterns {
			if i > 0 {
				b.WriteString(" OR ")
			}
			b.WriteString("lower(COALESCE(f.vulnclass,'')) LIKE '%")
			b.WriteString(strings.ReplaceAll(p, "'", "''"))
			b.WriteString("%'")
		}
		b.WriteString(" THEN '")
		b.WriteString(r.Key)
		b.WriteString("'")
	}
	fmt.Fprintf(&b, " ELSE 'other' END)) = $%d", arg)
	return b.String()
}


// validSurfaceKey 判定模型返回的 key 是否合法。
func validSurfaceKey(key string) bool {
	for _, r := range findingSurfaceRules {
		if r.Key == key {
			return true
		}
	}
	return false
}

// SurfaceOverrides 返回模型自动归类缓存（vulnclass → surface）。
func (d *DB) SurfaceOverrides() (map[string]string, error) {
	rows, err := d.Query(`SELECT vulnclass, surface FROM finding_surface_overrides`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var vc, surface string
		if err := rows.Scan(&vc, &surface); err != nil {
			return nil, err
		}
		out[vc] = surface
	}
	return out, rows.Err()
}

// UpsertSurfaceOverrides 写入/更新自动归类结果（逐条 upsert；未知类型数量很少）。
func (d *DB) UpsertSurfaceOverrides(m map[string]string) error {
	for vc, surface := range m {
		if strings.TrimSpace(vc) == "" || !validSurfaceKey(surface) {
			continue
		}
		if _, err := d.Exec(`
INSERT INTO finding_surface_overrides(vulnclass, surface) VALUES ($1,$2)
ON CONFLICT (vulnclass) DO UPDATE SET surface=EXCLUDED.surface, updated_at=now()`, vc, surface); err != nil {
			return err
		}
	}
	return nil
}

// FindingVulnClassList 返回当前库里所有非空漏洞类型（自动分类器扫描用）。
func (d *DB) FindingVulnClassList() ([]string, error) {
	rows, err := d.Query(`SELECT DISTINCT vulnclass FROM findings WHERE vulnclass <> '' ORDER BY vulnclass`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var vc string
		if err := rows.Scan(&vc); err != nil {
			return nil, err
		}
		out = append(out, vc)
	}
	return out, rows.Err()
}

// SurfaceLabel 返回攻击面 key 的中文名（自动归类的展示/日志用）。
func SurfaceLabel(key string) string {
	for _, r := range findingSurfaceRules {
		if r.Key == key {
			return r.Label
		}
	}
	return key
}
