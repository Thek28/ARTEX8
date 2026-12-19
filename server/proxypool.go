package server

// IP 代理池：把机场订阅（Shadowrocket / Clash 格式）转成本地可自动切换的出口。
//
// 解决什么问题：
//   渗透测试过程中，目标站点的 WAF 会按来源 IP 封禁（403 / 429 / 人机验证）。
//   以前只能手工改 global_proxy 或者换 VPS；现在贴一个订阅链接，agent 遇到封禁
//   自动换下一个节点。
//
// 实现方式：
//   订阅 URL → 解析出节点 → 生成 mihomo（Clash.Meta 内核）配置 → 启动 mihomo
//   → 它在本机开 SOCKS5/HTTP :17890 → 把该地址注册成 egress_proxy 并激活
//   → global_proxy 指向它 → agent 的所有目标流量走代理池。
//
// 自动切换分两层（都实现了）：
//   1. mihomo 的 url-test 策略组每 60 秒测速，节点挂了自动挑最快的。
//      这是兜底，保证"平时一直有可用节点"。
//   2. ARTEX 侧检测封禁信号（403/429/WAF 页/超时），命中就调 mihomo API
//      立即切到下一个节点，然后重试当前操作。这是"遇到封锁马上换"，
//      不用等下一次测速。
//
// 为什么内置 mihomo 而不是 v2ray/xray：
//   单文件、支持 vmess/vless/trojan/ss/hysteria、自带 REST API 可切节点、有
//   url-test/fallback 策略组。实测用它跑 30 个 vmess 节点的订阅，出网与切换都正常。

import (
	"bufio"

	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
)

// proxyPoolMgr 管理 mihomo 子进程的生命周期。
//
// 单实例：全局只有一个代理池，所以用一个包级对象持有进程句柄就够了。
type proxyPoolMgr struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	running bool
	exited  bool // stdout 已 EOF = 进程退出了（用于启动失败时立刻发现，不用干等超时）
	// gen 是实例代号。每次启动 +1，日志 goroutine 捕获自己的代号，
	// 只有「仍是当前实例」时才允许置 exited。
	//
	// 不加这个会踩竞态：旧 mihomo 被 kill 后它的读日志 goroutine 稍晚才读到 EOF，
	// 此时新实例已经启动并把 exited 重置成 false 了，旧 goroutine 又把 true 写回去 ——
	// 新实例明明是好的，却被判成"启动即退出"。实测表现就是每次 enable 都报错
	// 但 mihomo 实际起来了。
	gen     int
	workDir string   // mihomo 的工作目录（config.yaml 和缓存都在这）
	logTail []string // 最近若干行日志，给前端排错用

	// lastAPIok 是最后一次成功探测到 API 端口的时间。
	//
	// 为什么需要：mihomo 的 API 端口在负载下会偶发不 accept —— 实测连打 3 次
	// 得到 200 / 200 / 超时，失败率约 1/3。单次失败就判"进程已退出"会让
	// 前端轮询（5 秒一次）和守护循环（30 秒一次）轮流把 running 打回 false，
	// 表现就是「每 30 秒重启一次 mihomo」这个长期没人查明的问题。
	// 现在改成时间窗口：一次没探到不算死，连续 poolAPIWindow 都没探到才认。
	lastAPIok time.Time
}

// poolAPIWindow 是「进程还在但 API 端口一直不通」的兜底判死窗口。
//
// 注意这是**兜底**，不是主判据：主判据是 stdout EOF（poolMgr.exited）。
// 为什么不能拿 API 端口当存活判据 —— mihomo 在切网关/订阅节点时 API 端口
// 会连续几十秒不 accept（实测出现过连续 45 秒探不到），单看端口就会误杀
// 一个其实在正常转发的进程，重启反而把正在跑的连接全断掉。
const poolAPIWindow = 180 * time.Second

// poolAPIHealthy 探测 mihomo 的 API 端口，带时间窗口容忍。
func (s *Server) poolAPIHealthy() bool {
	ok := portListening(db.ProxyPoolAPIPort)
	poolMgr.mu.Lock()
	defer poolMgr.mu.Unlock()
	if ok {
		poolMgr.lastAPIok = time.Now()
		return true
	}
	if poolMgr.lastAPIok.IsZero() {
		return false
	}
	return time.Since(poolMgr.lastAPIok) < poolAPIWindow
}

// poolDead 判断代理池是否真的该重启。主判据是进程自己退出（stdout EOF），
// API 端口长时间不通只作兜底。
func (s *Server) poolDead() bool {
	poolMgr.mu.Lock()
	exited := poolMgr.exited
	poolMgr.mu.Unlock()
	if exited {
		return true
	}
	return !s.poolAPIHealthy()
}

var poolMgr = &proxyPoolMgr{}

