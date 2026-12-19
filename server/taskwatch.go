package server

// 任务卡死探针：每 2 分钟扫一遍"看起来在跑、实际没人干活"的任务。
//
// 为什么需要（2026-12-11 事故）：163.61.44.192 上 4 个任务的 key 失效后，
// 意图一直挂在 open，任务列表仍显示在跑，直到一周后靠人翻日志才发现。
// 这里不改调度逻辑，只负责"看见并报出来"，让卡死从"沉默一周"变成"2 分钟内可见"。

import (
	"context"
	"log"
	"strconv"
	"time"

	pgdb "github.com/Autumn-27/artex/db"
)

const (
	taskWatchInterval = 2 * time.Minute
	// open 意图超过这个年龄且没有任何 running worker → 判定卡死
	taskWatchIntentAge = 8 * time.Minute
	// 任务创建后多久必须进入 running
	taskWatchStartGrace = 3 * time.Minute
)

type stuckTask struct {
	ID        string
	Status    string
	OpenOld   int // 最老 open 意图的年龄（分钟）
	Running   int // 正在跑的 worker 数
	Remark    string
}

// startTaskWatch 启动卡死探针循环。ctx 结束即退出。
func (s *Server) startTaskWatch(ctx context.Context) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(60 * time.Second): // 避开冷启动
		}
		t := time.NewTicker(taskWatchInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.runTaskWatchOnce()
			}
		}
	}()
}

// runTaskWatchOnce 扫一次：找出卡死任务，写一条明确日志（面板与日志都能看到）。
func (s *Server) runTaskWatchOnce() {
	if s.m == nil || s.m.pg == nil {
		return
	}
	rows, err := s.m.pg.Query(`
SELECT t.id::text,
       t.status,
       coalesce(round(extract(epoch from now() - min(n.created_at)) / 60), 0)::int AS open_old,
       (SELECT count(*) FROM agent_runs r WHERE r.task_id = t.id AND r.state = 'running')::int AS running,
       coalesce(t.remark, '')
  FROM tasks t
  LEFT JOIN exploration_nodes n
         ON n.exploration_id = t.exploration_id
        AND n.kind = 'intent' AND n.state = 'open'
 WHERE t.deleted_at IS NULL
   AND t.status IN ('created', 'running')
 GROUP BY t.id, t.status, t.remark`)
	if err != nil {
		return
	}
	defer rows.Close()

	var stuck []stuckTask
	for rows.Next() {
		var st stuckTask
		if err := rows.Scan(&st.ID, &st.Status, &st.OpenOld, &st.Running, &st.Remark); err != nil {
			continue
		}
		if isStuck(st.Status, st.OpenOld, st.Running) {
			stuck = append(stuck, st)
		}
	}
	if len(stuck) == 0 {
		return
	}

	for _, st := range stuck {
		log.Printf("[taskwatch] task %s 卡死：status=%s 最老 open 意图 %d 分钟 · running worker=%d · remark=%q"+
			"（处置：看 planner 日志是否 LLM 401/400；换 key 或归档任务）",
			st.ID, st.Status, st.OpenOld, st.Running, st.Remark)

		// 写进 remark，让面板任务列表直接可见（只写一次：已有同内容就跳过）
		if st.Remark == "" || len(st.Remark) < 8 {
			remark := "疑似卡死：无 worker 且在跑的意图已等待 " + strconv.Itoa(st.OpenOld) + " 分钟，请检查模型 key / 归档任务"
			if _, err := s.m.UpdateTaskMetadata(st.ID, pgdb.TaskPatch{Remark: &remark}); err != nil {
				log.Printf("[taskwatch] task %s 写 remark 失败: %v", st.ID, err)
			}
		}
	}
}

// isStuck 是判定的唯一口径（单测直接覆盖它）：
//   · created 超过宽限还没有 running worker → 没启动起来
//   · open 意图超过阈值且没有任何 running worker → 没人领
func isStuck(status string, openOldMin, running int) bool {
	if running > 0 {
		return false
	}
	if status == "created" && openOldMin >= int(taskWatchStartGrace.Minutes()) {
		return true
	}
	return openOldMin >= int(taskWatchIntentAge.Minutes())
}
