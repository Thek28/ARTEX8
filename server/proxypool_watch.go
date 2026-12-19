package server

// mihomo 进程守护：挂了自动拉起。
//
// 为什么需要：网关型/订阅型代理池都靠一个 mihomo 子进程转发。它会因为
// 各种原因退出 —— 前置代理断开导致配置重载失败、系统内存回收、用户误杀。
// 进程一死，`global_proxy` 还指着 17890，所有 agent 流量直接失败，
// 而跑任务的用户往往几十分钟后才发现。
//
// 策略：
//   · 每 30 秒检查一次（用 Dial 判断端口，TIME_WAIT 不会误判）
//   · 只在「池是 enabled 但进程没了」时重启
//   · 指数退避，避免崩溃循环把 CPU 打满
//   · 连续失败到上限就放弃并写明原因，等用户人工处理
//
// 不做更激进的实时监控（inotify/进程退出回调）：
//   30 秒的恢复延迟对"跑几分钟到几小时的任务"完全够用，
//   而轮询实现简单、不会因为信号处理复杂而出错。

import (
	"log"
	"time"
)

const (
	proxyWatchInterval = 30 * time.Second
	proxyMaxRestarts   = 5
)

// proxyBackoff 返回第 n 次失败后应该等多久再试。
func proxyBackoff(n int) time.Duration {
	switch {
	case n <= 1:
		return 5 * time.Second
	case n == 2:
		return 15 * time.Second
	case n == 3:
		return 30 * time.Second
	default:
		return 60 * time.Second
	}
}

// watchProxyPool 是常驻的守护循环。
func (s *Server) watchProxyPool() {
	t := time.NewTicker(proxyWatchInterval)
	defer t.Stop()

	var fails int
	var nextTry time.Time
	var gaveUp bool

	for range t.C {
		pg := s.m.pg
		if pg == nil {
			continue
		}

		// 1) 进程状态
		poolMgr.mu.Lock()
		running := poolMgr.running
		poolMgr.mu.Unlock()

		if !running {
			// 没在跑：走下面的「按需拉起」逻辑
		} else if !s.poolDead() {
			// 进程活着，且 API 端口没长时间失联 —— 正常，不做任何动作。
			fails = 0
			gaveUp = false
			continue
		} else {
			// 进程真退出了（stdout EOF），或 API 端口超过 poolAPIWindow 没响应。
			poolMgr.mu.Lock()
			poolMgr.running = false
			poolMgr.mu.Unlock()
			log.Printf("[proxy-pool] mihomo 已退出（API 端口连续 %s 无响应或进程结束），准备自动重启",
				poolAPIWindow)
		}

		// 2) 只恢复「用户明确启用过」的池
		p, err := pg.GetProxyPool()
		if err != nil || p == nil || !p.Enabled || len(p.Nodes) == 0 {
			continue
		}
		if gaveUp || time.Now().Before(nextTry) {
			continue
		}

		if err := s.startMihomo(p); err != nil {
			fails++
			p.LastError = "mihomo 自动重启失败: " + err.Error()
			_ = pg.SaveProxyPool(p)
			if fails >= proxyMaxRestarts {
				gaveUp = true
				p.LastError = "mihomo 连续 " + itoa(int64(proxyMaxRestarts)) + " 次重启失败，已停止自动恢复，请手动「启用」或查看日志"
				_ = pg.SaveProxyPool(p)
				log.Printf("[proxy-pool] mihomo 重启连续失败 %d 次，放弃自动恢复", fails)
			} else {
				nextTry = time.Now().Add(proxyBackoff(fails))
				log.Printf("[proxy-pool] mihomo 重启失败(%d/%d): %v，%s 后重试",
					fails, proxyMaxRestarts, err, proxyBackoff(fails))
			}
			continue
		}

		fails = 0
		gaveUp = false
		p.LastError = ""
		_ = pg.SaveProxyPool(p)
		log.Printf("[proxy-pool] mihomo 已自动恢复，当前节点 %s", poolCurrentNode())
	}
}