// mihomoBin 返回当前平台的 mihomo 可执行文件路径。
func (s *Server) mihomoBin() string {
	name := "mihomo-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// 查找顺序：
	//   1. <dataDir>/tools/mihomo/   —— 标准布局
	//   2. <dataDir>/tools/          —— 平铺布局
	//   3. <exe 目录>/data/tools/mihomo/ —— 用户用 -data 指到别处时，
	//      二进制仍在安装目录下（便携包：exe 在 app/，mihomo 在 app/data/tools/mihomo/）
	//   4. 当前工作目录
	cands := []string{
		filepath.Join(s.dataDir, "tools", "mihomo", name),
		filepath.Join(s.dataDir, "tools", name),
	}
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		cands = append(cands,
			filepath.Join(exeDir, "data", "tools", "mihomo", name),
			filepath.Join(exeDir, "tools", "mihomo", name),
			filepath.Join(filepath.Dir(exeDir), "data", "tools", "mihomo", name),
		)
	}
	cands = append(cands, name, filepath.Join("data", "tools", "mihomo", name))
	for _, c := range cands {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// ─────────────────────────────────────────────────────────────
// 订阅解析
// ─────────────────────────────────────────────────────────────

// looksLikeClashYAML 粗判是不是 Clash 配置：有顶层 proxies: 或 proxy-groups:。
// 不做完整 YAML 解析，只看开头几百行的键名，避免误判 base64 列表。
func looksLikeClashYAML(text string) bool {
	head := text
	if len(head) > 8000 {
		head = head[:8000]
	}
	if strings.Contains(head, "://") {
		return false // 有节点 URI，肯定是 base64/明文列表
	}
	hasProxies := false
	for _, line := range strings.Split(head, "\n") {
		l := strings.TrimSpace(line)
		if l == "proxies:" || strings.HasPrefix(l, "proxies:") {
			hasProxies = true
			break
		}
	}
	return hasProxies
}

// b64DecodeLoose 容忍缺失 padding 和 URL-safe 变体的 base64 解码。
func b64DecodeLoose(s string) (string, error) {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("\r", "", "\n", "", " ", "").Replace(s)
	if pad := len(s) % 4; pad != 0 {
		s += strings.Repeat("=", 4-pad)
	}
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return string(b), nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return string(b), nil
	}
	return "", fmt.Errorf("base64 解码失败")
}

// parseNodeURI 解析单条节点 URI，返回 clash 节点结构。
//
// vmess 有两种写法，都要支持：
//  1. Shadowrocket 风格（你给的订阅就是）：
//     vmess://base64(method:uuid@host:port)?obfs=websocket&path=/&obfsParam=host
//  2. v2rayN 风格：
//     vmess://base64({"v":"2","add":host,"port":port,"id":uuid,...})
func parseVmess(uri string) (db.ProxyPoolNode, bool) {
	body := strings.TrimPrefix(uri, "vmess://")
	b64 := body
	query := ""
	if i := strings.Index(body, "?"); i >= 0 {
		b64, query = body[:i], body[i+1:]
	}
	dec, err := b64DecodeLoose(b64)
	if err != nil {
		return db.ProxyPoolNode{}, false
	}

	q := map[string]string{}
	if query != "" {
		if vals, err := url.ParseQuery(query); err == nil {
			for k, v := range vals {
				if len(v) > 0 {
					q[k] = v[0]
				}
			}
		}
	}

	// 风格 1：method:uuid@host:port
	//
	// 注意别用"冒号数量"当判据 —— `auto:uuid@host:16617` 只有 2 个冒号
	// （UUID 里是连字符不是冒号）。之前写成 >=3 会把这类全判成 JSON 格式，
	// 导致解析出 0 个节点。可靠判据是：有 @、@ 前有 :、@ 后有 :。
	if at := strings.LastIndex(dec, "@"); at > 0 {
		left, right := dec[:at], dec[at+1:]
		if strings.Contains(left, ":") && strings.Contains(right, ":") {
			return buildVmessFromShadowrocket(dec, q)
		}
	}

	// 风格 2：JSON
	var j struct {
		V    string `json:"v"`
		PS   string `json:"ps"`
		Add  string `json:"add"`
		Port any    `json:"port"`
		ID   string `json:"id"`
		AID  any    `json:"aid"`
		Net  string `json:"net"`
		Type string `json:"type"`
		Host string `json:"host"`
		Path string `json:"path"`
		TLS  string `json:"tls"`
		SNI  string `json:"sni"`
	}
	if err := json.Unmarshal([]byte(dec), &j); err != nil || j.Add == "" || j.ID == "" {
		return db.ProxyPoolNode{}, false
	}
	port := toInt(j.Port)
	if port <= 0 || port > 65535 {
		return db.ProxyPoolNode{}, false
	}
	aid := toInt(j.AID)
	name := strings.TrimSpace(j.PS)
	if name == "" {
		name = fmt.Sprintf("%s:%d", j.Add, port)
	}
	n := db.ProxyPoolNode{
		Name: name, Server: j.Add, Port: port, Type: "vmess",
		Raw: map[string]any{
			"name": name, "type": "vmess", "server": j.Add, "port": port,
			"uuid": j.ID, "alterId": aid, "cipher": "auto", "udp": false,
		},
	}
	if j.Net == "ws" || j.Net == "websocket" {
		wo := map[string]any{"path": firstNonEmpty(j.Path, "/")}
		hdrHost := firstNonEmpty(j.Host, j.SNI)
		if hdrHost != "" {
			wo["headers"] = map[string]any{"Host": hdrHost}
		}
		n.Raw["network"] = "ws"
		n.Raw["ws-opts"] = wo
	}
	if j.TLS == "tls" || j.TLS == "true" {
		n.Raw["tls"] = true
		n.Raw["servername"] = firstNonEmpty(j.SNI, j.Host, j.Add)
	}
	return n, true
}

