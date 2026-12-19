package server

// 节点 URI 解析：vmess / ss / trojan / vless。
//
// 为什么一开始只有 vmess：
//   第一版是按手上那个 Shadowrocket 订阅做的（30 个节点全是 vmess://）。
//   但主流机场（自由猫、守候、糖果云等）常用 **SS / Trojan / VLESS**，
//   只有 vmess 等于一半机场用不了。这里补齐。
//
// 各协议 URI 形态（都是业界通用的分享链接格式）：
//
//   vmess://base64(json)                      —— v2rayN 风格
//   vmess://base64(method:uuid@host:port)?... —— Shadowrocket 风格
//   ss://base64(method:password)@host:port#tag
//   ss://base64(method:password@host:port)#tag        （旧版，整段编码）
//   ss://method:password@host:port#tag                （明文，少见）
//   trojan://password@host:port?sni=x&type=ws&path=/y#tag
//   vless://uuid@host:port?encryption=none&security=tls&type=ws&path=/y#tag
//
// 解析产物统一是 clash 节点结构（mihomo 直接吃），字段名按 Clash.Meta 文档。

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// parseNodeURI 按 URI scheme 分派。新增协议在这里加一条分支即可。
func parseNodeURI(uri string) (db.ProxyPoolNode, bool) {
	switch {
	case strings.HasPrefix(uri, "vmess://"):
		return parseVmess(uri)
	case strings.HasPrefix(uri, "ss://"):
		return parseShadowsocks(uri)
	case strings.HasPrefix(uri, "trojan://"):
		return parseTrojan(uri)
	case strings.HasPrefix(uri, "vless://"):
		return parseVless(uri)
	}
	return db.ProxyPoolNode{}, false
}

// ─────────────────────────────────────────────────────────────
// 共用小工具
// ─────────────────────────────────────────────────────────────

// splitFragment 拆出 #后的节点名（URL-decode），返回 (主体, 名字)。
func splitFragment(uri string) (string, string) {
	if i := strings.LastIndex(uri, "#"); i >= 0 {
		name, err := url.PathUnescape(uri[i+1:])
		if err != nil {
			name = uri[i+1:]
		}
		return uri[:i], strings.TrimSpace(name)
	}
	return uri, ""
}

// parseQuery 把 ? 后的参数拆成 map。
func splitQuery(s string) (string, url.Values) {
	if i := strings.Index(s, "?"); i >= 0 {
		v, err := url.ParseQuery(s[i+1:])
		if err != nil {
			return s[:i], url.Values{}
		}
		return s[:i], v
	}
	return s, url.Values{}
}

// trimPort 把 "host:443" 拆开；带 IPv6 方括号的也能处理。
func splitHostPort(hp string) (string, int, bool) {
	if strings.HasPrefix(hp, "[") {
		// [::1]:443
		end := strings.Index(hp, "]")
		if end < 0 {
			return "", 0, false
		}
		host := hp[1:end]
		rest := strings.TrimPrefix(hp[end+1:], ":")
		p, err := strconv.Atoi(rest)
		if err != nil || p <= 0 || p > 65535 {
			return "", 0, false
		}
		return host, p, true
	}
	i := strings.LastIndex(hp, ":")
	if i <= 0 {
		return "", 0, false
	}
	p, err := strconv.Atoi(hp[i+1:])
	if err != nil || p <= 0 || p > 65535 {
		return "", 0, false
	}
	return hp[:i], p, true
}

