package server

import (
	"context"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
)

// P0 领取超时的纯判定:绝对门槛 + 相对最高档 + 5 分钟等待时长。
//
// 回归背景:原判据只有 priority >= 8。实测一个中等任务 19 条意图里有 13 条落在
// 8-10,于是 scheduler 对 13 条全报「P0 已等待 X 分钟」,而它们只是正常排队 ——
// 报警一多就等于没报警。现在要求同时满足 priority >= p0PriorityFloor 且
// priority == 当前 frontier 的最高档。
func TestP0ClaimOverdue(t *testing.T) {
	now := time.Now()
	created := now.Add(-6 * time.Minute)
	for _, tc := range []struct {
		name        string
		priority    int
		topPriority int
		createdAt   time.Time
		want        bool
	}{
		{"最高档 10 等 6 分钟 → 逾期", 10, 10, created, true},
		{"最高档 9 等 6 分钟 → 逾期", 9, 9, created, true},
		{"顶档 8 等 6 分钟 → 逾期", 8, 8, created, true},
		{"最高档 10 等 4 分钟 → 未逾期", 10, 10, now.Add(-4 * time.Minute), false},
		{"恰低于下限 7 等再久也不报", 7, 7, now.Add(-time.Hour), false},
		{"默认档 5 等再久也不报", 5, 5, now.Add(-time.Hour), false},

		// 相对阈值:不是当前最高档的一律不报,哪怕它自己也 ≥ 8。
		{"priority 8 但 topPriority 是 10 → 排队正常,不报", 8, 10, now.Add(-time.Hour), false},
		{"priority 9 但 topPriority 是 10 → 排队正常,不报", 9, 10, now.Add(-time.Hour), false},
		{"同档里非首位的 8（top=8）→ 报", 8, 8, created, true},

		{"阈值边界 8 恰好 5 分钟 → 逾期", 8, 8, now.Add(-p0ClaimTimeout), true},
	} {
		overdue, waited := p0ClaimOverdue(tc.priority, tc.topPriority, tc.createdAt, now)
		if overdue != tc.want {
			t.Errorf("%s: overdue=%v, want %v", tc.name, overdue, tc.want)
		}
		if tc.want && waited < p0ClaimTimeout {
			t.Errorf("%s: waited=%v < p0ClaimTimeout", tc.name, waited)
		}
	}
	if p0ClaimTimeout != 5*time.Minute {
		t.Fatalf("p0ClaimTimeout=%v, want 5m(R2 修复契约)", p0ClaimTimeout)
	}
	if p0PriorityFloor != 8 {
		t.Fatalf("p0PriorityFloor=%d, want 8", p0PriorityFloor)
	}
}

// 冷却:同一意图只报一次;撤销后允许重报(hint 写库失败的重试路径)。
func TestP0ReportedCooldown(t *testing.T) {
	e := NewEngine(nil)
	if !e.p0MarkReported("t1", 207) {
		t.Fatal("首次登记应返回 true")
	}
	if e.p0MarkReported("t1", 207) {
		t.Fatal("同一意图重复登记必须返回 false(只报一次)")
	}
	if !e.p0MarkReported("t1", 208) {
		t.Fatal("不同意图互不影响")
	}
	if !e.p0MarkReported("t2", 207) {
		t.Fatal("不同任务互不影响")
	}
	e.p0Unmark("t1", 207)
	if !e.p0MarkReported("t1", 207) {
		t.Fatal("unmark 后应允许重报")
	}
}

// mainagent 的 kill_work 必须带 killed_by_mainagent 具名原因,且只取消该 work、
// 不波及整个任务 ctx(对照 planner 的 killed_by_planner)。
func TestKillWorkAsCarriesMainagentCause(t *testing.T) {
	e := NewEngine(nil)
	execCtx := e.execContextFor(context.Background(), "t1")
	workCtx, workCancel := context.WithCancelCause(execCtx)
	handle := e.registerWork(42, "t1", workCancel)
	if err := e.KillWorkAs(42, agent.AbortKilledByMainagent); err != nil {
		t.Fatal(err)
	}
	if code, _, _, ok := agent.AbortReason(workCtx); !ok || code != "killed_by_mainagent" {
		t.Fatalf("code=%q ok=%v, want killed_by_mainagent", code, ok)
	}
	if execCtx.Err() != nil {
		t.Fatal("mainagent kill_work cancelled the entire task context")
	}
	// planner 路径仍是原原因。
	workCtx2, workCancel2 := context.WithCancelCause(execCtx)
	handle2 := e.registerWork(43, "t1", workCancel2)
	if err := e.KillWork(43); err != nil {
		t.Fatal(err)
	}
	if code, _, _, _ := agent.AbortReason(workCtx2); code != "killed_by_planner" {
		t.Fatalf("planner kill code=%q, want killed_by_planner", code)
	}
	_, complete := e.detachWork(handle)
	complete(nil)
	_, complete2 := e.detachWork(handle2)
	complete2(nil)
}