// buildVmessFromShadowrocket 处理 "method:uuid@host:port" + query 参数的形式。
func buildVmessFromShadowrocket(dec string, q map[string]string) (db.ProxyPoolNode, bool) {
	at := strings.LastIndex(dec, "@")
	if at <= 0 {
		return db.ProxyPoolNode{}, false
	}
	left, right := dec[:at], dec[at+1:]
	colon := strings.Index(left, ":")
	if colon <= 0 {
		return db.ProxyPoolNode{}, false
	}
	method, uuid := left[:colon], left[colon+1:]
	host, portStr := right, ""
	if i := strings.LastIndex(right, ":"); i >= 0 {
		host, portStr = right[:i], right[i+1:]
	}
	port := toInt(portStr)
	if host == "" || port <= 0 || port > 65535 || uuid == "" {
		return db.ProxyPoolNode{}, false
	}

	name := strings.TrimSpace(q["remark"])
	if name == "" {
		name = fmt.Sprintf("%s:%d", host, port)
	}
	// remark 可能很长（"剩余流量：9976.74 GB"），截断方便前端展示
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}

	n := db.ProxyPoolNode{
		Name: name, Server: host, Port: port, Type: "vmess",
		Raw: map[string]any{
			"name": name, "type": "vmess", "server": host, "port": port,
			"uuid": uuid, "alterId": toInt(firstNonEmpty(q["alterId"], "0")),
			"cipher": firstNonEmpty(method, "auto"), "udp": false,
		},
	}
	obfs := strings.ToLower(q["obfs"])
	if obfs == "websocket" || obfs == "ws" {
		wo := map[string]any{"path": firstNonEmpty(q["path"], "/")}
		if h := q["obfsParam"]; h != "" {
			wo["headers"] = map[string]any{"Host": h}
		}
		n.Raw["network"] = "ws"
		n.Raw["ws-opts"] = wo
	}
	if t := strings.ToLower(q["tls"]); t == "tls" || t == "true" {
		n.Raw["tls"] = true
		n.Raw["servername"] = firstNonEmpty(q["peer"], q["obfsParam"], host)
	}
	if strings.EqualFold(q["tfo"], "1") || strings.EqualFold(q["tfo"], "true") {
		n.Raw["tfo"] = true
	}
	return n, true
}

func toInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	}
	return 0
}

// ─────────────────────────────────────────────────────────────
// mihomo 配置生成与进程管理
// ─────────────────────────────────────────────────────────────

// buildMihomoConfig 生成 mihomo 的 config.yaml（用 JSON 写，YAML 是 JSON 超集）。
const upstreamNodeName = "ARTEX-UPSTREAM"

