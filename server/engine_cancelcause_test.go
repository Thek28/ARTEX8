package server

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

func TestPauseCancelsWithNamedCause(t *testing.T) {
	e := NewEngine(nil)
	execCtx := e.execContextFor(context.Background(), "t1")
	workCtx, workCancel := context.WithCancelCause(execCtx)
	defer workCancel(nil)
	e.Pause("t1", agent.AbortPausedByUser)
	if code, _, _, ok := agent.AbortReason(workCtx); !ok || code != "paused_by_user" {
		t.Fatalf("code=%q ok=%v, want paused_by_user", code, ok)
	}
}

func TestKillWorkCancelsOnlyThatWorkWithNamedCause(t *testing.T) {
	e := NewEngine(nil)
	execCtx := e.execContextFor(context.Background(), "t1")
	workCtx, workCancel := context.WithCancelCause(execCtx)
	handle := e.registerWork(42, "t1", workCancel)
	if err := e.KillWork(42); err != nil {
		t.Fatal(err)
	}
	if code, _, _, ok := agent.AbortReason(workCtx); !ok || code != "killed_by_planner" {
		t.Fatalf("code=%q ok=%v, want killed_by_planner", code, ok)
	}
	if execCtx.Err() != nil {
		t.Fatal("kill_work cancelled the entire task context")
	}
	_, complete := e.detachWork(handle)
	complete(nil)
}

