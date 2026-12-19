package server

// 代理池与 guard 的接线：把「封禁检测」和「切换节点」接起来。
//
// 分工：
//   guard/ban.go   判定"这算不算被封"（纯文本匹配，无依赖）
//   本文件         收到判定后看代理池状态，决定要不要真去切
//
// 为什么要分两层而不是直接在 guard 里切：
//   guard 是 agent 执行链路的通用组件，不该反向依赖 server 的代理池实现。
//   注入回调让 guard 保持"只判定"的纯粹职责，也方便单测。

import (
	"fmt"
	"log"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/guard"
)

// installBanHandler 把封禁回调装到 manager 上（worker）和 agentGuard（planner/
// mainagent/chat）。
//
// 可以重复调用：每次调用都重新读一次代理池配置，所以用户改了开关之后
// 再调一次就能生效，不用重启服务。
func (s *Server) installBanHandler() {
	h := s.makeBanHandler()
	if s.m != nil {
		s.m.SetBanHandler(h)
	}
}

// makeBanHandler 构造回调。返回 nil 表示不检测（代理池没开自动切换）。
func (s *Server) makeBanHandler() guard.BanHandler {
	return func(reason string) (string, error) {
		pg := s.m.pg
		if pg == nil {
			return "", nil
		}
		p, err := pg.GetProxyPool()
		if err != nil || p == nil {
			return "", nil
		}
		// 三个前提都满足才切：已启用、开了自动切换、mihomo 在跑
		if !p.Enabled || !p.AutoSwitch || !poolMgr.running {
			log.Printf("[proxy-pool] 跳过换节点(%s): enabled=%v auto_switch=%v mihomo_running=%v",
				reason, p.Enabled, p.AutoSwitch, poolMgr.running)
			return "", nil
		}

		// 手动固定节点时不自动切 —— 用户明确要求用某个 IP，
		// 我们擅自换掉会让人摸不着头脑。改为只记一次错误提示。
		if p.ActiveName != "" {
			p.LastError = "命中封禁（" + reason + "），但当前是手动固定节点，未自动切换"
			_ = pg.SaveProxyPool(p)
			return "", nil
		}

		switched, verified, rerr := s.rotateAndVerify(p, 3)
		if rerr != nil {
			p.FailCount++
			p.LastError = "换节点失败: " + rerr.Error()
			_ = pg.SaveProxyPool(p)
			log.Printf("[proxy-pool] 封禁命中(%s) 但换节点失败: %v", reason, rerr)
			return "", rerr
		}

		p.FailCount = 0

		// 耗尽判定：短窗口内切换次数达到节点数 = 轮完一圈仍被封。
		// 此时继续轮转毫无意义（每个节点都试过了），关掉自动切换并写明原因，
		// 让用户去换地区或换服务商 —— 而不是让 agent 以为换了 IP 继续白跑。
		if exhausted, cnt := noteBanRotate(len(p.Nodes)); exhausted {
			p.AutoSwitch = false
			p.LastError = fmt.Sprintf(
				"最近 %d 分钟连续切换 %d 次仍命中封禁（共 %d 个节点），节点池可能已全部被封。"+
					"已暂停自动切换，建议换国家/地区或换服务商后重新启用。",
				int(banRotateWindow.Minutes()), cnt, len(p.Nodes))
			_ = pg.SaveProxyPool(p)
			log.Printf("[proxy-pool] 节点池疑似耗尽：%d 次切换（%d 节点）仍被封，已暂停自动切换", cnt, len(p.Nodes))
			return switched, nil // 本次切换本身是成功的
		}

		if !verified {
			p.LastError = fmt.Sprintf("切到节点 %s 后出口探测仍失败（TLS 握手不通），节点池可能整体劣化，建议换地区/服务商", switched)
			log.Printf("[proxy-pool] 切到 %s 后出口探测失败，已记录 LastError", switched)
		} else {
			p.LastError = ""
		}
		_ = pg.SaveProxyPool(p)
		if verified {
			log.Printf("[proxy-pool] 封禁命中(%s) -> 已切到节点 %s（出口已验证）", reason, switched)
		} else {
			log.Printf("[proxy-pool] 封禁命中(%s) -> 已切到节点 %s（出口验证未通过）", reason, switched)
		}
		return switched, nil
	}
}

// restoreProxyPool 在服务启动时恢复代理池状态。
//
// 场景：上次退出时代理池是开着的，重启后 mihomo 进程没了。
// 这里重新拉起来，避免用户以为还在用代理、实际已经直连出去。
func (s *Server) restoreProxyPool() {
	pg := s.m.pg
	if pg == nil {
		return
	}
	p, err := pg.GetProxyPool()
	if err != nil || p == nil || !p.Enabled {
		s.installBanHandler()
		return
	}
	if len(p.Nodes) == 0 {
		// 开着但没节点（异常状态），关掉避免 global_proxy 指向死地址
		p.Enabled = false
		_ = pg.SaveProxyPool(p)
		s.installBanHandler()
		return
	}

	// 内置前置要先恢复：代理池节点配置里 dialer-proxy 指向它。
	if p.BuiltinUpstream {
		if err := s.StartBuiltinUpstream(p); err != nil {
			p.BuiltinUpstreamErr = err.Error()
			// 前置起不来，代理池的节点全部连不通 —— 当成启动失败处理
			p.Enabled = false
			p.LastError = "内置前置恢复失败: " + err.Error()
			_ = pg.SaveProxyPool(p)
			if s.m.GlobalProxy() == db.ProxyPoolURL() {
				_ = s.m.SetGlobalProxy("")
			}
			log.Printf("[proxy-pool] 内置前置恢复失败，已退回直连: %v", err)
			s.installBanHandler()
			return
		}
		_ = pg.SaveProxyPool(p)
	}

	if err := s.startMihomo(p); err != nil {
		p.Enabled = false
		p.LastError = "启动恢复失败: " + err.Error()
		_ = pg.SaveProxyPool(p)
		// global_proxy 还指着本地端口，但进程没起来 → 全部请求会失败。
		// 清掉，退回直连，至少还能用。
		if s.m.GlobalProxy() == db.ProxyPoolURL() {
			_ = s.m.SetGlobalProxy("")
		}
		log.Printf("[proxy-pool] 启动恢复失败，已退回直连: %v", err)
		s.installBanHandler()
		return
	}

	// 恢复成功：确保 global_proxy 仍指向本地端口
	if s.m.GlobalProxy() != db.ProxyPoolURL() {
		_ = s.m.SetGlobalProxy(db.ProxyPoolURL())
	}
	log.Printf("[proxy-pool] 已恢复，%d 个节点，当前 %s", len(p.Nodes), poolCurrentNode())
	s.installBanHandler()
}

// proxyPoolEnable/Disable 改完状态后要重装 handler —— 开关变了，判定逻辑跟着变。
func (s *Server) refreshBanHandler() {
	if s.m != nil {
		s.m.banHandler = s.makeBanHandler()
	}
	time.Sleep(0) // 占位：保留调用点语义清晰，实际无需等待
}
