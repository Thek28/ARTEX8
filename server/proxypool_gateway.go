package server

// 网关型住宅代理的节点生成（CLIProxy / IPIDEA 这类）。
//
// 这类服务的形态：
//   网关固定      us2.cliproxy.io:3010
//   账密认证      username / password
//   出口由用户名里的参数决定：
//                 acct123-region-US-sid-abc123-t-15
//                 └─账号────┘ └地区┘ └会话ID┘ └时长┘
//
//   关键：**改 sid 就是换一条新出口 IP**。同一个 sid 在 t 分钟内心跳保持同一 IP。
//
// 平台的处理方式：
//   用同一网关 + 不同 sid 生成 N 个 mihomo `http` 节点。每个节点在 mihomo 眼里
//   是一条独立代理，出口 IP 各不相同。于是：
//     · 切节点   = 换 IP
//     · url-test = 自动选延迟最低的那条 IP
//     · 封禁检测 → rotate → 立刻换一条 IP
//   全部复用已有逻辑，不需要为网关型再写一套。
//
// 为什么不用 mihomo 的 proxy-provider 直接吃网关：
//   provider 是给「节点列表来源」用的，网关型根本没有列表。硬套只能造一个
//   只有一个节点的 provider，反而失去了"多 IP 池"的意义。

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
)

const (
	gatewayDefaultNodes    = 50
	gatewayDefaultDuration = 15 // 分钟
	gatewayMinNodes        = 1
	gatewayMaxNodes        = 50
	gatewayMaxDuration     = 120
)

// normalizeGateway 补默认值并做基本校验，返回给用户看的错误说明。
func normalizeGateway(g *db.GatewayConfig) error {
	if g == nil {
		return fmt.Errorf("网关配置为空")
	}
	g.Host = strings.TrimSpace(g.Host)
	g.Username = strings.TrimSpace(g.Username)
	g.Scheme = strings.ToLower(strings.TrimSpace(g.Scheme))

	// 容错：用户可能连着 scheme 一起贴进来（http://us2.cliproxy.io）
	g.Host = strings.TrimPrefix(strings.TrimPrefix(g.Host, "http://"), "https://")
	g.Host = strings.TrimPrefix(g.Host, "socks5://")
	if i := strings.Index(g.Host, "/"); i > 0 {
		g.Host = g.Host[:i]
	}
	// 容错：host:port 一起填进 host 时拆开
	if i := strings.LastIndex(g.Host, ":"); i > 0 {
		if p, err := strconv.Atoi(g.Host[i+1:]); err == nil && p > 0 && p < 65536 {
			if g.Port == 0 {
				g.Port = p
			}
			g.Host = g.Host[:i]
		}
	}

	if g.Host == "" {
		return fmt.Errorf("网关地址不能为空")
	}
	if g.Port <= 0 || g.Port > 65535 {
		return fmt.Errorf("网关端口不合法（当前 %d）", g.Port)
	}
	if g.Password == "" {
		return fmt.Errorf("密码不能为空")
	}

	if g.Scheme == "" {
		g.Scheme = "http"
	}
	if g.Scheme != "http" && g.Scheme != "socks5" {
		return fmt.Errorf("协议只支持 http 或 socks5（当前 %q）", g.Scheme)
	}

	// 账号/地区/会话类型：支持两种填法
	//   A) 只填账号 + 选地区        → 平台拼成 account-region-XX
	//   B) 直接填完整用户名          → 从里面解析出账号和地区
	g.Account = strings.TrimSpace(g.Account)
	g.Region = strings.TrimSpace(g.Region)
	g.SessionType = strings.ToLower(strings.TrimSpace(g.SessionType))

	if g.Account == "" {
		// 从 Username 里解析：取 "-region-" 之前的部分作为账号
		raw := strings.TrimSpace(g.Username)
		if i := strings.Index(strings.ToLower(raw), "-region-"); i > 0 {
			g.Account = raw[:i]
			rest := raw[i+len("-region-"):]
			// 地区后面可能还跟着 -st-/-sid-/-t-，取第一段
			if j := strings.Index(rest, "-"); j > 0 {
				rest = rest[:j]
			}
			if g.Region == "" {
				g.Region = rest
			}
		} else if raw != "" {
			// 没有 region 段，按纯账号处理（不带地区）
			g.Account = stripSessionParams(raw)
		}
	}
	if g.Account == "" {
		return fmt.Errorf("用户名/账号不能为空")
	}
	// 存库前也洗净：前端可能把整串用户名（含 -region-/-sid-/-t-）当 account 传，
	// 留着会在界面上显示成一长串，用户下次看配置也分不清哪个是账号。
	g.Account = normalizeAccount(g.Account)
	if g.Region == "" {
		g.Region = "Rand" // 全球随机
	}
	// 地区统一成 ISO 大写（Rand 这种单词首字母大写）
	if strings.EqualFold(g.Region, "rand") {
		g.Region = "Rand"
	} else {
		g.Region = strings.ToUpper(g.Region)
	}
	if g.SessionType == "" {
		g.SessionType = "sticky"
	}
	if g.SessionType != "sticky" && g.SessionType != "rotating" {
		return fmt.Errorf("会话类型只支持 sticky 或 rotating（当前 %q）", g.SessionType)
	}

	if g.NodeCount <= 0 {
		g.NodeCount = gatewayDefaultNodes
	}
	if g.NodeCount < gatewayMinNodes || g.NodeCount > gatewayMaxNodes {
		return fmt.Errorf("节点数需在 %d-%d 之间（当前 %d）", gatewayMinNodes, gatewayMaxNodes, g.NodeCount)
	}

	if g.Duration <= 0 {
		g.Duration = gatewayDefaultDuration
	}
	if g.Duration > gatewayMaxDuration {
		g.Duration = gatewayMaxDuration
	}
	return nil
}

