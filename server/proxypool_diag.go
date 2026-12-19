package server

// 出口探测失败时的分级诊断。
//
// 背景：网关型代理池强依赖「前置代理」（本机 → 前置 → 网关 → 目标）。
// 前置一挂，表现和"目标封了你"完全一样：出口 IP 探测失败、节点全部超时。
// 用户看到只有一句 "Get https://api.ipify.org: EOF"，根本判断不出
// 是自己的代理客户端没开，还是服务商那边出了问题。
//
// 这里把失败原因拆成两级：
//   前置不可达  → 明确说"请确认代理客户端在运行"
//   前置正常    → 说明问题在服务商侧（余额/白名单/地区限制）
//
// 只做本地 TCP 探测，不发起真实代理请求 —— 诊断本身不能又慢又不稳。

import (
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

// tcpReachable 判断 host:port 能不能建立 TCP 连接。
func tcpReachable(host, port string, timeout time.Duration) bool {
	if host == "" || port == "" {
		return false
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), timeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// diagnoseUpstream 对前置代理做一次快速可达性检查，返回给人看的提示。
//
// 返回空字符串表示"没配前置"或"前置是通的"（无需额外提示）。
func diagnoseUpstream(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// 允许用户填 "127.0.0.1:7892" 这种不带 scheme 的写法
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return fmt.Sprintf("前置代理地址无法解析：%s", raw)
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "8080"
		}
	}
	if !tcpReachable(u.Hostname(), port, 2*time.Second) {
		return fmt.Sprintf("前置代理 %s:%s 不可达 —— 请确认那个代理客户端正在运行", u.Hostname(), port)
	}
	return "前置代理可达，但网关连接失败 —— 请检查服务商余额 / 白名单 / 地区限制"
}
