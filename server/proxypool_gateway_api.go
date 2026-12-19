package server

// 网关型代理池的 HTTP 接口。
//
// 与现有订阅型接口的分工：
//   POST /api/proxy-pool/fetch    订阅型：拉订阅 → 解析节点
//   POST /api/proxy-pool/gateway  网关型：存配置 → 生成 N 个 sid 节点
//
// 两者写入同一份配置，靠 Kind 区分。启用/停用/测速/切换/自动换 IP 全部共用，
// 因为对 mihomo 来说它们都只是"一组节点"。

import (
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
)

// proxyPoolSetGateway 保存网关配置并生成 sid 节点（不启用）。
// upstreamReachable 判断一个代理 URL 现在还能不能真的出网。
// 只看端口有没有人监听是不够的：端口上可能挂着别的服务，或者代理本身连不上外网。
func upstreamReachable(proxyURL string) bool {
	if strings.TrimSpace(proxyURL) == "" {
		return false
	}
	_, ok := probeProxyURL(proxyURL)
	return ok
}

// detectBestUpstream 扫本机常见代理端口，返回最快的一个可用上游。
// 与 proxyPoolDetectUpstream 用同一套探测逻辑（probeProxyURL + commonProxyPorts），
// 区别只是这里不需要把候选列表返回给前端，只要一个能用的。
//
// 为什么需要它：各家代理客户端默认端口不同（Clash 7897 / v2rayN 10808 /
// surge 2080 …），让用户手填一个固定值必然有人撞坑；写死默认值更糟 ——
// 换客户端就全废。这里在本机实际扫一遍，扫到哪个用哪个。
func detectBestUpstream() (string, bool) {
	type hit struct {
		url string
		ms  int64
	}
	var (
		mu   sync.Mutex
		hits []hit
		wg   sync.WaitGroup
	)
	sem := make(chan struct{}, 8)
	for _, port := range commonProxyPorts {
		if portFree(port) {
			continue
		}
		wg.Add(1)
		go func(p int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			u := fmt.Sprintf("http://127.0.0.1:%d", p)
			if ms, ok := probeProxyURL(u); ok {
				mu.Lock()
				hits = append(hits, hit{u, ms})
				mu.Unlock()
			}
		}(port)
	}
	wg.Wait()
	if len(hits) == 0 {
		return "", false
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].ms < hits[j].ms })
	return hits[0].url, true
}

// staticUpstreamOf 从代理池的静态节点里取第一个可用作前置的地址。
// 只认 ST- 前缀（parseStaticLines 生成的），按列表顺序取第一个能拼出 URL 的。
func staticUpstreamOf(p *db.ProxyPool) string {
	if p == nil {
		return ""
	}
	// Static.Upstream 是用户显式填的前置，优先级最高 —— 但只在它真的能用时。
	// 库里的值可能是很久以前的手填残留（比如已废弃的内置前置 17892），
	// 直接返回会让「明明配了静态代理却不生效」，表现跟没配一样。
	if p.Static != nil && p.Static.Upstream != "" && upstreamReachable(p.Static.Upstream) {
		return p.Static.Upstream
	}
	// 从 static.lines 现解析，而不是翻 p.Nodes 里的 ST- 节点。
	//
	// 为什么：节点列表会被 buildGatewayNodes 整体替换（换一批 IP、改节点数），
	// 那时 ST- 节点可能不在列表里了 —— 而 static.lines 是用户的原始配置，
	// 一直在。靠节点列表会出现「配了静态代理却当前置不生效」。
	if p.Static != nil && strings.TrimSpace(p.Static.Lines) != "" {
		scheme := p.Static.Scheme
		if scheme == "" {
			scheme = "http"
		}
		if nodes, _ := parseStaticLines(p.Static.Lines, scheme); len(nodes) > 0 {
			if u := staticNodeURL(nodes[0]); u != "" {
				return u
			}
		}
	}
	for _, n := range p.Nodes {
		if !strings.HasPrefix(n.Name, staticNodePrefix) {
			continue
		}
		if u := staticNodeURL(n); u != "" {
			return u
		}
	}
	return ""
}