func buildMihomoConfig(p *db.ProxyPool) map[string]any {
	names := make([]string, 0, len(p.Nodes))
	proxies := make([]any, 0, len(p.Nodes)+1)

	// 前置代理：网关型池可以要求「先经某个本地代理出去，再连网关」。
	// 典型场景是 CLIProxy 拒绝大陆 IP 直连，而本机有个能出国的 7892。
	// 前置节点单独放进 proxies 但**不进策略组**，否则它会变成一个候选出口。
	upName := ""
	// 网关型和静态型都需要前置：两者都跑在有大陆 IP 封锁的服务商上。
	// 订阅型不需要 —— 机场节点本身就是出国通道。
	var upstreamRaw string
	switch poolKind(p) {
	case db.PoolKindGateway:
		if p.Gateway != nil {
			upstreamRaw = p.Gateway.Upstream
		}
	case db.PoolKindStatic:
		if p.Static != nil {
			upstreamRaw = p.Static.Upstream
		}
	}
	if u := strings.TrimSpace(upstreamRaw); u != "" {
		if up := buildUpstreamProxy(u); up != nil {
			proxies = append(proxies, up)
			upName = upstreamNodeName
		}
	}

	for _, n := range p.Nodes {
		if n.Raw == nil {
			continue
		}
		names = append(names, n.Name)
		// 静态节点不挂 dialer-proxy。
		//
		// 原因：选中「静态代理当前置」时（upstreamOf 的第三条兜底），
		// ARTEX-UPSTREAM 就是某个 ST-xx 节点本身。此时再给该节点挂
		// dialer-proxy: ARTEX-UPSTREAM 就是让它先连自己再出去 —— 成环，
		// mihomo 表现是这个节点永远连不通。
		// 静态节点天生是「入口」，它自己直连服务商即可。
		isStatic := strings.HasPrefix(n.Name, staticNodePrefix)
		if upName != "" && !isStatic {
			// mihomo 的 dialer-proxy：这个节点自己对外连接时先走 upName
			n.Raw["dialer-proxy"] = upName
		} else if isStatic {
			// 静态节点如果之前被写过 dialer-proxy（老配置/上次生成残留），
			// 这里必须删掉，否则残留值会让它成环。
			delete(n.Raw, "dialer-proxy")
		}
		proxies = append(proxies, n.Raw)
	}

	// 按来源把节点分成两组：静态（ST-xx）和网关（GW-xx）。
	//
	// 为什么分：静态 IP 是买来的固定出口，稳定但数量少；网关是动态 sid，
	// 一条挂了还能再换 sid，数量多但每条都可能被目标站封。
	// 两者叠成「静态优先、全挂了自动切网关」的 fallback 链，
	// 比把 51 个节点混在一个 url-test 里按延迟挑更符合使用意图 ——
	// 混着挑会因为网关节点延迟低而把静态挤掉。
	var staticNames, gatewayNames []string
	for _, n := range names {
		if strings.HasPrefix(n, staticNodePrefix) {
			staticNames = append(staticNames, n)
		} else {
			gatewayNames = append(gatewayNames, n)
		}
	}

	const (
		groupStatic = "ARTEX-STATIC"
		groupGW     = "ARTEX-GATEWAY"
	)
	probe := func(groupName string, list []string) map[string]any {
		return map[string]any{
			"name":      groupName,
			"type":      "url-test",
			"proxies":   list,
			"url":       "https://www.gstatic.com/generate_204",
			"interval":  60,
			"tolerance": 50,
		}
	}

	var groups []any
	var topChain []string
	if len(staticNames) > 0 {
		groups = append(groups, probe(groupStatic, staticNames))
		topChain = append(topChain, groupStatic)
	}
	if len(gatewayNames) > 0 {
		groups = append(groups, probe(groupGW, gatewayNames))
		topChain = append(topChain, groupGW)
	}

	// 顶层组：两种都有时用 fallback（按顺序试，前一组全挂才用下一组），
	// 只有一种时直接就是那一个组的内容。
	var top map[string]any
	switch {
	case len(topChain) == 0:
		top = map[string]any{"name": db.ProxyPoolGroupTag, "type": "select", "proxies": []string{"DIRECT"}}
	case len(topChain) == 1:
		// 单一来源也必须是 select（原来是 probe = url-test）。
		// url-test 不支持 PUT，而「换一个」和封禁自动切换都靠 PUT 选节点 ——
		// 只有静态节点（没配网关）时点「换一个」就会 400。
		members := staticNames
		if len(members) == 0 {
			members = gatewayNames
		}
		top = map[string]any{
			"name":    db.ProxyPoolGroupTag,
			"type":    "select",
			"proxies": members,
			"default": members[0],
		}
	default:
		// 用 select 而不是 fallback：mihomo 只有 select 组支持 PUT 手动切换，
		// fallback / url-test 一律返回 400。而"封禁后换节点"（poolSwitchTo）
		// 正是靠 PUT 实现的 —— 用 fallback 会导致该功能永远失败（实测十几次 400）。
		//
		// 成员必须是**具体节点**而不是两个子组：poolRotate（界面「换一个」按钮）
		// 测完延迟后传的是节点名（GW-19 之类），而 select 只能选它自己的成员。
		// 之前 proxies 填 topChain=["ARTEX-STATIC","ARTEX-GATEWAY"]，于是
		// poolSwitchTo("GW-19") 必然 400 —— 手动切换和自动切换双双失效。
		//
		// 铺平成所有节点，网关在前、静态在后。
		//
		// 为什么网关优先：静态代理在这个架构里的角色是**前置跳板**
		// （ARTEX-UPSTREAM），它要出去连网关服务商。拿它当出口的话：
		//   · 出口永远是同一个固定 IP，「被封自动切换」等于没有；
		//   · 网关那 N 个住宅 IP 一次都用不上。
		// 所以默认选第一个网关节点；静态节点留在组成员里当兜底 ——
		// 网关全挂时还能有出口，不至于完全断网。
		flat := append(append([]string{}, gatewayNames...), staticNames...)
		top = map[string]any{
			"name":    db.ProxyPoolGroupTag,
			"type":    "select",
			"proxies": flat,
			"default": flat[0], // 网关优先
		}
	}
	// 手动选中某个节点时，顶层固定到它。
	//
	// 成员必须是**全部具体节点**（flat），不能是 topChain（子组名）。
	// 这里早前写成 topChain，会导致：手动固定一次 → 顶层组变成「成员是两个子组」
	// → 下次「换一个」传具体节点名又 400。也就是说手动切换自己踩了自己的坑。
	if p.ActiveName != "" {
		flat := append(append([]string{}, gatewayNames...), staticNames...)
		for _, n := range flat {
			if n == p.ActiveName {
				top = map[string]any{
					"name":    db.ProxyPoolGroupTag,
					"type":    "select",
					"proxies": flat,
					"default": n,
				}
				break
			}
		}
	}
	groups = append(groups, top)

	// 每任务独立出口通道：TASK-001..TASK-128 各一个 select 组 + 一个 listener。
	//
	// 为什么需要：代理池只有一个当前节点（ARTEX-POOL 的 now），所有任务共用。
	// 任务 A 被目标封了 IP 就切全局池，B/C/D 的出口跟着变；更糟的是耗尽判定
	// 也是全局的，A 一个人轮完 11 个节点就把整个池子的 AutoSwitch 关掉。
	// 有了通道，A 切节点只 PUT /proxies/TASK-xxx，动不到 B。
	// 详见 taskchan.go 的头注释。
	//
	// 成员用 flat（网关在前、静态在后）而不是 topChain：通道是出口，members
	// 必须是具体节点名，不能是子组名 —— 否则 PUT /proxies/TASK-xxx 传节点名
	// 会 400（和 AR TEX-POOL 当初踩过的是同一个坑）。
	chanMembers := append(append([]string{}, gatewayNames...), staticNames...)
	chanGroups, chanListeners := taskChanGroupsAndListeners(chanMembers)
	groups = append(groups, chanGroups...)

	out := map[string]any{
		"mixed-port":          mixedPort(),
		"allow-lan":           false,
		"mode":                "rule",
		"log-level":           "info",
		"external-controller": fmt.Sprintf("127.0.0.1:%d", apiPort()),
		"proxies":             proxies,
		"proxy-groups":        groups,
		"listeners":           chanListeners,
		"rules": []any{
			// 全部流量走代理池。geoip 规则在这里没意义 —— 目标是靶场，
			// 走代理是为了换来源 IP，不是分流。
			"MATCH," + db.ProxyPoolGroupTag,
		},
	}

	// 网关是域名时，把 DoH 查到的真实 IP 写进 hosts。
	//
	// mihomo 解析节点 server 用的是系统 DNS；用户开 Clash TUN + fake-ip 后，
	// 系统 DNS 会把 us2.cliproxy.io 解析成 198.18.0.x 假地址，mihomo 拿着假 IP
	// 去连，必然超时（实测 50 个节点全挂，而 TCP 直连真实 IP 是通的）。
	// remote-dns-resolve 对 http 类型节点不生效，所以只能在 hosts 里钉死。
	if poolKind(p) == db.PoolKindGateway && p.Gateway != nil {
		host := strings.TrimSpace(p.Gateway.Host)
		if host != "" && net.ParseIP(host) == nil {
			if real := resolveViaDoH(host); real != "" {
				out["hosts"] = map[string]string{host: real}
				log.Printf("[proxy-pool] 网关 %s 解析为 %s（DoH，绕开 fake-ip）", host, real)
			} else {
				log.Printf("[proxy-pool] 网关 %s 的 DoH 解析失败，沿用系统 DNS（若为 fake-ip 会连不通）", host)
			}
		}
	}
	return out
}