// stripSessionParams 去掉用户名里已有的 sid/t 参数，避免叠加成
// `xxx-sid-a-t-5-sid-b-t-5` 这种畸形值。
//
// 用户可能直接把控制台给的完整用户名贴进来（含 sid），我们只保留账号和地区。
func stripSessionParams(user string) string {
	parts := strings.Split(user, "-")
	keep := make([]string, 0, len(parts))
	skipNext := false
	for _, p := range parts {
		if skipNext {
			skipNext = false
			continue
		}
		switch strings.ToLower(p) {
		case "sid", "t", "session", "sess":
			skipNext = true // 丢掉这个键和它的值
			continue
		}
		keep = append(keep, p)
	}
	return strings.Join(keep, "-")
}

// randSID 生成 8 位十六进制会话标识。
//
// 用 crypto/rand 而不是 math/rand：sid 重复会导致两个节点拿到同一个出口 IP，
// 池子里少一条可用 IP 但界面上看不出来。8 位十六进制 = 4G 组合，够用。
func randSID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 极端情况退回纳秒时间戳低 32 位，保证不 panic 也不返回空
		return fmt.Sprintf("%08x", uint32(time.Now().UnixNano()))
	}
	return hex.EncodeToString(b[:])
}

// normalizeAccount 只保留纯账号，把用户可能粘贴进来的整串用户名洗净。
//
// 为什么必须在拼节点前洗：前端把「完整用户名」同时当 account 和 username 传
// （见 proxy-pool 页面的 handleSaveGateway），而 buildGatewayNodes 会用
// fmt.Sprintf("%s-region-%s", acct, region) 再拼一次。不洗的话得到的值是
//   acct123-region-Rand-sid-abc12345-t-5-region-Rand-sid-xxxx-t-15
// 服务商直接拒认证，表现是全部节点 Timeout，但界面上看不出原因。
func normalizeAccount(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	// 先剥 -sid-xxx / -t-N / -st-xxx 这些会话参数
	s = stripSessionParams(s)
	// 再切掉 -region-XX（地区由 g.Region 单独控制，账号里不该再有）
	if i := strings.Index(strings.ToLower(s), "-region-"); i > 0 {
		s = s[:i]
	}
	return strings.Trim(s, "-")
}

// buildGatewayNodes 按会话类型生成 mihomo http 节点。
//
// 两种模式的用户名不同：
//   sticky   acct-region-US-sid-abc123-t-15  → 固定一条 IP，保持 15 分钟
//   rotating acct-region-US                  → 每次请求服务商自己换 IP
//
// rotating 只生成 1 个节点就够了 —— 出口 IP 由服务商在每次连接时分配，
// 再造多个节点也是走向同一个随机池，反而让"换节点"这个动作变得没有意义。
func buildGatewayNodes(g *db.GatewayConfig) []db.ProxyPoolNode {
	// 基准用户名：账号 + 地区。account 可能是用户粘贴的整串用户名，先洗净。
	acct := normalizeAccount(g.Account)
	if acct == "" {
		acct = normalizeAccount(g.Username)
	}
	region := g.Region
	if region == "" {
		region = "Rand"
	}
	base := fmt.Sprintf("%s-region-%s", acct, region)

	count := g.NodeCount
	if g.SessionType == "rotating" {
		count = 1 // 轮换模式一个就够
	}

	nodes := make([]db.ProxyPoolNode, 0, count)

	for i := 0; i < count; i++ {
		user := base
		if g.SessionType != "rotating" {
			user = fmt.Sprintf("%s-sid-%s-t-%d", base, randSID(), g.Duration)
		}
		name := fmt.Sprintf("GW-%02d", i+1)

		raw := map[string]any{
			"name": name, "type": g.Scheme,
			"server": g.Host, "port": g.Port,
			"username": user, "password": g.Password,
			"udp": true,
			// remote-dns-resolve：让 mihomo 别在本地解析 server 域名，把域名整个
			// 交给 dialer-proxy（用户的前置代理）去解析。
			//
			// 为什么必须：Clash Verge 一类客户端开了 fake-ip 模式后，系统 DNS 会把
			// us2.cliproxy.io 解析成 198.18.0.25 这种 RFC2544 保留段假地址。mihomo
			// 在本地解析拿到假 IP，再让前置去连 "198.18.0.25:3010" —— 前置不认识
			// 这个地址映射，转不出去，表现就是所有节点 Timeout（实测 50 个全挂）。
			// 加了这一项，连接目标保持域名，由前置自己解析，fake-ip 就绕开了。
			"remote-dns-resolve": true,
		}
		// mihomo 的 http 节点默认不走 TLS；网关是明文 HTTP 代理时保持 false。
		// 若将来接需要 TLS 的网关，在这里按 scheme 加 tls 字段即可。
		if g.Scheme == "http" {
			raw["tls"] = false
		}

		nodes = append(nodes, db.ProxyPoolNode{
			Name: name, Server: g.Host, Port: g.Port, Type: g.Scheme,
			Raw: raw,
		})
	}
	return nodes
}

