package server

// 模型"兜底钉死"的自动回退(2026-12-09)。
//
// 背景：178.98.31.122 上客户反馈"任务老是自己切到无审模型"。查下来是两处
// 只进不出的写入：
//
//  1. plannerToFallback 在"规划停摆"时把 tasks.agent_llm_overrides.planner
//     写成兜底 profile，**没有任何清除时机**，一旦写入该任务此后每轮规划都
//     走兜底模型；
//  2. 任务 LLM 链在额度耗尽时把 active_llm_profile_id 顺延到下一个 profile，
//     主 profile 恢复后也**不会自己切回来**。
//
// 这个文件提供一个周期性"回切探测"：到了冷却时间就把指针拨回链首 / 删掉
// planner 兜底，让下一轮调用去试主模型。试失败的话既有逻辑会再次顺延，
// 净效果是"每 N 分钟重试一次主模型"，而不是"永久钉在兜底上"。
//
// 设计取舍：
//   · 只改指针，不碰 provider 缓存，也不打断正在跑的请求；
//   · 冷却期内不反复折腾（默认 10 分钟），避免主模型长期不可用时来回抖；
//   · 兜底等于用户显式配置的固定模型时不回切（那是用户的选择，不是故障残留）。

import (
	"context"
	"log"
	"sync"
	"time"
)

// plannerPinnedAt 记 planner 兜底是什么时候钉上去的（taskID -> time.Time）。
// 进程重启后为空：此时按"已过期"处理，下一轮就把 override 解绑重试主模型
// —— 重启本来就是一次干净的重试机会。
var plannerPinnedAt sync.Map

func markPlannerPin(taskID int64) {
	plannerPinnedAt.Store(taskID, time.Now())
}

// markPlannerPinStr 供 engine 侧调用（Task.ID 是字符串）。
func markPlannerPinStr(taskID string) {
	if n, err := parseTaskID(taskID); err == nil && n > 0 {
		markPlannerPin(n)
	}
}

func plannerPinAge(taskID int64) (time.Time, bool) {
	v, ok := plannerPinnedAt.Load(taskID)
	if !ok {
		return time.Time{}, false
	}
	t, _ := v.(time.Time)
	return t, true
}

func clearPlannerPin(taskID int64) { plannerPinnedAt.Delete(taskID) }

// plannerPinAgeStr 供字符串任务号查询。
func plannerPinAgeStr(taskID string) (time.Time, bool) {
	if n, err := parseTaskID(taskID); err == nil && n > 0 {
		return plannerPinAge(n)
	}
	return time.Time{}, false
}

const (
	// chainProbeInterval 两次回切探测的间隔。
	chainProbeInterval = 10 * time.Minute
	// plannerFallbackTTL planner 兜底钉死的存活时间：超过就把 override 删掉，
	// 让 planner 回到主模型试一次。
	plannerFallbackTTL = 20 * time.Minute
)

// startLLMRecovery 启动回切探测循环。ctx 结束即退出。
func (s *Server) startLLMRecovery(ctx context.Context) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	go func() {
		// 启动后先等一轮，避开冷启动时的迁移/播种高峰。
		select {
		case <-ctx.Done():
			return
		case <-time.After(90 * time.Second):
		}
		t := time.NewTicker(chainProbeInterval)
		defer t.Stop()
		s.runLLMRecoveryOnce()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.runLLMRecoveryOnce()
			}
		}
	}()
}

// runLLMRecoveryOnce 做一轮回切：任务链拨回链首 + 过期 planner 兜底解绑。
func (s *Server) runLLMRecoveryOnce() {
	if s == nil || s.m == nil {
		return
	}
	pg := s.m.pg
	if pg == nil {
		return
	}
	// ① 任务 LLM 链：active 不在链首的任务，把 active 拨回链首。
	rows, err := pg.Query(
		`SELECT t.id, t.active_llm_profile_id, (SELECT p.profile_id FROM task_llm_profiles p
		    WHERE p.task_id = t.id ORDER BY p.position LIMIT 1)
		   FROM tasks t
		  WHERE t.active_llm_profile_id IS NOT NULL
		    AND EXISTS (SELECT 1 FROM task_llm_profiles p WHERE p.task_id = t.id)
		    AND t.active_llm_profile_id <> (SELECT p.profile_id FROM task_llm_profiles p
		                                     WHERE p.task_id = t.id ORDER BY p.position LIMIT 1)`)
	if err != nil {
		log.Printf("[llm-recovery] 读取待回切任务失败: %v", err)
		return
	}
	type pending struct{ taskID, cur, head int64 }
	var list []pending
	if rows != nil {
		defer rows.Close()
		for rows.Next() {
			var p pending
			if err := rows.Scan(&p.taskID, &p.cur, &p.head); err == nil && p.head > 0 && p.head != p.cur {
				list = append(list, p)
			}
		}
	}
	for _, p := range list {
		if _, err := pg.Exec(`UPDATE tasks SET active_llm_profile_id=$2 WHERE id=$1 AND active_llm_profile_id=$3`,
			p.taskID, p.head, p.cur); err != nil {
			log.Printf("[llm-recovery] task %d 回切 #%d 失败: %v", p.taskID, p.head, err)
			continue
		}
		log.Printf("[llm-recovery] task %d 链指针回切: #%d → #%d（重试主模型）", p.taskID, p.cur, p.head)
	}

	// ② planner 兜底：超过 TTL 的解绑，让下一轮规划回主模型。
	fbRaw, _, _ := pg.GetSetting(settingArmorFallbackProfile)
	fb := parseInt64(fbRaw)
	type pin struct {
		taskID  int64
		value   int64
		updated time.Time
	}
	pr, err := pg.Query(
		`SELECT id, coalesce((agent_llm_overrides->>'planner')::bigint, 0)
		   FROM tasks
		  WHERE agent_llm_overrides ? 'planner'`)
	if err == nil && pr != nil {
		defer pr.Close()
		for pr.Next() {
			var p pin
			if err := pr.Scan(&p.taskID, &p.value); err != nil || p.value <= 0 {
				continue
			}
			// 用户显式把 planner 指到某个模型（不是兜底模型）时不动它。
			if fb > 0 && p.value != fb {
				continue
			}
			if pinned, ok := plannerPinAge(p.taskID); ok && time.Since(pinned) < plannerFallbackTTL {
				continue // 还在冷却期
			}
			if _, err := pg.Exec(
				`UPDATE tasks SET agent_llm_overrides = agent_llm_overrides - 'planner' WHERE id=$1`, p.taskID); err != nil {
				log.Printf("[llm-recovery] task %d 解绑 planner 兜底失败: %v", p.taskID, err)
				continue
			}
			clearPlannerPin(p.taskID)
			log.Printf("[llm-recovery] task %d planner 兜底到期，已解绑（回主模型探测）", p.taskID)
		}
	}
}
