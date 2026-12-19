package server

// IP 代理池的 HTTP 接口。
//
// 路由（在 server.go 的 mux 里注册）：
//   GET  /api/proxy-pool              读配置 + 实时状态
//   POST /api/proxy-pool/fetch        贴订阅 URL，拉取并解析节点
//   POST /api/proxy-pool/enable       启用（拉起 mihomo + 写 global_proxy）
//   POST /api/proxy-pool/disable      停用（杀 mihomo + 清 global_proxy）
//   POST /api/proxy-pool/switch       手动切到指定节点
//   POST /api/proxy-pool/test         逐个测延迟
//
// 与 egress_proxies 的关系：
//   启用时会 upsert 一条名叫 db.ProxyPoolEggressName 的出口记录，url 指向
//   本地 mihomo（http://127.0.0.1:17890），并把它设为 active。
//   这样「设置 → 出口」页面里能看到"IP 代理池"这一项，也能和别的出口互相切换。

import (
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
)

// proxyPoolState 是 GET /api/proxy-pool 的响应体。
type proxyPoolState struct {
	db.ProxyPool
	MihomoRunning bool     `json:"mihomo_running"`
	CurrentNode   string   `json:"current_node"` // 策略组实际在用的节点
	EgressURL     string   `json:"egress_url"`   // localhost 代理地址
	LogTail       []string `json:"log_tail"`     // 最近日志（排错）
	GlobalProxy   string   `json:"global_proxy"` // 当前 settings.global_proxy
	// 经代理池出去时外界看到的 IP。顶栏显示的也是这个值（同一个出口），
	// 两边必须一致 —— 用户要的是"我以为在用哪个 IP"和"实际是哪个 IP"对得上。
	// 池类型：subscription / gateway。前端据此切换表单。
	Kind          string            `json:"kind"`
	Gateway       *db.GatewayConfig `json:"gateway,omitempty"`
	ExitIP        string            `json:"exit_ip"`
	ExitError     string            `json:"exit_error"`
	ExitCheckedAt string            `json:"exit_checked_at"`
}

func (s *Server) proxyPoolState(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 先在锁内把状态和日志拷出来，**立刻放锁**。
	// 不能像上一版那样持锁做健康检查和数据库写入 —— 那会在同一个 goroutine 里
	// 二次 Lock，自己锁自己，整个接口挂死（前端 5 秒轮询会迅速堆积）。
	poolMgr.mu.Lock()
	running := poolMgr.running
	logs := append([]string(nil), poolMgr.logTail...)
	poolMgr.mu.Unlock()

	// 内置前置的真实运行端口以进程为准（库里那个是上次保存时的快照）。
	p.BuiltinUpstreamPort = builtinUp.Port()

	// 健康自检：running 是内存标记，mihomo 崩了它不会自动变。
	// 不纠正的话界面一直显示"运行中"，用户以为在走代理、实际全直连 ——
	// 尤其跑任务时这个错误状态会误导决策。
	// 判据用 API 端口能否连上：进程活着一定在监听，进程死了连接被拒。
	// 健康自检：running 是内存标记，mihomo 崩了它不会自动变。
	// 不纠正的话界面一直显示"运行中"，用户以为在走代理、实际全直连 ——
	// 尤其跑任务时这个错误状态会误导决策。
	//
	// 判据用「进程自己退出」（stdout EOF）为主：API 端口在切节点时会连续几十
	// 秒不响应，拿它当主判据会把活着的进程标成已退出，进而触发守护重启。
	if running && s.poolDead() {
		poolMgr.mu.Lock()
		poolMgr.running = false
		poolMgr.mu.Unlock()
		running = false
		p.LastError = "mihomo 已退出（端口不再监听），代理池停止工作，请重新「启用」"
		_ = pg.SaveProxyPool(p)
	}

	k := p.Kind
	if k == "" {
		k = db.PoolKindSubscription
	}
	st := proxyPoolState{
		ProxyPool:     *p,
		Kind:          k,
		MihomoRunning: running,
		EgressURL:     db.ProxyPoolURL(),
		LogTail:       logs,
		GlobalProxy:   s.m.GlobalProxy(),
	}
	// 密码不回传给前端。前端保存时留空 = 沿用已保存的值 ——
	// 之前直接把 password 放进响应，等于每次打开页面都把凭据明文送到浏览器。
	if p.Gateway != nil {
		masked := *p.Gateway
		masked.Password = ""
		st.Gateway = &masked
	}
	if running {
		st.CurrentNode = poolCurrentNode()
		// 出口 IP：默认用 30 秒缓存；前端点刷新或刚切完节点时带 ?probe=1 强制探测。
		force := r.URL.Query().Get("probe") == "1"
		// 非 force 走异步：接口立即返回，探测在后台跑（否则一次轮询能挂几十秒）
		ip, at, perr := poolExitIPAsync(force)
		st.ExitIP = ip
		// 探测失败时补一句分级诊断：是前置代理挂了，还是服务商侧的问题。
		// 不给这个提示的话，"前置客户端忘了开"和"余额用完了"看起来一模一样。
		if perr != "" && ip == "" && p.Gateway != nil {
			if hint := diagnoseUpstream(p.Gateway.Upstream); hint != "" {
				perr = perr + " · " + hint
			}
		}
		st.ExitError = perr
		if !at.IsZero() {
			st.ExitCheckedAt = at.Format(time.RFC3339)
		}
	}
	writeJSON(w, 200, st)
}