func TestControlWorkCarriesUserActionCause(t *testing.T) {
	for _, tc := range []struct {
		action string
		code   string
	}{
		{action: "pause", code: "work_paused_by_user"},
		{action: "cancel", code: "work_cancelled_by_user"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			e := NewEngine(nil)
			ctx, cancel := context.WithCancelCause(context.Background())
			handle := e.registerWork(42, "t1", cancel)
			done := make(chan error, 1)
			go func() { done <- e.ControlWork(context.Background(), 42, tc.action) }()
			<-ctx.Done()
			if code, _, _, _ := agent.AbortReason(ctx); code != tc.code {
				t.Fatalf("code=%q, want %q", code, tc.code)
			}
			action, complete := e.detachWork(handle)
			if action != tc.action {
				t.Fatalf("action=%q, want %q", action, tc.action)
			}
			complete(nil)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestControlWorkReturnsSettlementError(t *testing.T) {
	e := NewEngine(nil)
	ctx, cancel := context.WithCancelCause(context.Background())
	handle := e.registerWork(42, "t1", cancel)
	done := make(chan error, 1)
	go func() { done <- e.ControlWork(context.Background(), 42, "pause") }()
	<-ctx.Done()
	_, complete := e.detachWork(handle)
	want := errors.New("pause persistence failed")
	complete(want)
	if err := <-done; !errors.Is(err, want) {
		t.Fatalf("ControlWork error=%v, want %v", err, want)
	}
}

func TestControlWorkWaitHonorsContextAndReleasesReservation(t *testing.T) {
	e := NewEngine(nil)
	_, cancel := context.WithCancelCause(context.Background())
	handle := e.registerWork(42, "t1", cancel)
	waitCtx, stop := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer stop()
	if err := e.ControlWork(waitCtx, 42, "pause"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ControlWork error=%v, want deadline exceeded", err)
	}

	e.workMu.Lock()
	run := e.work[42]
	if run == nil || run.action != "" {
		t.Fatalf("timed-out control left reservation: %+v", run)
	}
	e.workMu.Unlock()
	_, complete := e.detachWork(handle)
	complete(nil)
}

func TestControlWorkRejectsConcurrentController(t *testing.T) {
	e := NewEngine(nil)
	ctx, cancel := context.WithCancelCause(context.Background())
	handle := e.registerWork(42, "t1", cancel)
	first := make(chan error, 1)
	go func() { first <- e.ControlWork(context.Background(), 42, "pause") }()
	<-ctx.Done()
	if err := e.ControlWork(context.Background(), 42, "cancel"); !errors.Is(err, errWorkControlConflict) {
		t.Fatalf("second control error=%v, want conflict", err)
	}
	action, complete := e.detachWork(handle)
	if action != "pause" {
		t.Fatalf("winning action=%q, want pause", action)
	}
	complete(nil)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

func TestSettleDrainAndGoalMetCausesAreDistinct(t *testing.T) {
	for _, tc := range []struct {
		cause *agent.AbortCause
		code  string
	}{
		{agent.AbortSettleDrainTimeout, "settle_drain_timeout"},
		{agent.AbortGoalMet, "goal_met"},
	} {
		e := NewEngine(nil)
		ctx := e.execContextFor(context.Background(), "t1")
		e.cancelExec("t1", tc.cause)
		if code, _, _, _ := agent.AbortReason(ctx); code != tc.code {
			t.Fatalf("code=%q, want %q", code, tc.code)
		}
	}
}

func TestExecContextWhilePausedCarriesRaceGuardCause(t *testing.T) {
	e := NewEngine(nil)
	e.Pause("t1", agent.AbortPausedByUser)
	ctx := e.execContextFor(context.Background(), "t1")
	if ctx.Err() == nil {
		t.Fatal("paused task received a live execution context")
	}
	if code, _, _, _ := agent.AbortReason(ctx); code != "paused_race_guard" {
		t.Fatalf("code=%q, want paused_race_guard", code)
	}
}

func TestResumeYieldsFreshContext(t *testing.T) {
	e := NewEngine(nil)
	old := e.execContextFor(context.Background(), "t1")
	e.Pause("t1", agent.AbortPausedByUser)
	if old.Err() == nil {
		t.Fatal("Pause did not cancel old context")
	}
	e.paused.Delete("t1")
	if fresh := e.execContextFor(context.Background(), "t1"); fresh.Err() != nil {
		t.Fatal("resume did not create a fresh execution context")
	}
}

func TestTaskPauseCauseSurvivesImmediateResume(t *testing.T) {
	e := NewEngine(nil)
	task := &Task{ID: "t1", notify: make(chan struct{}, 1)}
	old := e.execContextFor(context.Background(), task.ID)
	e.Pause(task.ID, agent.AbortPausedByUser)
	e.Resume(task)
	if e.IsPaused(task.ID) {
		t.Fatal("resume did not clear the task pause flag")
	}
	if old.Err() == nil || !taskExecutionPaused(context.Cause(old)) {
		t.Fatalf("old execution cause=%v was not retained as a task pause", context.Cause(old))
	}
	if taskExecutionPaused(agent.AbortGoalMet) {
		t.Fatal("goal completion was misclassified as a task pause")
	}
}

func TestDeleteCancellationReturnsRunningIntentToFrontier(t *testing.T) {
	if !taskExecutionPaused(agent.AbortTaskDeleted) {
		t.Fatal("delete cancellation must settle a running intent as open so AbortDelete can resume it")
	}
	if taskExecutionPaused(agent.AbortGoalMet) {
		t.Fatal("terminal task cancellation must not reopen completed work")
	}
}

func TestResumeDoesNotClearDeleteBarrier(t *testing.T) {
	e := NewEngine(nil)
	task := &Task{ID: "t1", notify: make(chan struct{}, 1)}
	e.paused.Store(task.ID, true)
	e.deleting.Store(task.ID, true)
	e.Resume(task)
	if !e.IsPaused(task.ID) {
		t.Fatal("resume cleared the pause barrier owned by task deletion")
	}
}

func TestBootstrapAdmissionClearsQueuedPauseBarrier(t *testing.T) {
	e := NewEngine(nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	task := &Task{ID: "t1", notify: make(chan struct{}, 1)}
	s := &Server{engine: e, ctx: ctx}
	e.Pause(task.ID, agent.AbortPausedByUser)

	s.startAdmittedTask(task, "bootstrap")
	if e.IsPaused(task.ID) {
		t.Fatal("bootstrap admission left the queued task behind the pause barrier")
	}
}

// TestRegisterWorkRefusesDuplicateIntentClaim 守住「同一意图只允许一条活着的运行」。
// work map 按意图 id 单键存放，第二次注册会顶掉第一条的句柄，导致谁先收尾就取消
// 对方正在跑的 context（线上表现为假的「运行被中断 / aborted_streaming」）。
func TestRegisterWorkRefusesDuplicateIntentClaim(t *testing.T) {
	e := NewEngine(nil)
	_, c1 := context.WithCancelCause(context.Background())
	if h := e.registerWork(7, "t1", c1); h == nil {
		t.Fatal("首次注册必须成功")
	}
	_, c2 := context.WithCancelCause(context.Background())
	if h := e.registerWork(7, "t1", c2); h != nil {
		t.Fatal("同一意图已有活着的运行时，第二次注册必须被拒绝")
	}
}

// TestDetachWorkNeverCancelsANewerHandle 直接钉住被修掉的误取消：收尾时若拿 work map
// 里【当前】那把 cancel 去取消，就会连带切断顶替它登记的那条新运行的 context。
// 收尾只能摘掉自己的登记项、只取消自己的 cancel。
func TestDetachWorkNeverCancelsANewerHandle(t *testing.T) {
	e := NewEngine(nil)
	execCtx := e.execContextFor(context.Background(), "t1")

	oldCtx, oldCancel := context.WithCancelCause(execCtx)
	old := &workExecution{cancel: oldCancel, done: make(chan error, 1), intentID: 42, taskID: "t1"}
	newCtx, newCancel := context.WithCancelCause(execCtx)
	fresh := &workExecution{cancel: newCancel, done: make(chan error, 1), intentID: 42, taskID: "t1"}

	e.workMu.Lock()
	e.work[42] = fresh // 新运行已顶替登记（旧运行的收尾还没跑）
	e.workMu.Unlock()

	if _, complete := e.detachWork(old); complete != nil {
		complete(nil)
	}

	if newCtx.Err() != nil {
		t.Fatal("旧运行的收尾取消了顶替它的新运行的 context（这正是假 aborted_streaming 的成因）")
	}
	if oldCtx.Err() == nil {
		t.Fatal("收尾必须释放【自己】的 context")
	}
	e.workMu.Lock()
	still := e.work[42] == fresh
	e.workMu.Unlock()
	if !still {
		t.Fatal("收尾摘掉了别人的登记项")
	}
	if _, complete := e.detachWork(fresh); complete != nil {
		complete(nil)
	}
	if newCtx.Err() == nil {
		t.Fatal("归属自己的收尾必须取消自己的 context")
	}
}

// TestIntentTerminalWriteSurvivesPauseReopen 钉住「收尾竞态」：暂停/恢复会把 running 的意图
// 退回 open，而那条运行当时还在写终态 → CAS 落空。正常收尾的结论已经进图，必须补写终态，
// 否则意图停在 open 会被再次领取、同一方向白白重跑。
func TestIntentTerminalWriteSurvivesPauseReopen(t *testing.T) {
	// 纯逻辑层：transitionIntentState 在状态不符时返回 ErrIntentStateConflict，
	// 而补写路径用的正是「从当前状态再 CAS 一次」。这里验证冲突判定与补写语义。
	if !errors.Is(fmt.Errorf("%w: 意图 1 不再是 running 状态", db.ErrIntentStateConflict), db.ErrIntentStateConflict) {
		t.Fatal("冲突错误应能被 errors.Is 识别（补写分支依赖它）")
	}
	// 只有 open/paused 才允许补写：done/stopped 等终态绝不覆盖。
	for _, cur := range []string{"open", "paused"} {
		if !intentStateReopenable(cur) {
			t.Fatalf("状态 %s 应允许补写终态", cur)
		}
	}
	for _, cur := range []string{"done", "exhausted", "blocked", "stopped", "running"} {
		if intentStateReopenable(cur) {
			t.Fatalf("状态 %s 不应该被补写覆盖", cur)
		}
	}
}