// transportOpts 把通用的传输层参数写进 clash 节点。
//
// 各协议共用同一套 query 参数名（v2rayN / Shadowrocket 都这么传）：
//
//	type=ws|grpc|h2|tcp   security=tls|reality|none   sni=   path=   host=   alpn=
//
// 只处理 ws / grpc / tcp（机场最常见），其余按 tcp 处理。
func transportOpts(raw map[string]any, q url.Values, server, defName string) {
	net := strings.ToLower(firstNonEmpty(q.Get("type"), q.Get("obfs"), "tcp"))
	sec := strings.ToLower(firstNonEmpty(q.Get("security"), q.Get("tls"), "none"))
	sni := firstNonEmpty(q.Get("sni"), q.Get("peer"), q.Get("host"))
	hostHdr := firstNonEmpty(q.Get("host"), q.Get("obfsParam"))
	path := firstNonEmpty(q.Get("path"), q.Get("wspath"))
	svc := q.Get("serviceName")

	// TLS / Reality
	switch sec {
	case "tls":
		raw["tls"] = true
		if sni != "" {
			raw["servername"] = sni
		}
		if alpn := q.Get("alpn"); alpn != "" {
			raw["alpn"] = splitComma(alpn)
		}
		if fp := q.Get("fp"); fp != "" {
			raw["client-fingerprint"] = fp
		}
	case "reality":
		raw["tls"] = true
		if sni != "" {
			raw["servername"] = sni
		}
		ro := map[string]any{}
		if pbk := q.Get("pbk"); pbk != "" {
			ro["public-key"] = pbk
		}
		if sid := q.Get("sid"); sid != "" {
			ro["short-id"] = sid
		}
		if len(ro) > 0 {
			raw["reality-opts"] = ro
		}
		if fp := q.Get("fp"); fp != "" {
			raw["client-fingerprint"] = fp
		}
	}

	// 传输层
	switch net {
	case "ws", "websocket":
		wo := map[string]any{"path": firstNonEmpty(path, "/")}
		if hostHdr != "" {
			wo["headers"] = map[string]any{"Host": hostHdr}
		}
		raw["network"] = "ws"
		raw["ws-opts"] = wo
	case "grpc":
		go_ := map[string]any{}
		if svc != "" {
			go_["grpc-service-name"] = svc
		} else if path != "" {
			go_["grpc-service-name"] = strings.TrimPrefix(path, "/")
		}
		raw["network"] = "grpc"
		raw["grpc-opts"] = go_
	case "h2", "http":
		ho := map[string]any{"path": firstNonEmpty(path, "/")}
		if hostHdr != "" {
			ho["host"] = splitComma(hostHdr)
		}
		raw["network"] = "h2"
		raw["h2-opts"] = ho
	default:
		// tcp / 未指定：不加 network 字段，mihomo 默认 tcp
	}
}

func splitComma(s string) []any {
	parts := strings.Split(s, ",")
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// newNode 组装一个统一结构的节点，减少各解析器重复代码。
func newNode(name, typ, server string, port int) db.ProxyPoolNode {
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("%s:%d", server, port)
	}
	// 节点名过长会撑爆 UI，截断（保留前缀，机场通常把地区写在前面）
	if r := []rune(name); len(r) > 40 {
		name = string(r[:40])
	}
	return db.ProxyPoolNode{
		Name: name, Server: server, Port: port, Type: typ,
		Raw: map[string]any{
			"name": name, "type": typ, "server": server, "port": port, "udp": false,
		},
	}
}

// ─────────────────────────────────────────────────────────────
// Shadowsocks
// ─────────────────────────────────────────────────────────────