// proxyPoolFetch 拉订阅并解析，只存节点，不启动 mihomo。
//
// 分两步是刻意的：先让用户看到"解析出多少节点、都是什么"，确认无误再启用。
// 直接启用的话，订阅写错会静默失败。
// proxyPoolEnable 启用代理池：拉起 mihomo、把 localhost 地址写进 global_proxy。
func (s *Server) proxyPoolEnable(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if len(p.Nodes) == 0 {
		writeErr(w, 400, "还没有节点，先贴订阅地址并拉取")
		return
	}

	// 内置前置必须在代理池之前起来：代理池的节点配置里 dialer-proxy 要指向它。
	if p.BuiltinUpstream {
		if err := s.StartBuiltinUpstream(p); err != nil {
			p.BuiltinUpstreamErr = err.Error()
			_ = pg.SaveProxyPool(p)
			writeErr(w, 500, "内置前置代理启动失败："+err.Error())
			return
		}
		if err := pg.SaveProxyPool(p); err != nil {
			log.Printf("[proxy-pool] 保存内置前置状态失败: %v", err)
		}
	}

	if err := s.startMihomo(p); err != nil {
		p.LastError = err.Error()
		_ = pg.SaveProxyPool(p)
		writeErr(w, 500, err.Error())
		return
	}

	// 记住启用前的 global_proxy —— 停用时恢复它。
	// 用户本来可能配着自建 SS / 机场客户端（127.0.0.1:7892 之类），
	// 被代理池覆盖后停用不该退化成直连。
	if cur := s.m.GlobalProxy(); cur != db.ProxyPoolURL() {
		p.PrevProxy = cur
	}

	// 写 global_proxy：所有既有流量路径（agent bash env / WebFetch / MITM 上游）自动跟着变
	if err := s.m.SetGlobalProxy(db.ProxyPoolURL()); err != nil {
		s.stopMihomo()
		writeErr(w, 500, "设置全局代理失败: "+err.Error())
		return
	}

	p.Enabled = true
	resetBanRotate() // 局面变了，旧的耗尽判定作废
	// 启用代理池的目的就是"被封了换 IP"，所以默认把自动切换打开。
	// 之前这个字段从创建起就是 false（Go 零值），前端也没有开关 ——
	// 等于封禁检测那条链路永远走不到，功能形同虚设。
	p.AutoSwitch = true
	p.LastError = "" // 清错误；Skipped 保留（剔除坏节点是正常降级，要展示给用户）
	p.FailCount = 0
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	invalidatePoolExit()  // 出口变了，缓存作废
	s.refreshBanHandler() // 开关变了，guard 的判定逻辑要跟着变
	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"global_proxy": db.ProxyPoolURL(),
		"current_node": poolCurrentNode(),
	})
}

