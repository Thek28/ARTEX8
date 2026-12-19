package server

// mihomo 启动容错：坏节点不能拖垮整个代理池。
//
// 实测事故：订阅里混进一个 config 有问题的节点（比如 Reality 公钥格式不对），
// mihomo 直接 `level=fatal msg="Parse config error: proxy 3: invalid REALITY public key"`
// 然后退出 —— 整个代理池起不来，用户看到的是"启用失败"，而真正原因只是
// 30 个节点里的第 4 个坏了。
//
// 处理方式：解析 mihomo 的报错拿到坏节点下标，剔掉它重试，直到能起来。
// mihomo 报错格式很稳定：`Parse config error: proxy <index>: <reason>`
// 下标是 0-based，对应 proxies 数组。
//
// 为什么不在解析阶段就校验：
//   各协议的可选字段极多（Reality 公钥、各类 plugin 参数、grpc service name…），
//   在 Go 侧复刻 mihomo 的校验逻辑既不现实也容易和上游版本漂移。
//   让 mihomo 自己当校验器，我们再按它的话剔除，是成本最低且不会过时的做法。

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// maxDropNodes 是最多剔除多少个节点。
//
// 设 8：正常的订阅里坏节点是极少数（证书过期、公钥写错）。
// 如果一个订阅坏到要剔 8 个以上，说明它本身有问题，该让用户去换订阅，
// 而不是在这儿无限重试（每次重试都要起一次进程 + 等超时，几十秒起步）。
const maxDropNodes = 8

// badProxyRe 匹配 mihomo 的解析错误：`Parse config error: proxy 3: invalid ...`
var badProxyRe = regexp.MustCompile(`Parse config error:\s*proxy\s+(\d+)\s*:\s*(.+)`)

// mihomoStartError 是启动失败的结构化错误。
type mihomoStartError struct {
	msg      string
	badIndex int // 坏节点下标；-1 表示不是单个节点的问题
	reason   string
}

func (e *mihomoStartError) Error() string { return e.msg }

// classifyMihomoFailure 从日志尾部里找 mihomo 的 fatal 原因。
//
// 返回 (坏节点下标, 原因)。不是节点配置问题时返回 -1。
func classifyMihomoFailure(logs []string) (int, string) {
	// 从后往前找：最新的 fatal 最能说明本次启动失败的原因
	for i := len(logs) - 1; i >= 0; i-- {
		m := badProxyRe.FindStringSubmatch(logs[i])
		if m == nil {
			continue
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		// mihomo 的日志是 `msg="Parse config error: proxy 3: invalid XXX"`
		// 正则抓到的是引号内的内容，末尾常带一个残留的引号，去掉。
		reason := strings.TrimSpace(m[2])
		reason = strings.Trim(reason, `"'`)
		return idx, reason
	}
	return -1, ""
}

// startMihomoWithFallback 逐次剔除坏节点直到 mihomo 能起来。
//
// 返回实际生效的节点列表（可能比传入的少）和被剔除的说明。
func (s *Server) startMihomoWithFallback(p *db.ProxyPool) ([]db.ProxyPoolNode, []string, error) {
	nodes := append([]db.ProxyPoolNode(nil), p.Nodes...)
	var dropped []string

	for attempt := 0; attempt <= maxDropNodes; attempt++ {
		if len(nodes) == 0 {
			return nil, dropped, fmt.Errorf("所有节点都无法被 mihomo 接受（已剔除 %d 个）", len(dropped))
		}

		// 用当前节点集试启动
		// 注意：这里必须把 Kind / Gateway 一并带过去。
		// 只复制 Nodes 会让 buildMihomoConfig 把池当成 subscription，
		// 于是「前置代理(dialer-proxy)」整段逻辑被跳过 —— 表现就是
		// 从「换一批 IP」触发能生成 dialer-proxy，但停用再启用就丢了。
		tmp := &db.ProxyPool{
			Kind:            p.Kind,
			Gateway:         p.Gateway,
			Static:          p.Static, // 漏了它，静态池的前置代理(dialer-proxy)整段会被跳过
			SubscriptionURL: p.SubscriptionURL,
			Nodes:           nodes,
			ActiveName:      p.ActiveName,
			AutoSwitch:      p.AutoSwitch,
		}
		err := s.startMihomoOnce(tmp)
		if err == nil {
			return nodes, dropped, nil
		}

		// 看日志判断是不是某个节点的问题
		poolMgr.mu.Lock()
		logs := append([]string(nil), poolMgr.logTail...)
		poolMgr.mu.Unlock()

		idx, reason := classifyMihomoFailure(logs)
		if idx < 0 || idx >= len(nodes) {
			// 不是单节点配置问题（端口占用、二进制缺失、权限…），直接返回
			return nil, dropped, err
		}

		bad := nodes[idx]
		dropped = append(dropped, fmt.Sprintf("%s（%s）", bad.Name, reason))
		nodes = append(nodes[:idx], nodes[idx+1:]...)

		// 手动固定的节点被剔掉了，就改回自动选
		if p.ActiveName == bad.Name {
			p.ActiveName = ""
		}
	}

	return nil, dropped, fmt.Errorf("剔除 %d 个坏节点后仍无法启动，请检查订阅", len(dropped))
}