// parseShadowsocks 解析 ss://。
//
// 三种写法都要支持：
//  1. ss://base64(method:password)@host:port#tag     ← 现代主流
//  2. ss://base64(method:password@host:port)#tag     ← 老版 SIP002 之前
//  3. ss://method:password@host:port#tag             ← 明文
func parseShadowsocks(uri string) (db.ProxyPoolNode, bool) {
	body := strings.TrimPrefix(uri, "ss://")
	body, fragName := splitFragment(body)
	body, q := splitQuery(body)

	// 插件参数（obfs / v2ray-plugin）：放在 ?plugin=
	plugin := q.Get("plugin")

	var method, password, hostport string

	if at := strings.LastIndex(body, "@"); at > 0 {
		userinfo, hp := body[:at], body[at+1:]
		hostport = hp
		// userinfo 可能是 base64，也可能是明文 method:password
		if dec, err := b64DecodeLoose(userinfo); err == nil && strings.Contains(dec, ":") {
			m, p, _ := strings.Cut(dec, ":")
			method, password = m, p
		} else {
			m, p, ok := strings.Cut(userinfo, ":")
			if !ok {
				return db.ProxyPoolNode{}, false
			}
			method, password = m, p
		}
	} else {
		// 整段 base64：method:password@host:port
		dec, err := b64DecodeLoose(body)
		if err != nil {
			return db.ProxyPoolNode{}, false
		}
		at := strings.LastIndex(dec, "@")
		if at <= 0 {
			return db.ProxyPoolNode{}, false
		}
		m, p, ok := strings.Cut(dec[:at], ":")
		if !ok {
			return db.ProxyPoolNode{}, false
		}
		method, password = m, p
		hostport = dec[at+1:]
	}

	host, port, ok := splitHostPort(hostport)
	if !ok || host == "" || method == "" {
		return db.ProxyPoolNode{}, false
	}

	n := newNode(fragName, "ss", host, port)
	n.Raw["cipher"] = method
	n.Raw["password"] = password
	n.Raw["udp"] = true

	if plugin != "" {
		// 只处理最常见的两种，其余忽略（忽略后节点仍可用，只是少了混淆）
		lowPlugin := strings.ToLower(plugin)
		switch {
		case strings.HasPrefix(lowPlugin, "obfs"):
			n.Raw["plugin"] = "obfs"
			po := map[string]any{}
			for _, kv := range strings.Split(plugin, ";")[1:] {
				k, v, _ := strings.Cut(kv, "=")
				switch strings.TrimSpace(k) {
				case "obfs":
					po["mode"] = v
				case "obfs-host":
					po["host"] = v
				}
			}
			if len(po) > 0 {
				n.Raw["plugin-opts"] = po
			}
		case strings.HasPrefix(lowPlugin, "v2ray-plugin"):
			n.Raw["plugin"] = "v2ray-plugin"
			po := map[string]any{"mode": "websocket"}
			for _, kv := range strings.Split(plugin, ";")[1:] {
				k, v, _ := strings.Cut(kv, "=")
				switch strings.TrimSpace(k) {
				case "host":
					po["host"] = v
				case "path":
					po["path"] = v
				case "tls":
					po["tls"] = true
				}
			}
			n.Raw["plugin-opts"] = po
		}
	}
	return n, true
}

// ─────────────────────────────────────────────────────────────
// Trojan
// ─────────────────────────────────────────────────────────────

// parseTrojan 解析 trojan://password@host:port?params#tag
func parseTrojan(uri string) (db.ProxyPoolNode, bool) {
	body := strings.TrimPrefix(uri, "trojan://")
	body, fragName := splitFragment(body)
	body, q := splitQuery(body)

	at := strings.LastIndex(body, "@")
	if at <= 0 {
		return db.ProxyPoolNode{}, false
	}
	password, err := url.PathUnescape(body[:at])
	if err != nil {
		password = body[:at]
	}
	host, port, ok := splitHostPort(body[at+1:])
	if !ok || host == "" || password == "" {
		return db.ProxyPoolNode{}, false
	}

	n := newNode(fragName, "trojan", host, port)
	n.Raw["password"] = password
	n.Raw["udp"] = true
	n.Raw["skip-cert-verify"] = true // 机场自签证书很常见，不跳过会连不上
	transportOpts(n.Raw, q, host, fragName)
	// Trojan 协议**本身就跑在 TLS 上**，分享链接里通常不写 security=tls。
	// clash 配置要求显式 tls: true，漏了这个字段节点会连不上（握手按明文发）。
	if _, has := n.Raw["tls"]; !has {
		n.Raw["tls"] = true
	}
	if _, has := n.Raw["servername"]; !has {
		if sni := firstNonEmpty(q.Get("sni"), q.Get("peer"), q.Get("host"), host); sni != "" {
			n.Raw["servername"] = sni
		}
	}
	return n, true
}

// ─────────────────────────────────────────────────────────────
// VLESS
// ─────────────────────────────────────────────────────────────

// parseVless 解析 vless://uuid@host:port?encryption=none&security=tls&...#tag
func parseVless(uri string) (db.ProxyPoolNode, bool) {
	body := strings.TrimPrefix(uri, "vless://")
	body, fragName := splitFragment(body)
	body, q := splitQuery(body)

	at := strings.LastIndex(body, "@")
	if at <= 0 {
		return db.ProxyPoolNode{}, false
	}
	uuid := strings.TrimSpace(body[:at])
	host, port, ok := splitHostPort(body[at+1:])
	if !ok || host == "" || uuid == "" {
		return db.ProxyPoolNode{}, false
	}

	n := newNode(fragName, "vless", host, port)
	n.Raw["uuid"] = uuid
	if fl := q.Get("flow"); fl != "" {
		n.Raw["flow"] = fl
	}
	n.Raw["udp"] = true
	transportOpts(n.Raw, q, host, fragName)
	return n, true
}