// proxyPoolDisable 停用：杀进程、清 global_proxy、清活跃标记。
func (s *Server) proxyPoolDisable(w http.ResponseWriter, r *http.Request) {
	// 内置前置是代理池的配套进程，代理池停了它就没用了，一并收掉。
	// 同时把库里的运行标记清掉 —— 否则界面还显示"已在 17892 运行"，
	// 下次启动又会按这个陈旧端口去恢复。
	builtinUp.Stop()
	if pp, e := s.m.PG().GetProxyPool(); e == nil && pp != nil {
		pp.BuiltinUpstreamPort = 0
		_ = s.m.PG().SaveProxyPool(pp)
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	s.stopMihomo()

	// 恢复启用前的代理。若当前 global_proxy 已不是代理池地址（用户手动改过），
	// 尊重用户的改动，不覆盖。
	restored := ""
	if cur := s.m.GlobalProxy(); cur == db.ProxyPoolURL() {
		p0, _ := pg.GetProxyPool()
		restored = ""
		if p0 != nil {
			restored = p0.PrevProxy
		}
		if err := s.m.SetGlobalProxy(restored); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}

	p, _ := pg.GetProxyPool()
	if p != nil {
		p.Enabled = false
		p.FailCount = 0
		resetBanRotate()
		p.PrevProxy = "" // 已恢复，清掉备忘
		_ = pg.SaveProxyPool(p)
	}
	invalidatePoolExit()
	s.refreshBanHandler()
	writeJSON(w, 200, map[string]any{"ok": true, "restored_proxy": restored})
}

// proxyPoolSwitch 手动切节点。
//
// name 传空表示清除手动选择、回到按延迟自动选。
func (s *Server) proxyPoolSwitch(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !poolMgr.running {
		writeErr(w, 400, "代理池未启用")
		return
	}

	body.Name = strings.TrimSpace(body.Name)
	if body.Name != "" {
		// 校验节点存在
		found := false
		for _, n := range p.Nodes {
			if n.Name == body.Name {
				found = true
				break
			}
		}
		if !found {
			writeErr(w, 404, "节点不存在")
			return
		}
		if err := poolSwitchTo(body.Name); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}

	p.ActiveName = body.Name
	resetBanRotate()
	p.FailCount = 0
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 手动切换后要让 mihomo 重新生成配置（select 组 vs url-test 组不同）
	if err := s.startMihomo(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	invalidatePoolExit() // 换了节点，出口 IP 变了
	writeJSON(w, 200, map[string]any{"ok": true, "current_node": poolCurrentNode()})
}

// proxyPoolTest 逐个测延迟，结果写回节点列表。
func (s *Server) proxyPoolTest(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	// 未启用时没有 mihomo，测不了真实代理延迟，但可以测 TCP 连通性 ——
	// 拉完订阅先筛一遍死节点，比"必须启用了才能测"实用得多。
	// 注意 TCP 通不代表代理能连（还有认证/协议/SNI），所以返回 mode 让前端说明。
	mode := "proxy"
	if !poolMgr.running {
		mode = "tcp"
		for i := range p.Nodes {
			ms := tcpProbe(p.Nodes[i].Server, p.Nodes[i].Port, 3*time.Second)
			p.Nodes[i].Delay = ms
			p.Nodes[i].Alive = ms > 0
		}
	} else {
		for i := range p.Nodes {
			d := poolNodeDelay(p.Nodes[i].Name, 4000)
			p.Nodes[i].Delay = d
			p.Nodes[i].Alive = d > 0
		}
	}
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	alive := 0
	for _, n := range p.Nodes {
		if n.Alive {
			alive++
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"alive":        alive,
		"total":        len(p.Nodes),
		"nodes":        p.Nodes,
		"mode":         mode, // proxy = 真实代理延迟；tcp = 仅连通性（未启用）
		"current_node": poolCurrentNode(),
	})
}

// proxyPoolRotateNow 立刻切到下一个可用节点（给 agent 封禁检测调用，也可手动点）。
func (s *Server) proxyPoolRotateNow(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if !poolMgr.running {
		writeErr(w, 400, "代理池未启用")
		return
	}
	name, verified, err := s.rotateAndVerify(p, 3)
	if err != nil {
		p.FailCount++
		p.LastError = err.Error()
		_ = pg.SaveProxyPool(p)
		writeErr(w, 500, err.Error())
		return
	}
	p.FailCount = 0
	if verified {
		p.LastError = ""
	} else {
		p.LastError = fmt.Sprintf("切到节点 %s 后出口探测仍失败（TLS 握手不通）", name)
	}
	_ = pg.SaveProxyPool(p)
	invalidatePoolExit() // 换了节点，出口 IP 变了
	writeJSON(w, 200, map[string]any{"ok": true, "switched_to": name})
}

// tcpProbe 测到 host:port 的 TCP 握手耗时（毫秒），失败返回 0。
//
// 用途：代理池未启用（没有 mihomo）时给节点做个连通性粗筛。
// 它不验证代理协议本身能不能用，只是排除"地址根本连不上"的死节点。
func tcpProbe(host string, port int, timeout time.Duration) int {
	if host == "" || port <= 0 {
		return 0
	}
	start := time.Now()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), timeout)
	if err != nil {
		return 0
	}
	_ = conn.Close()
	return int(time.Since(start).Milliseconds())
}