func (s *Server) proxyPoolSetGateway(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		Host        string `json:"host"`
		Port        any    `json:"port"`
		Username    string `json:"username"`
		Password    string `json:"password"`
		Duration    any    `json:"duration"`
		NodeCount   any    `json:"node_count"`
		Scheme      string `json:"scheme"`
		Upstream    string `json:"upstream"`
		Account     string `json:"account"`
		Region      string `json:"region"`
		SessionType string `json:"session_type"`
		// 内置前置：ARTEX 自己起 mihomo 跑机场订阅，替掉手填的 127.0.0.1:7897。
		BuiltinUpstream bool `json:"builtin_upstream"`
		// BuiltinUpstreamURL 是机场订阅地址，用指针做三态：
		//   nil    = 这次请求没提它，保留库里已有的（默认行为）
		//   ""     = 显式清空
		//   非空   = 更新
		// 为什么必须三态：网关账密和订阅是两套互不相干的配置。早先这里无条件
		// 赋值，前端保存网关时顺带传了个空串，就把用户填好的订阅地址清掉了 ——
		// 表现是「内置前置突然没了、只能依赖本机 Clash」。
		BuiltinUpstreamURL *string `json:"builtin_upstream_url"`
		// BuiltinUpstreamFilter 是内置前置的节点筛选正则（只保留匹配的节点）。
		// 同样用指针三态：nil = 不动，"..." = 设置，"" = 清空筛选。
		BuiltinUpstreamFilter *string `json:"builtin_upstream_filter"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}

	// 密码留空 = 沿用已保存的。前端拿不到明文密码（后端不返回），
	// 所以「只改地区/节点数」时用户不需要重新输一遍密码。
	prev, _ := pg.GetProxyPool()
	password := body.Password
	if strings.TrimSpace(password) == "" && prev != nil && prev.Gateway != nil {
		password = prev.Gateway.Password
	}

	gw := &db.GatewayConfig{
		Host: body.Host, Username: body.Username, Password: password,
		Scheme: body.Scheme, Upstream: body.Upstream,
		Account: body.Account, Region: body.Region, SessionType: body.SessionType,
		Port: toIntAny(body.Port), Duration: toIntAny(body.Duration),
		NodeCount: toIntAny(body.NodeCount),
	}
	if err := normalizeGateway(gw); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	nodes := buildGatewayNodes(gw)
	if len(nodes) == 0 {
		writeErr(w, 400, "没有生成任何节点")
		return
	}
	// 静态节点保留：网关是兜底池，改它不该把主出口（静态 IP）弄丢。
	if prev != nil {
		var kept []db.ProxyPoolNode
		for _, n := range prev.Nodes {
			if strings.HasPrefix(n.Name, staticNodePrefix) {
				kept = append(kept, n)
			}
		}
		nodes = append(kept, nodes...)
	}

	p, _ := pg.GetProxyPool()
	if p == nil {
		p = &db.ProxyPool{}
	}
	switching := poolKind(p) != db.PoolKindGateway
	p.Kind = db.PoolKindGateway
	p.Gateway = gw
	p.Nodes = nodes
	// 内置前置开关与订阅地址随配置一起存；真正拉起进程在下面（或启用时）。
	p.BuiltinUpstream = body.BuiltinUpstream
	// 订阅地址三态：只有请求里明确带了才动，避免"保存网关顺手把订阅清空"。
	if body.BuiltinUpstreamURL != nil {
		p.BuiltinUpstreamURL = strings.TrimSpace(*body.BuiltinUpstreamURL)
	}
	if body.BuiltinUpstreamFilter != nil {
		p.BuiltinUpstreamFilter = strings.TrimSpace(*body.BuiltinUpstreamFilter)
	}
	if p.BuiltinUpstream && p.BuiltinUpstreamURL != "" {
		// 保存时就拉订阅、起内置前置 —— 不要等代理池"已经在跑"才做：
		// 前置是代理池节点的 dialer-proxy 目标，必须先生效；否则节点按空
		// upstream 生成，等于没有前置，网关照样拒绝大陆 IP。
		if err := s.StartBuiltinUpstream(p); err != nil {
			p.BuiltinUpstreamErr = err.Error()
			log.Printf("[proxy-pool] 内置前置启动失败: %v", err)
		} else {
			// 前置起来后 upstream 已被改成内置端口，网关节点要按新值重建
			p.Nodes = append(keptStaticNodes(p), buildGatewayNodes(p.Gateway)...)
		}
	} else if !p.BuiltinUpstream {
		// 用户关掉了：收掉进程
		builtinUp.Stop()
		p.BuiltinUpstreamPort = 0
		p.BuiltinUpstreamErr = ""
		// 外部前置自愈：手填的 upstream 不可达时，自动扫本机在跑的代理客户端。
		//
		// 不做这一步的后果（真实踩过）：用户在 Clash Verge 上跑 7897，
		// 但配置里还留着上一个客户端/内置前置的 127.0.0.1:17892，结果 50 个
		// 网关节点全部 dialer-proxy 到一个没人监听的端口 —— 节点全 dead，
		// 出口探测报「前置代理不可达」，而界面上的值看起来"填过了"。
		if !upstreamReachable(p.Gateway.Upstream) {
			// 顺序：静态代理 → 本机自动探测。
			//
			// 为什么静态代理优先：用户配静态代理的典型用途就是"当前置跳板"
			// （便宜、稳定、不依赖本机装什么客户端）。先扫本机的话，
			// 机器上恰好开着 Clash Verge 就会被抢走 —— 用户明明配了静态代理，
			// 实际走的却是别的东西，排查时完全看不出来。
			var next string
			if u := staticUpstreamOf(p); u != "" {
				next = u
			} else if best, ok := detectBestUpstream(); ok {
				next = best
			}
			if next != "" && next != p.Gateway.Upstream {
				log.Printf("[proxy-pool] 外部前置 %q 不可达，改用 %s", p.Gateway.Upstream, next)
				p.Gateway.Upstream = next
				// upstream 变了，网关节点要按新值重建（dialer-proxy 指向的
				// ARTEX-UPSTREAM 在 mihomo 配置里由 upstream 生成）
				p.Nodes = append(keptStaticNodes(p), buildGatewayNodes(p.Gateway)...)
			} else {
				log.Printf("[proxy-pool] 外部前置 %q 不可达，静态代理与本机探测均未找到可用项", p.Gateway.Upstream)
			}
		}
	}
	resetBanRotate()
	p.Skipped = nil
	p.LastError = ""
	p.LastFetchAt = time.Now()
	if switching {
		// 从订阅型切过来：订阅地址留着没意义，清掉避免界面混乱
		p.SubscriptionURL = ""
		p.ActiveName = ""
	}
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 网关配置变了，正在跑的话要重建 mihomo 配置
	if poolMgr.running {
		if err := s.startMihomo(p); err != nil {
			p.LastError = err.Error()
			_ = pg.SaveProxyPool(p)
			writeErr(w, 500, err.Error())
			return
		}
		invalidatePoolExit()
	}
	// 回包里的 gateway 同样要脱敏 —— 这条是和 state 并行的第二条泄露路径，
	// 漏了的话每次「生成节点」都会把明文密码回给浏览器。
	safeGW := *gw
	safeGW.Password = ""
	writeJSON(w, 200, map[string]any{"ok": true, "count": len(nodes), "nodes": nodes, "gateway": safeGW})
}

// proxyPoolRefreshGateway 换一批 IP：重建全部 sid。
//
// 用途：整个池子的 IP 都被目标拉黑了，一次性换掉所有出口。
func (s *Server) proxyPoolRefreshGateway(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if poolKind(p) != db.PoolKindGateway {
		writeErr(w, 400, "当前不是网关型代理池")
		return
	}
	if err := refreshGatewayNodes(p); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	invalidatePoolExit()
	if poolMgr.running {
		// 节点数量不变，只是换了 sid —— 热重载就够
		if err := s.reloadPoolConfig(p); err != nil {
			if err2 := s.startMihomo(p); err2 != nil {
				p.LastError = fmt.Sprintf("重载失败(%v)，重启也失败(%v)", err, err2)
				_ = pg.SaveProxyPool(p)
				writeErr(w, 500, p.LastError)
				return
			}
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "count": len(p.Nodes), "nodes": p.Nodes})
}

// proxyPoolRotateSID 只换当前节点的 sid（换它的出口 IP，不换节点）。
//
// 为什么需要它：某个 IP 被封了，但节点本身（延迟、地区）是好的。
// 换 sid 比"换到另一个节点"更快 —— 不用等测速，也不用丢掉一个好的线路。
func (s *Server) proxyPoolRotateSID(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if poolKind(p) != db.PoolKindGateway {
		writeErr(w, 400, "当前不是网关型代理池")
		return
	}
	if !poolMgr.running {
		writeErr(w, 400, "代理池未启用")
		return
	}
	cur := poolCurrentNode()
	if cur == "" {
		writeErr(w, 500, "读不到 mihomo 当前节点")
		return
	}
	gw := p.Gateway
	if gw == nil {
		writeErr(w, 500, "网关配置缺失")
		return
	}
	base := stripSessionParams(gw.Username)
	dur := gw.Duration
	if dur <= 0 {
		dur = gatewayDefaultDuration
	}
	newUser := fmt.Sprintf("%s-sid-%s-t-%d", base, randSID(), dur)

	changed := false
	for i := range p.Nodes {
		if p.Nodes[i].Name != cur {
			continue
		}
		if p.Nodes[i].Raw != nil {
			p.Nodes[i].Raw["username"] = newUser
		}
		changed = true
		break
	}
	if !changed {
		writeErr(w, 404, "当前节点不在池里")
		return
	}
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 只改了一条凭据，用热重载即可 —— 不重启进程，端口不断。
	// 重载失败才回退到完整重启（那种情况多半是 mihomo 已经不在跑了）。
	if err := s.reloadPoolConfig(p); err != nil {
		if err2 := s.startMihomo(p); err2 != nil {
			writeErr(w, 500, fmt.Sprintf("重载失败(%v)，重启也失败(%v)", err, err2))
			return
		}
	}
	invalidatePoolExit()
	writeJSON(w, 200, map[string]any{"ok": true, "node": cur, "username": newUser})
}

// ── 小工具 ──

// toIntAny 把 JSON 里可能是数字也可能是字符串的值转成 int。
// 前端 input 有时传 "3010" 字符串，有时传 3010 数字，两种都要吃。
func toIntAny(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	case nil:
		return 0
	}
	return 0
}

// keptStaticNodes 取出池子里已有的静态节点（网关重建时不该把它们丢了）。
func keptStaticNodes(p *db.ProxyPool) []db.ProxyPoolNode {
	if p == nil {
		return nil
	}
	out := make([]db.ProxyPoolNode, 0, len(p.Nodes))
	for _, n := range p.Nodes {
		if strings.HasPrefix(n.Name, staticNodePrefix) {
			out = append(out, n)
		}
	}
	return out
}
