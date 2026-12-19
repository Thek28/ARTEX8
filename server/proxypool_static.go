package server

// 静态代理池：一份「固定 IP:端口 + 账密」的清单，每行一条。
//
// 和另外两种池的区别：
//
//	subscription —— 机场订阅，给你一堆节点（vmess/ss/trojan）
//	gateway      —— 住宅网关，一个入口 + sid 参数动态换 IP
//	static       —— 长效静态 ISP（ClipProxy 静态 IP 那种），固定 IP、固定账密，
//	                一条一条买，买几条就有几条
//
// 为什么需要它：ClipProxy 的静态 IP 和它的网关一样拒绝大陆 IP 直连
// （实测 403 errorMsg: Mainland China IP x.x.x.x banned）。所以每条静态代理
// 都得先经一个能出国的前置代理才连得上 —— mihomo 里用 dialer-proxy 表达：
//
//	本机 → 前置(127.0.0.1:7892) → 203.0.113.10:443 → 目标
//
// 这一条链正好也是网关型池在用的机制，所以两者共用 buildUpstreamProxy。

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	pgdb "github.com/Autumn-27/artex/db"
)

const (
	// staticNodePrefix 是静态代理节点的名字前缀。buildMihomoConfig 用它
	// 把节点分成「静态」和「网关」两组，拼成静态优先的 fallback 链。
	staticNodePrefix = "ST-"
)

// parseStaticLines 把用户粘贴的清单解析成 node 定义。
//
// 每行支持三种写法（前两种是服务商直接给的，第三种是手抄）：
//
//	socks5://user:pass@host:port
//	http://user:pass@host:port
//	host:port|user|pass
//
// 空行和 # 开头的注释行忽略。解析失败的行收集到 errs 里返回，不静默丢弃 ——
// 用户粘了 20 行只成功 18 行时，必须告诉他哪两行有问题。
func parseStaticLines(text string, defaultScheme string) ([]pgdb.ProxyPoolNode, []string) {
	if defaultScheme == "" {
		defaultScheme = "http"
	}
	var out []pgdb.ProxyPoolNode
	var errs []string

	for idx, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lineNo := idx + 1

		var scheme, host string
		var port int
		var user, pass string

		if strings.Contains(line, "://") {
			// ① 服务商给的完整 URL
			u, err := url.Parse(line)
			if err != nil || u.Host == "" {
				errs = append(errs, fmt.Sprintf("第 %d 行格式不对：%s", lineNo, line))
				continue
			}
			scheme = strings.ToLower(u.Scheme)
			host = u.Hostname()
			if p := u.Port(); p != "" {
				port, _ = strconv.Atoi(p)
			}
			if u.User != nil {
				user = u.User.Username()
				pass, _ = u.User.Password()
			}
		} else {
			// ② host:port|user|pass
			parts := strings.Split(line, "|")
			if len(parts) < 3 {
				errs = append(errs, fmt.Sprintf("第 %d 行需要 host:port|user|pass：%s", lineNo, line))
				continue
			}
			hp := strings.TrimSpace(parts[0])
			user = strings.TrimSpace(parts[1])
			pass = strings.TrimSpace(parts[2])
			lastColon := strings.LastIndex(hp, ":")
			if lastColon <= 0 {
				errs = append(errs, fmt.Sprintf("第 %d 行缺少端口：%s", lineNo, hp))
				continue
			}
			host = hp[:lastColon]
			port, _ = strconv.Atoi(hp[lastColon+1:])
			scheme = defaultScheme
		}

		if scheme == "socks5h" {
			scheme = "socks5"
		}
		if scheme != "http" && scheme != "https" && scheme != "socks5" {
			errs = append(errs, fmt.Sprintf("第 %d 行协议不支持（%s）：%s", lineNo, scheme, line))
			continue
		}
		if host == "" || port <= 0 {
			errs = append(errs, fmt.Sprintf("第 %d 行地址不完整：%s", lineNo, line))
			continue
		}

		name := fmt.Sprintf("%s%02d", staticNodePrefix, len(out)+1)
		rawMap := map[string]any{
			"name":   name,
			"type":   scheme,
			"server": host,
			"port":   port,
			"udp":    true,
		}
		if user != "" {
			rawMap["username"] = user
			rawMap["password"] = pass
		}
		out = append(out, pgdb.ProxyPoolNode{
			Name:   name,
			Server: host,
			Port:   port,
			Type:   scheme,
			Raw:    rawMap,
		})
	}
	return out, errs
}

// mergeStaticNodes 把新的静态节点接在原有网关节点后面。
//
// 语义：静态节点永远以本次粘贴的清单为准（旧 ST-* 全丢），
// 网关节点原样保留（它们是网关配置生成的，不归这里管）。
func mergeStaticNodes(fresh []pgdb.ProxyPoolNode, prev []pgdb.ProxyPoolNode) []pgdb.ProxyPoolNode {
	out := make([]pgdb.ProxyPoolNode, 0, len(fresh)+len(prev))
	out = append(out, fresh...)
	for _, n := range prev {
		if strings.HasPrefix(n.Name, staticNodePrefix) {
			continue // 旧静态节点作废
		}
		out = append(out, n)
	}
	return out
}