// startMihomo 写配置并拉起 mihomo 进程。
// startMihomo 是容错入口：坏节点会被逐个剔除直到能起来（见 proxypool_fallback.go）。
// 成功后把实际生效的节点写回 p，这样前端看到的列表和 mihomo 里的一致。
func (s *Server) startMihomo(p *db.ProxyPool) error {
	nodes, dropped, err := s.startMihomoWithFallback(p)
	if err != nil {
		if len(dropped) > 0 {
			p.LastError = "已剔除坏节点：" + strings.Join(dropped, "；")
		}
		return err
	}
	if len(dropped) > 0 {
		// 剔除过坏节点：节点列表同步更新，避免前端显示已经起不来的节点
		p.Nodes = nodes
		p.Skipped = dropped
		log.Printf("[proxy-pool] 跳过 %d 个无效节点: %s", len(dropped), strings.Join(dropped, "；"))
	} else {
		p.Skipped = nil
	}
	return nil
}

// startMihomoOnce 是单次尝试：写配置、起进程、等 API 就绪。
func (s *Server) startMihomoOnce(p *db.ProxyPool) error {
	bin := s.mihomoBin()
	if bin == "" {
		return fmt.Errorf("找不到 mihomo（应位于 data/tools/mihomo/），代理池不可用")
	}

	// 注意：这里**不能** defer Unlock。
	// 下面的等待循环要读 poolMgr.exited，日志 goroutine 也要拿这把锁收日志。
	// 一旦持锁到函数结束，等待循环会自己锁自己（死锁），日志也永远收不到 ——
	// 第一版就是这么写的，表现是 enable 请求挂死、60 秒超时。
	// 所以：准备阶段持锁，进程起来后立刻放锁，等待阶段不再持锁。
	poolMgr.mu.Lock()

	// 已经在跑就先停掉，避免端口占用
	s.stopMihomoLocked()

	workDir := filepath.Join(s.dataDir, "proxy-pool")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		poolMgr.mu.Unlock()
		return fmt.Errorf("建工作目录失败: %w", err)
	}
	// 端口不能写死：换台机器 17890 可能早被别家软件占了，用户也可能想改。
	// 先试默认值（顺手回收自己上次被强杀留下的孤儿 mihomo），占不到就往后挪。
	mixed, api := pickPoolPorts(workDir, db.ProxyPoolPort, db.ProxyPoolAPIPort)
	db.SetProxyPoolPort(mixed, api)
	if mixed != db.ProxyPoolPort {
		log.Printf("[proxy-pool] 默认端口 %d/%d 不可用，改用 %d/%d",
			db.ProxyPoolPort, db.ProxyPoolAPIPort, mixed, api)
	}

	cfgPath := filepath.Join(workDir, "config.yaml")
	b, err := json.MarshalIndent(buildMihomoConfig(p), "", "  ")
	if err != nil {
		poolMgr.mu.Unlock()
		return err
	}
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		poolMgr.mu.Unlock()
		return fmt.Errorf("写 mihomo 配置失败: %w", err)
	}
	// os.WriteFile 的 0600 只在**创建**时生效；配置已存在时权限不变。
	// 文件里有网关账密明文，Linux 上 644 等于同机任何用户可读，必须显式收紧。
	_ = os.Chmod(cfgPath, 0o600)

	// 先确认端口没被别的进程占着。
	// 被占用时先尝试回收自己的孤儿 —— 强制杀进程（Windows 的任务管理器/
	// Stop-Process -Force 等价 SIGKILL）时 ARTEX 来不及走 stopMihomo，
	// mihomo 会留在后台占着这个端口，下次启用直接报错，用户只能手动去杀。
	// pickPoolPorts 已经确认这两个端口空闲；这里再查一次防竞态。
	if !portFree(mixed) || !portFree(api) {
		poolMgr.mu.Unlock()
		return fmt.Errorf("端口 %d/%d 已被占用，无法启动代理池", mixed, api)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cmd := hideWindow(exec.CommandContext(ctx, bin, "-f", cfgPath, "-d", workDir))
	cmd.Dir = workDir
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		poolMgr.mu.Unlock()
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		cancel()
		poolMgr.mu.Unlock()
		return fmt.Errorf("启动 mihomo 失败: %w", err)
	}

	poolMgr.cmd = cmd
	poolMgr.cancel = cancel
	poolMgr.running = true
	poolMgr.exited = false
	poolMgr.gen++
	myGen := poolMgr.gen
	poolMgr.workDir = workDir
	poolMgr.logTail = nil

	// 进程已经起来，放锁 —— 后面等待 API 就绪和日志收集都需要这把锁。
	poolMgr.mu.Unlock()

	// 收日志：内存留最后 200 行给前端看，同时**落盘**。
	//
	// 为什么要落盘：曾经出现过 mihomo 每 30 秒崩一次、反复重启的情况，
	// 但日志只在内存里、每次重启还被清空（logTail = nil），结果只能看到
	// "检测到 mihomo 已退出"、看不到为什么退出。落盘后能直接翻日志定位。
	logFile := filepath.Join(workDir, "mihomo.log")
	lf, lfErr := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if lfErr != nil {
		log.Printf("[proxy-pool] 无法创建 mihomo 日志文件 %s: %v", logFile, lfErr)
	}
	go func(gen int) {
		defer func() {
			if lf != nil {
				_ = lf.Close()
			}
		}()
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			// 先落盘（带时间前缀，方便对照 ARTEX 自己的日志时间轴）
			if lf != nil {
				_, _ = lf.WriteString(time.Now().Format("2006-01-02 15:04:05 ") + line + "\n")
			}
			poolMgr.mu.Lock()
			// 只有当前代才写日志，避免旧实例的残留行污染新实例的排错信息
			if poolMgr.gen == gen {
				poolMgr.logTail = append(poolMgr.logTail, line)
				if len(poolMgr.logTail) > 200 {
					poolMgr.logTail = poolMgr.logTail[len(poolMgr.logTail)-200:]
				}
			}
			poolMgr.mu.Unlock()
		}
		// stdout EOF = 这个实例退出了。**必须校验代号**：
		// 旧实例的 goroutine 可能在新实例启动之后才读到 EOF，
		// 不校验就会把新实例误标成"已退出"。
		poolMgr.mu.Lock()
		if poolMgr.gen == gen {
			poolMgr.exited = true
		}
		poolMgr.mu.Unlock()
	}(myGen)

	// 等它就绪（最多 10 秒）：能连上 API 端口就算起来了
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if conn, err := net.DialTimeout("tcp",
			fmt.Sprintf("127.0.0.1:%d", db.ProxyPoolAPIPort), 300*time.Millisecond); err == nil {
			conn.Close()
			// 记下健康基线：poolAPIHealthy 的时间窗口从这里起算。
			poolMgr.mu.Lock()
			poolMgr.lastAPIok = time.Now()
			poolMgr.mu.Unlock()
			return nil
		}
		// 进程已退出：多半是配置解析失败（fatal）。等 250ms 让日志收完再返回，
		// 上层的 classifyMihomoFailure 要从日志里读坏节点下标。
		poolMgr.mu.Lock()
		gone := poolMgr.exited
		poolMgr.mu.Unlock()
		if gone {
			time.Sleep(250 * time.Millisecond)
			return &mihomoStartError{msg: "mihomo 启动即退出", badIndex: -1}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("mihomo 启动超时（10 秒内 API 端口未就绪）")
}