// proxyPoolSetAutoSwitch 开关「命中封禁自动换节点」。
//
// 这个开关此前没有任何 API 也没有界面，AutoSwitch 恒为 false，
// 封禁检测那条链路（guard.banCheck → makeBanHandler）走不到，
// 用户会以为"配了就会自动换"，实际封了也不动。
func (s *Server) proxyPoolSetAutoSwitch(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var body struct {
		Enabled bool `json:"enabled"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	p.AutoSwitch = body.Enabled
	if err := pg.SaveProxyPool(p); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.refreshBanHandler()
	writeJSON(w, 200, map[string]any{"ok": true, "auto_switch": p.AutoSwitch})
}

// ---- 前置代理自动识别 ----

// commonProxyPorts 是各家的默认端口。用户换了客户端（clash / v2ray / surge /
// sing-box）或改了端口，让他自己一个个试太麻烦，这里扫一遍就知道。
var commonProxyPorts = []int{
	7890, 7891, 7892, 7897, 7898, 7899, // Clash / Clash Verge / mihomo
	1080, 1081, 1087, 1088, 10808, 10809, // v2rayN / v2rayA
	2080, 2081, 20171, 20172, // surge / 其它
	8080, 8888, 9090, 33210, // 杂项
}

// probeProxyURL 通过指定代理试连一个 204 端点，成功返回耗时毫秒。
func probeProxyURL(proxyURL string) (int64, bool) {
	u, err := url.Parse(proxyURL)
	if err != nil || u.Host == "" {
		return 0, false
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyURL(u),
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 6 * time.Second,
	}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 9 * time.Second}
	start := time.Now()
	resp, err := c.Get("https://www.gstatic.com/generate_204")
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 500 {
		return 0, false
	}
	return time.Since(start).Milliseconds(), true
}

// proxyPoolDetectUpstream 扫本机常见代理端口，返回其中能出网的那些。
// 只做本机回环探测，不碰外部服务。
func (s *Server) proxyPoolDetectUpstream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, 405, "只接受 POST")
		return
	}
	type cand struct {
		URL     string `json:"url"`
		Port    int    `json:"port"`
		DelayMS int64  `json:"delay_ms"`
	}
	var (
		mu    sync.Mutex
		found []cand
		wg    sync.WaitGroup
	)
	sem := make(chan struct{}, 8) // 并发上限，别把本机打满
	for _, port := range commonProxyPorts {
		// 没有进程监听就直接跳过，不浪费一次出网探测。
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
				found = append(found, cand{URL: u, Port: p, DelayMS: ms})
				mu.Unlock()
			}
		}(port)
	}
	wg.Wait()
	sort.Slice(found, func(i, j int) bool { return found[i].DelayMS < found[j].DelayMS })

	// 顺带把当前配置里的值也带上，方便前端标出「哪个是现在用的」。
	cur := ""
	if p, err := s.m.pg.GetProxyPool(); err == nil && p != nil {
		cur = upstreamOf(p)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "items": found, "current": cur})
}

// upstreamOf 取代理池当前配置的前置代理。
//
// 优先级（从高到低）：
//  1. gateway.upstream  —— 用户在网关页手填的（Clash Verge / 自建代理等）
//  2. static.upstream   —— 静态代理页单独填的前置
//  3. 静态节点列表的第一个 —— 用户只贴了 static.lines 清单时，直接拿第一个当前置
//
// 第 3 条是本次新增：很多用户只贴「静态代理清单」而不填「前置代理」，
// 结果静态代理只会当出口用，网关节点还是直连出去 → 被服务商按来源 IP 拒绝。
// 既然手上有可用跳板，就默认拿它当前置。
func upstreamOf(p *db.ProxyPool) string {
	if p == nil {
		return ""
	}
	if p.Gateway != nil && p.Gateway.Upstream != "" {
		return p.Gateway.Upstream
	}
	if p.Static != nil && p.Static.Upstream != "" {
		return p.Static.Upstream
	}
	// 从静态节点里取第一个能拼成 URL 的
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

// staticNodeURL 把一个静态节点还原成 "scheme://user:pass@host:port"。
// 静态节点的原始信息在 Raw 里（parseStaticLines 写进去的），这里按顺序取。
func staticNodeURL(n db.ProxyPoolNode) string {
	scheme := strings.ToLower(strings.TrimSpace(n.Type))
	if scheme == "" {
		scheme = "http"
	}
	host := strings.TrimSpace(n.Server)
	if host == "" || n.Port <= 0 {
		return ""
	}
	user, pass := "", ""
	if n.Raw != nil {
		if v, ok := n.Raw["username"].(string); ok {
			user = v
		}
		if v, ok := n.Raw["password"].(string); ok {
			pass = v
		}
	}
	if user == "" {
		return scheme + "://" + host + ":" + strconv.Itoa(n.Port)
	}
	if pass == "" {
		return scheme + "://" + url.QueryEscape(user) + "@" + host + ":" + strconv.Itoa(n.Port)
	}
	return scheme + "://" + url.QueryEscape(user) + ":" + url.QueryEscape(pass) + "@" + host + ":" + strconv.Itoa(n.Port)
}
