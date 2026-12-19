package server

// LLM 失败的处理策略：把"错误类型"变成"任务状态"。
//
// 背景（2026-12-11 事故）：163.61.44.192 上 4 个任务的 key 失效（401），
// planner 每轮重试一次、每轮都失败，日志刷了整晚，任务界面仍显示"在规划"，
// 靠人翻日志才能发现。这里做两件事：
//   1) 鉴权 / 额度错误：把任务置 blocked + 写清原因，等运营换 key 后手动恢复；
//   2) 上下文超限：不让它当普通错误刷屏，打一条"需要压缩"的定向日志。
//
// 只处理"确定性不可重试"的错误，网络抖动仍交给原有重试逻辑。

import (
	"log"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/llm"

	pgdb "github.com/Autumn-27/artex/db"
)

// llmBlockTracker 记录每个任务最近一次"确定不可重试"的错误类型，
// 只在该类型首次出现时落库/告警，避免每轮重复写。
type llmBlockTracker struct {
	mu    sync.Mutex
	last  map[string]string // taskID → 错误类别
	count map[string]int    // taskID|kind → 连续出现次数
}

func newLLMBlockTracker() *llmBlockTracker {
	return &llmBlockTracker{last: map[string]string{}, count: map[string]int{}}
}

// note 记录一次失败，返回 (是否首次该类失败, 连续次数)。
//
// 为什么要计数：单次 403/401 可能来自渠道链里的某一条 profile，
// 上层还有切档机会；连续两次同因才说明"整条链都不行"，此时才置 blocked，
// 避免一次偶发 403 就把任务停掉。
func (b *llmBlockTracker) note(taskID, kind string) (first bool, count int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	first = b.last[taskID] != kind
	b.last[taskID] = kind
	k := taskID + "|" + kind
	b.count[k]++
	return first, b.count[k]
}

// clear 在任务恢复正常（规划成功）时调用，使下次再出问题能重新告警。
func (b *llmBlockTracker) clear(taskID string) {
	b.mu.Lock()
	delete(b.last, taskID)
	for k := range b.count {
		if len(k) > len(taskID) && k[:len(taskID)] == taskID {
			delete(b.count, k)
		}
	}
	b.mu.Unlock()
}

// blockReasonFor 把 LLM 错误映射成"任务阻塞原因"；非阻塞类错误返回空串。
func blockReasonFor(err error) (kind, msg string) {
	if err == nil {
		return "", ""
	}
	switch {
	case llm.IsAuthError(err):
		return "auth", "模型鉴权失败（key 无效或被禁用），请更换 key / 渠道后点「恢复」"
	case llm.IsQuotaError(err):
		return "quota", "模型额度或限流（402/429），请补充额度或切换渠道后点「恢复」"
	case llm.IsContextOverflow(err):
		return "context", "上下文超出模型上限，任务历史过长，请归档该任务并在新任务上继续"
	}
	return "", ""
}

// handleLLMBlock 是 engine 在 planner/worker 失败路径上的统一入口。
// 返回 true 表示任务已被置为 blocked，调用方应停止本任务的后续轮次。
func (e *Engine) handleLLMBlock(taskID string, t *Task, err error) bool {
	kind, msg := blockReasonFor(err)
	if kind == "" {
		return false
	}
	first, count := e.llmBlocks.note(taskID, kind)
	if count < 2 {
		// 第一次失败：先交给上层链切换/重试，不急着停任务
		if first {
			log.Printf("[llm] task %s 首次出现不可重试错误(%s)，先尝试切档: %v", taskID, kind, err)
		}
		return false
	}
	if !first {
		return true // 已落库过，不再刷日志
	}
	log.Printf("[llm] task %s 判定为不可重试错误(%s)，任务转 blocked: %v", taskID, kind, err)

	// 写阻塞原因（remark 会在任务列表直接显示，运营一眼能看到该做什么）
	if e.m != nil {
		if _, uerr := e.m.UpdateTaskMetadata(taskID, pgdb.TaskPatch{Remark: strPtr(sanitizeRemark(msg))}); uerr != nil {
			log.Printf("[llm] task %s 写阻塞原因失败: %v", taskID, uerr)
		}
		if serr := e.m.SetTaskStatus(taskID, "blocked"); serr != nil {
			log.Printf("[llm] task %s 置 blocked 失败: %v", taskID, serr)
		}
	}
	if e != nil && t != nil {
		e.emitActivity(t, pgdb.Activity{
			Worker: "planner", Kind: "hint",
			Summary: "任务已暂停：" + msg,
		})
	}
	return true
}

func strPtr(s string) *string { return &s }

// sanitizeRemark 限制写入长度，避免把整段响应体塞进 remark。
func sanitizeRemark(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 200 {
		return s
	}
	return s[:200] + "…"
}