// stopMihomo 停止 mihomo 进程。
func (s *Server) stopMihomo() {
	poolMgr.mu.Lock()
	defer poolMgr.mu.Unlock()
	s.stopMihomoLocked()
}

func (s *Server) stopMihomoLocked() {
	if poolMgr.cancel != nil {
		poolMgr.cancel()
	}
	if poolMgr.cmd != nil && poolMgr.cmd.Process != nil {
		_ = poolMgr.cmd.Process.Kill()
		_, _ = poolMgr.cmd.Process.Wait()
	}
	poolMgr.cmd = nil
	poolMgr.cancel = nil
	poolMgr.running = false
	// 等端口释放
	for i := 0; i < 20; i++ {
		if portFree(db.ProxyPoolPort) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// reclaimStaleMihomo 回收上一次 ARTEX 进程遗留的 mihomo 孤儿。
//
// 只在命令行明确指向本机代理池 workDir 时才动手 —— 用户自己跑的 mihomo
// （Clash Verge 之类）命令行里不会有这个路径，不会被误杀。
// 返回 true 表示确实杀了进程（不管端口是否已经释放）。
func reclaimStaleMihomo(workDir string) bool {
	base := strings.ToLower(filepath.Base(workDir)) // "proxy-pool"
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		ps := `Get-CimInstance Win32_Process -Filter "Name like 'mihomo%'" | ` +
			`Where-Object { $_.CommandLine -and $_.CommandLine.ToLower().Contains('` + base + `') } | ` +
			`ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue; $_.ProcessId }`
		cmd = hideWindow(exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", ps))
	default:
		sh := `ps -eo pid=,args= | grep -i mihomo | grep -v grep | grep -F '` + base + `' | awk '{print $1}' | xargs -r kill -9; true`
		cmd = hideWindow(exec.Command("sh", "-c", sh))
	}
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return false
	}
	log.Printf("[proxypool] 已回收遗留的 mihomo 孤儿进程: %s", trimmed)
	return true
}

// portListening 判断端口是否有进程在监听。
//
// 和 portFree 的区别：portFree 用 listen 试探，端口处于 TIME_WAIT 时
// listen 也会失败，会被误判成"有人占着"（Windows 上尤其明显）。
// 判断存活要用 Dial —— TIME_WAIT 不影响发起连接，只有真正没进程才被拒。
func portListening(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 1500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func portFree(port int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// ─────────────────────────────────────────────────────────────
// mihomo REST API 封装
// ─────────────────────────────────────────────────────────────

func poolAPI(method, path string, body any) ([]byte, int, error) {
	u := fmt.Sprintf("http://127.0.0.1:%d%s", db.ProxyPoolAPIPort, path)
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// 25 秒而不是 15 秒：PUT /proxies/组名 会让 mihomo 重新评估整个组
	// （等于再跑一轮探活），节点多的时候 15 秒不够 —— 表现是封禁切换偶发
	// "context deadline exceeded"，用户看到的是「自动切换有时候不生效」。
	cli := &http.Client{Timeout: 25 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return b, resp.StatusCode, nil
}

// poolCurrentNode 查策略组当前用哪个节点。
func poolCurrentNode() string {
	b, code, err := poolAPI("GET", "/proxies/"+db.ProxyPoolGroupTag, nil)
	if err != nil || code != 200 {
		return ""
	}
	var j struct {
		Now string `json:"now"`
	}
	_ = json.Unmarshal(b, &j)
	return j.Now
}

// poolSwitchTo 切到指定节点。
func poolSwitchTo(name string) error {
	// 单独用一个短超时的客户端，不复用 poolAPI 的 25 秒。
	//
	// 原因：切到一个刚死的节点时，mihomo 的 PUT 会卡满超时。用 25 秒的话
	// 一次失败就要等 25 秒，poolRotate 的重试（试 3 个候选）能拖到一分钟以上，
	// 封禁自动切换那边早就超时了。8 秒足够正常切换（实测好节点 0.015-0.93 秒），
	// 卡住就快速放弃换下一个。
	u := fmt.Sprintf("http://127.0.0.1:%d/proxies/%s", db.ProxyPoolAPIPort, db.ProxyPoolGroupTag)
	body, _ := json.Marshal(map[string]string{"name": name})
	req, err := http.NewRequest("PUT", u, strings.NewReader(string(body)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	cli := &http.Client{Timeout: 8 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != 204 && resp.StatusCode != 200 {
		return fmt.Errorf("切换失败 HTTP %d", resp.StatusCode)
	}
	return nil
}

// poolNodeDelay 测单个节点延迟（毫秒）。失败返回 -1。
func poolNodeDelay(name string, timeoutMs int) int {
	p := fmt.Sprintf("/proxies/%s/delay?url=%s&timeout=%d",
		url.PathEscape(name),
		url.QueryEscape("https://www.gstatic.com/generate_204"),
		timeoutMs)
	b, code, err := poolAPI("GET", p, nil)
	if err != nil || code != 200 {
		return -1
	}
	var j struct {
		Delay   int    `json:"delay"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(b, &j); err != nil {
		return -1
	}
	if j.Delay <= 0 {
		return -1
	}
	return j.Delay
}

// poolRotate 切到下一个可用节点，返回新节点名。
//
// 这是"遇到封禁自动换 IP"的执行者：先测一遍所有节点，按延迟排序，
// 跳过当前用的那个，取最快的下一个。全都不通时返回错误。
func (s *Server) poolRotate(p *db.ProxyPool) (string, error) {
	if len(p.Nodes) == 0 {
		return "", fmt.Errorf("代理池没有节点")
	}
	cur := poolCurrentNode()

	type cand struct {
		name  string
		delay int
	}
	// 并发测速，限流 8 路。
	//
	// 原来是一个 for 循环串行测：51 个节点 × 4 秒超时 = 最坏 204 秒才返回。
	// 界面上「换一个」直接卡死（前端 curl/浏览器早就超时了），自动封禁切换
	// 也会把那次检测拖到下一个轮次。8 路并发把最坏情况压到 ~26 秒。
	//
	// 限流是有意的：mihomo 的 delay 接口会真的建连，51 路同时打会把节点测成
	// 一片超时（自己把自己拥塞），反而挑不出可用节点。
	var alive []cand
	var aliveMu sync.Mutex
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, n := range p.Nodes {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// 保持 4000ms：实测住宅网关（arxlabs 这类）正常延迟就 1-3 秒，
			// 高峰能到 3.5 秒。降到 2500ms 会把好节点一起判死 ——
			// 表现是「所有节点都不可用」，比切换慢更糟。
			// 真正该放宽的是 poolAPI 的超时（见上面的 25 秒）。
			if d := poolNodeDelay(name, 4000); d > 0 {
				aliveMu.Lock()
				alive = append(alive, cand{name, d})
				aliveMu.Unlock()
			}
		}(n.Name)
	}
	wg.Wait()
	if len(alive) == 0 {
		return "", fmt.Errorf("所有节点都不可用")
	}
	// 按延迟升序
	for i := 0; i < len(alive); i++ {
		for j := i + 1; j < len(alive); j++ {
			if alive[j].delay < alive[i].delay {
				alive[i], alive[j] = alive[j], alive[i]
			}
		}
	}
	// 依次尝试候选：单个节点切换卡住/失败就换下一个。
	//
	// 为什么需要重试：测速（GET /proxies/x/delay）和切换（PUT /proxies/组名）
	// 之间有几秒时间差，住宅网关节点随时可能掉。实测切到一个刚死的节点会
	// 卡满超时（30 秒），整个自动切换就失败了 —— 而池子里明明还有 9 个活的。
	// 这里最多试 3 个候选，既容忍抖动又不至于把整个池子挨个试一遍。
	tried := 0
	for i := 0; i < len(alive) && tried < 3; i++ {
		target := alive[i].name
		if target == cur && len(alive) > 1 {
			continue // 当前节点还活着也要换掉（它被封了）
		}
		tried++
		if err := poolSwitchTo(target); err != nil {
			log.Printf("[proxy-pool] 切到 %s 失败(%v)，试下一个候选", target, err)
			continue
		}
		return target, nil
	}
	return "", fmt.Errorf("切换失败：试了 %d 个候选节点都不可用", tried)
}

// ─────────────────────────────────────────────────────────────
// 封禁检测
// ─────────────────────────────────────────────────────────────

// banSignals 是"看起来被封了"的特征。命中任一即触发换 IP。
//
// 设计取舍：宁可按字面量匹配少量假阳性，也不要漏掉真实封禁 ——
// 换一次 IP 的代价远小于在封禁状态下白跑几十条命令。
var banSignals = []string{
	"403 Forbidden", "429 Too Many Requests", "Access Denied",
	"access denied", "blocked by", "Blocked by", "captcha",
	"人机验证", "安全狗", "云锁", "您的访问过于频繁", "访问被拒绝",
	"当前 IP 已被封", "IP has been blocked", "Your IP",
	"Request blocked", "请求被拦截", "网站防火墙",
}

// looksBanned 判断一段输出像不像"被目标封了"。
//
// 只看前 8KB：封禁页通常很短，长输出多半是正常业务内容。
func looksBanned(output string) bool {
	if output == "" {
		return false
	}
	if len(output) > 8192 {
		output = output[:8192]
	}
	for _, sig := range banSignals {
		if strings.Contains(output, sig) {
			return true
		}
	}
	return false
}

// isNotRealNode 判断这个"节点"其实是机场的公告条。
//
// 机场会在订阅里插几条 name 形如「剩余流量：9973 GB」「套餐到期：长期有效」
// 「过滤掉 14 条线路」的条目，它们的 server 是占位地址或直接重复。
// 留着会让节点数虚高、测速变慢、自动切换可能选中死节点。
func isNotRealNode(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	bad := []string{
		"剩余流量", "套餐到期", "到期时间", "距离下次重置", "过滤掉",
		"官网", "过期", "流量重置", "重置日", "客服",
		"expire", "traffic", "website",
	}
	for _, b := range bad {
		if strings.Contains(n, b) {
			return true
		}
	}
	return false
}

// mixedPort / apiPort 读当前实际使用的代理池端口（可能不是 17890）。
func mixedPort() int {
	m, _ := db.ProxyPoolPorts()
	return m
}

func apiPort() int {
	_, a := db.ProxyPoolPorts()
	return a
}

// pickPoolPorts 挑一对可用的 (mixed, api) 端口。
//
// 优先用调用方给的首选值；被占用时先尝试回收上次被强杀留下的孤儿 mihomo，
// 仍不可用就按 +2 往后挪（mixed 与 api 始终相邻），最多试 50 对。
// 这样每台机器、每次换端口都能自己找到能用的位置，不必改代码。
func pickPoolPorts(workDir string, preferMixed, preferAPI int) (int, int) {
	usable := func(m, a int) bool { return portFree(m) && portFree(a) }

	if usable(preferMixed, preferAPI) {
		return preferMixed, preferAPI
	}
	// 自己上次的孤儿可能正占着首选端口，先收一下。
	if reclaimStaleMihomo(workDir) {
		for i := 0; i < 30; i++ {
			if usable(preferMixed, preferAPI) {
				return preferMixed, preferAPI
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	for i := 1; i <= 50; i++ {
		m, a := preferMixed+i*2, preferAPI+i*2
		if usable(m, a) {
			return m, a
		}
	}
	// 全都被占（极端情况）：把首选值还回去，让后续报错信息说得清楚。
	return preferMixed, preferAPI
}