// poolKind 返回池类型，空值按 subscription 处理（兼容存量配置）。
func poolKind(p *db.ProxyPool) string {
	if p == nil {
		return db.PoolKindSubscription
	}
	if p.Kind == "" {
		return db.PoolKindSubscription
	}
	return p.Kind
}

// refreshGatewayNodes 按当前网关配置重建节点（sid 全部换新）。
//
// 「换一批 IP」这个动作用的：重新生成 N 个 sid，等于一次性丢弃所有旧 IP。
func refreshGatewayNodes(p *db.ProxyPool) error {
	if poolKind(p) != db.PoolKindGateway {
		return fmt.Errorf("当前池不是网关类型")
	}
	if err := normalizeGateway(p.Gateway); err != nil {
		return err
	}
	p.Nodes = buildGatewayNodes(p.Gateway)
	p.ActiveName = "" // 节点全换了，手动固定作废
	return nil
}

// buildUpstreamProxy 把 "http://127.0.0.1:7892" 转成 mihomo 的前置节点。
//
// 支持 http / socks5 两种 scheme，其余返回 nil（当作没配）。
// 不带凭据：本机前置通常是本地客户端，不需要认证；
// 需要认证的写成 http://user:pass@host:port 也能解析出来。
func buildUpstreamProxy(raw string) map[string]any {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil
	}
	typ := strings.ToLower(u.Scheme)
	if typ != "http" && typ != "https" && typ != "socks5" && typ != "socks5h" {
		return nil
	}
	if typ == "socks5h" {
		typ = "socks5"
	}
	host := u.Hostname()
	port := 0
	if p := u.Port(); p != "" {
		port, _ = strconv.Atoi(p)
	}
	if host == "" || port <= 0 {
		return nil
	}
	m := map[string]any{
		"name": upstreamNodeName, "type": typ,
		"server": host, "port": port, "udp": true,
	}
	if u.User != nil {
		m["username"] = u.User.Username()
		if pw, ok := u.User.Password(); ok {
			m["password"] = pw
		}
	}
	return m
}

// resolveViaDoH 用 DoH 解析域名，绕开本地 DNS。
//
// 为什么必须绕：Clash Verge 开 TUN + fake-ip 后，系统 DNS 会把任何域名解析成
// 198.18.0.x 这种保留段假地址。mihomo 若用系统 DNS 解析上游网关，拿到假 IP 就
// 必然超时（实测 50 个节点全 Timeout，而 TCP 直连真实 IP 是通的）。
// DoH 走加密通道、拿到的是真实 A 记录，写进 mihomo 的 hosts 就一劳永逸。
func resolveViaDoH(host string) string {
	// 先看本地 DNS 给的是不是假地址；不是就直接用，省一次外部请求。
	if addrs, err := net.LookupHost(host); err == nil {
		for _, a := range addrs {
			ip := net.ParseIP(a)
			// 198.18.0.0/15 是 RFC2544 保留段，Clash 的 fake-ip 就落在这里。
			if ip != nil && ip.To4() != nil && !isFakeIP(ip) {
				return a
			}
		}
	}
	type dohResp struct {
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	for _, endpoint := range []string{
		"https://1.1.1.1/dns-query?name=" + host + "&type=A",
		"https://dns.google/resolve?name=" + host + "&type=A",
	} {
		c := &http.Client{Timeout: 8 * time.Second}
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			continue
		}
		req.Header.Set("accept", "application/dns-json")
		resp, err := c.Do(req)
		if err != nil {
			continue
		}
		var out dohResp
		err = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if err != nil {
			continue
		}
		for _, a := range out.Answer {
			if a.Type != 1 { // 只认 A 记录
				continue
			}
			if ip := net.ParseIP(a.Data); ip != nil && ip.To4() != nil && !isFakeIP(ip) {
				return a.Data
			}
		}
	}
	return ""
}

// isFakeIP 判断是否落在 198.18.0.0/15（Clash fake-ip 段）。
func isFakeIP(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)
}
