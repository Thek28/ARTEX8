package server

// 内网可达性门控：没有 SSRF / shell / 隧道，就不能对内网地址动手。
//
// 为什么需要这层：
//   内网 IP（10/8、172.16/12、192.168/16）从攻击机直连通常根本到不了 ——
//   发出去的 nmap/curl 全是超时。白烧 token 事小，真有双网卡能连上时，
//   对着别人的内网段盲目发包就成了越界。
//
// 判据（与 StrikeAgent_AtkBrain-Flash 的 intranet_reach 同构，按 ARTEX 的
// 会话/隧道模型重写）：
//   目标属于内网地址
//   └─ 本任务已有可用隧道（tunnel）或活着的会话（session）
//      ├─ 有 → 放行，并要求经该通道访问（agent 侧提示）
//      └─ 无 → 拒绝，说明"先建立立足点/隧道"
//
// 注意：这里的"内网"指 RFC1918 与回环。用户把目标显式登记进 scope 时，
// 由 guard 那层做授权判断；本函数只管"技术上到不到得了"。

import (
	"fmt"
	"net"
	"strings"
)

// IntranetVerdict 内网可达性判定结果。
type IntranetVerdict struct {
	IsIntranet bool   `json:"is_intranet"`
	Allowed    bool   `json:"allowed"`
	Reason     string `json:"reason,omitempty"`
	Via        string `json:"via,omitempty"` // 允许时说明该经哪条通道
}

// 消息文案（agent 会直接看到，要能照着做）
const (
	msgNoPrecondition = "该主机是内网地址，但本任务还没有可用立足点（会话/隧道/SSRF）。" +
		"先在已授权的外网入口上拿到 shell，或用 tunnel_* 建好隧道，经它访问该内网主机；禁止从本机直连。"
	msgMustViaCapability = "该主机是内网地址，必须经已有隧道/会话访问（socks5 代理或 session_exec），不要从本机直连。"
)

// ClassifyIntranet 判断一个 host 是否属于内网/回环地址。
func ClassifyIntranet(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	// 去掉端口、IPv6 方括号
	if strings.HasPrefix(h, "[") {
		if i := strings.Index(h, "]"); i > 0 {
			h = h[1:i]
		}
	} else if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h[i+1:], ":") {
		// host:port 形式（IPv4）
		if _, err := net.LookupPort("tcp", h[i+1:]); err == nil {
			h = h[:i]
		}
	}
	ip := net.ParseIP(h)
	if ip == nil {
		// 域名不在此判断（可能解析到公网，也可能解析到内网 —— 交给 guard 的 scope）
		return false
	}
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}

// CheckIntranetReach 判断能否对目标动手。
// hasCapability=true 表示本任务已有可用隧道或活着的会话。
func CheckIntranetReach(host string, hasCapability bool, capabilityKind string) IntranetVerdict {
	if !ClassifyIntranet(host) {
		return IntranetVerdict{IsIntranet: false, Allowed: true}
	}
	if !hasCapability {
		return IntranetVerdict{
			IsIntranet: true,
			Allowed:    false,
			Reason:     msgNoPrecondition,
		}
	}
	via := capabilityKind
	if via == "" {
		via = "隧道/会话"
	}
	return IntranetVerdict{
		IsIntranet: true,
		Allowed:    true,
		Via:        via,
		Reason:     msgMustViaCapability,
	}
}

// intranetReachHint 给 agent 看的一句话提示（仅供提示词拼接用，不阻断）。
func intranetReachHint(host string, hasCapability bool) string {
	v := CheckIntranetReach(host, hasCapability, "")
	if !v.IsIntranet {
		return ""
	}
	if !v.Allowed {
		return fmt.Sprintf("【内网可达性】%s 是内网地址，%s", host, v.Reason)
	}
	return fmt.Sprintf("【内网可达性】%s 是内网地址，%s", host, v.Reason)
}
