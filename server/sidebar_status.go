package server

// 侧边栏状态聚合。
//
// 为什么单独做一个接口，而不是让前端分别拉 tasks / c2 / proxy-pool：
//   · 侧栏在每一页都渲染，轮询开销要尽可能小
//   · /api/tasks 返回全部任务（含 goal/description 等大字段），
//     只为了算"几个在跑"而拉全量太浪费
//   · 一个接口一次往返，比三次并发请求更省
//
// 返回的都是计数和布尔，payload 几百字节，5 秒轮询可以忽略。
//
// 菜单从"导航"变成"态势面板"：任务跑没跑、代理通不通、C2 有没有人上线，
// 这些原本只有打开仪表盘才能看到，现在在侧栏一眼就有。

import (
	"net/http"
)

type sidebarStatus struct {
	TasksRunning     int  `json:"tasks_running"`
	TasksPaused      int  `json:"tasks_paused"`
	Findings         int  `json:"findings"`
	C2Sessions       int  `json:"c2_sessions"`
	PoolEnabled      bool `json:"pool_enabled"`
	PoolHealthy      bool `json:"pool_healthy"`
	PendingApprovals int  `json:"pending_approvals"`
	Assets           int  `json:"assets"`
}

func (s *Server) sidebarStatusHandler(w http.ResponseWriter, r *http.Request) {
	out := sidebarStatus{}
	pg := s.m.pg

	if pg != nil {
		// 任务：paused 优先于 status —— 暂停的任务 status 字段可能是陈旧的 running
		if rows, err := pg.Query(
			`select coalesce(status,''), coalesce(paused,false) from tasks`); err == nil {
			for rows.Next() {
				var st string
				var paused bool
				if err := rows.Scan(&st, &paused); err == nil {
					if paused {
						out.TasksPaused++
					} else if st == "running" {
						out.TasksRunning++
					}
				}
			}
			_ = rows.Close()
		}

		// findings 表没有 deleted_at（那是 tasks 的列），这里是照抄 tasks 的查询
		// 漏改了条件 —— 每次执行都报 "column deleted_at does not exist"，
		// 计数被 catch 成 0，于是侧边栏永远显示 0 个漏洞，哪怕库里堆满了。
		// findings 目前没有软删除机制（status 只有 confirmed / pending），
		// 直接全表计数即可。
		if err := pg.QueryRow(`select count(*) from findings`).Scan(&out.Findings); err != nil {
			out.Findings = 0
		}
		if err := pg.QueryRow(`select count(*) from c2_sessions`).Scan(&out.C2Sessions); err != nil {
			out.C2Sessions = 0
		}
		if err := pg.QueryRow(`select count(*) from assets`).Scan(&out.Assets); err != nil {
			out.Assets = 0
		}
	}

	// 代理池：状态来自内存 + 一次端口探测，不查库
	poolMgr.mu.Lock()
	running := poolMgr.running
	poolMgr.mu.Unlock()
	if p, err := s.m.pg.GetProxyPool(); err == nil && p != nil {
		out.PoolEnabled = p.Enabled
		// "健康" = 启用了且 mihomo 在监听。前置代理是否通不在这里探 ——
		// 那要走一次代理链，太慢，留给出口探测去报。
		out.PoolHealthy = p.Enabled && running
	}

	writeJSON(w, 200, out)
}
