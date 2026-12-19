package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/agent/chainskel"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/artex/notify"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/jackc/pgx/v5/pgconn"
)

// isFKViolation reports whether err is a Postgres foreign-key violation (SQLSTATE
// 23503) — e.g. an activity insert whose exploration_id has no parent row.
func isFKViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

// dropReason classifies why an activity write was dropped, so the log can be
// grouped/analysed by cause rather than by raw error text.
func dropReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23503":
			return "fk_violation(23503,父exploration不存在)"
		case "23505":
			return "unique_violation(23505)"
		default:
			return "pg_error(" + pgErr.Code + ")"
		}
	}
	return "write_error"
}

// bumpDrop increments and returns the running count of dropped (unpersistable)
// activity records for a task. Concurrent planner + worker emits race here, so the
// counter is an atomic behind sync.Map. The count in the log shows loss scale at a
// glance instead of forcing a grep-and-count.
func (e *Engine) bumpDrop(taskID string) int64 {
	v, _ := e.dropCnt.LoadOrStore(taskID, new(int64))
	return atomic.AddInt64(v.(*int64), 1)
}

// preview collapses newlines and trims s to a short rune-safe snippet for one-line
// log output (avoids dumping a multi-KB summary/detail into the log).
func preview(s string, n int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

// model_error（provider/API 故障：LLM 层瞬时重试耗尽，或流已开始后中途断流）
// 收场的 work 不是「试过没做完」也不是真失败，而是外部抖动。默认把它当永久
// blocked 会白丢一条意图，所以这里对该终态额外重跑几次，每次之间退避一下，给
// provider 恢复的时间；重试期间若被暂停/终止/取消则立即让位给对应分支处理。
const (
	modelErrorRetries      = 2               // model_error 收场后额外重试的次数
	modelErrorRetryBackoff = 3 * time.Second // 每次重试前的退避
	workControlWaitTimeout = 30 * time.Second
)

var errWorkControlConflict = errors.New("work control conflict")

// retryableWorkerModelError excludes errors already handled by the task router.
// In particular, a quota error after partial streaming advances the task cursor
// for the next LLM call but must not replay this whole intent on the backup.
func retryableWorkerModelError(reason harness.TerminalReason, err error) bool {
	return reason == harness.ReasonModelError && !isTaskLLMRuntimeError(err)
}

// Engine drives the event-driven exploration loop with real LLM agents
// (docs §4.3/§4.4): on asset/exploration-graph change (debounced) it wakes the
// planner, which reads the route, queries assets, judges goals and emits intents;
// N concurrent work agents claim intents and execute them. There is no
// simulation mode — an LLM provider is required. The planner/worker can be
// (re)installed at runtime (LLM configured from the UI); the loops always run
// but idle until an LLM is set.
type Engine struct {
	m        *Manager
	debounce time.Duration

	bc *Broadcaster // live activity pub/sub (SSE)

	started  sync.Map // taskID -> bool, so Run is idempotent per task
	lastAct  sync.Map // taskID -> int64 unix, last planner/worker activity (heartbeat)
	llmCalls sync.Map // taskID -> *int64, actual planner/worker/main-agent LLM calls
	paused   sync.Map // taskID -> bool, user-paused (planner + workers idle but loops alive)
	deleting sync.Map // taskID -> bool, delete barrier (no new task-owned writes)
	dropCnt  sync.Map // taskID -> *int64, running count of dropped (unpersistable) activity records
	llmBlocks *llmBlockTracker // taskID -> 最近一次不可重试的 LLM 错误类别（避免每轮重复落库）

	// deleteMu makes installing the delete barrier atomic with registering a new
	// task operation. Once BeginDelete returns, every admitted writer is reflected
	// in inflight and every later writer is rejected.
	deleteMu sync.RWMutex

	// admit 是任务准入（server.admitTask 注入）。拒答自动重跑要复活任务，
	// 必须走同一条准入路径，否则会和并发暂停/删除抢状态。
	admit func(*Task, string) (bool, error)
	// refusalRerun 记每个意图被"拒绝→兜底重跑"过几次，防止兜底模型也拒时来回打转。
	refusalRerun sync.Map // intentID -> *int32

	// Every long-lived task goroutine (planner, workers and deadline coordinator)
	// runs under one task-scoped context. Successful deletion cancels that context,
	// waits for all goroutines, then releases every task-level Engine reference.
	runtimeMu sync.Mutex
	runtimes  map[string]*taskRuntime

	// workerSlots 记每个任务当前活着的 worker 取消函数，供「并发数热调整」用。
	// 老实现只在 Run 时读一次并发数，界面上把 3 改成 10 不会动，必须重启任务才生效。
	workerSlots sync.Map // taskID -> *workerSlotSet

	// per-task execution context: each planner.Plan / worker.Execute runs under it,
	// so pausing can CANCEL an in-flight run (not just skip the next one). Recreated
	// on resume since cancelling is one-shot. Every cancellation carries a named
	// cause so the activity trace can identify the initiating control path.
	execMu sync.Mutex
	// execCancels 是每个任务的 cancel 列表（不是单个）。
	//
	// 为什么需要列表：execContextFor 每次建新 ctx 都会 cancelExec 覆盖掉旧的
	// 那一个 cancel。而已经被旧 ctx 派生出去的 goroutine（worker.Execute →
	// harness loop → LLM 调用）拿的是旧 ctx，Pause 时只取消最新的那个，它们
	// 永远收不到信号 —— 表现就是「点了暂停，worker 还在调工具、还在跑 Bash」。
	// 实测任务 636：16:57:32 暂停，16:58:26 work#13 仍在发 curl。
	execCancels map[string][]context.CancelCauseFunc
	execCtx     map[string]context.Context

	// Per-work control lets the planner kill a worker and lets the UI pause/cancel
	// one intent without pausing the whole task. The done channel closes only after
	// runWorkerStep has stopped writing and committed its final state.
	workMu sync.Mutex
	work   map[int64]*workExecution

	// steerBox queues planner course-corrections for a running work (keyed by intent
	// id). The worker's PreToolUse hook drains it before its next tool call and hands
	// the message to the model (blocking that call) so it re-plans — no kill needed.
	steerMu  sync.Mutex
	steerBox map[int64][]steerMsg

	// dupClaimLog/dupClaimHits 给「跳过重复领取」限频：暂停→恢复后的收尾窗口里，池子
	// 每秒都会重领一次（老运行还在退场），逐条打印会把日志刷爆、淹掉真正有用的行。
	dupClaimMu   sync.Mutex
	dupClaimLog  map[int64]time.Time
	dupClaimHits map[int64]int

	plannerRound sync.Map // taskID -> int, planner round counter (for UI round separators)

	// P0 意图领取超时上报(红日 3 R2:决胜意图 #207 从未被领取)的冷却台账:
	// taskID -> *sync.Map(intentID -> bool),同一意图只上报一次。见 intent_watchdog.go。
	p0Reported sync.Map

	// 任务级超时(见 docs/任务级超时与收尾设计.md):
	settling     sync.Map // taskID -> bool, 任务已进入收尾时序(停止派/领新意图)
	deadline     sync.Map // taskID -> int64 unix, 绝对截止时刻(首次运行时盖章;0/缺省=不限)
	stamped      sync.Map // taskID -> bool, first_run_at 是否已盖章(本进程内只盖一次)
	inflight     sync.Map // taskID -> *int64, 在跑的 planner.Plan + worker.Execute 计数(用于 drain)
	coordStarted sync.Map // taskID -> bool, deadline 协调器是否已启动(Run/reload 去重)

	// resolve returns a task's dedicated planner/worker (wired by the server as the
	// authoritative task-router). nil,nil means this task is deliberately unavailable
	// (for example an exhausted failover chain) — there is no global-pair fallback.
	resolve              func(t *Task) (*agent.Planner, *agent.Worker)
	resolveAuthoritative bool
	// readiness reports whether a global LLM provider is configured — the signal behind
	// Ready()/the llm_configured indicator. Wired once at startup; nil → not ready.
	readiness func() bool
}

type taskRuntime struct {
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type workExecution struct {
	cancel context.CancelCauseFunc
	done   chan error
	action string // user action: pause | cancel
	// taskID 让「人工对任务说一句」能广播到该任务当前所有在跑的意图
	// （见 RunningIntentsForTask）：操作员在界面上看到的是任务，不是意图 id。
	taskID string
	// intentID 是本句柄在 work map 里的键；detachWork 用它做身份核对。同一意图上
	// 可能有更新的运行顶替登记（重复领取），此时【绝不能】拿当前登记的那把 cancel
	// 去取消——那会把别人正常在跑的 context 切断，表现为假的「运行被中断
	// / aborted_streaming」。cancel 永远是本句柄自己的，见 detachWork。
	intentID int64
}

// 实时纠偏的来源，只影响注入给模型的文案措辞。
const (
	steerFromPlanner  = "planner"
	steerFromOperator = "operator"
)

// steerMsg 是排队中的一条实时纠偏：worker 在下一次工具调用前取走它，那次调用
// 被拦下、消息交给模型，模型据此重新规划（不 kill 任务）。
type steerMsg struct {
	text string
	from string // steerFromPlanner | steerFromOperator
}

// nextPlannerRound returns the next planner round number for a task (1-based).
func (e *Engine) nextPlannerRound(taskID string) int {
	v, _ := e.plannerRound.LoadOrStore(taskID, 0)
	n := v.(int) + 1
	e.plannerRound.Store(taskID, n)
	return n
}

// Pause stops a task: marks it paused AND cancels any in-flight planner/worker run
// for it (a long worker.Execute would otherwise keep going until it finishes).
func (e *Engine) Pause(taskID string, cause error) {
	e.paused.Store(taskID, true)
	e.cancelExec(taskID, cause)
}

// BeginDelete installs an execution barrier before task data/files are removed.
// The temporary pause is not a user pause. The server serializes this transition
// with lifecycle admission and tells AbortDelete whether the persisted task is
// paused/queued if cleanup fails.
func (e *Engine) BeginDelete(taskID string) bool {
	e.deleteMu.Lock()
	if _, loaded := e.deleting.LoadOrStore(taskID, true); loaded {
		e.deleteMu.Unlock()
		return false
	}
	e.paused.Store(taskID, true)
	e.deleteMu.Unlock()
	e.cancelExec(taskID, agent.AbortTaskDeleted)
	return true
}

func (e *Engine) AbortDelete(taskID string, keepPaused bool) {
	e.deleteMu.Lock()
	if !e.IsDeleting(taskID) {
		e.deleteMu.Unlock()
		return
	}
	e.deleting.Delete(taskID)
	if !keepPaused {
		e.paused.Delete(taskID)
	}
	e.deleteMu.Unlock()
	if !keepPaused && e.m != nil {
		if t, ok := e.m.Task(taskID); ok {
			t.Notify()
		}
	}
}

func (e *Engine) IsDeleting(taskID string) bool {
	_, ok := e.deleting.Load(taskID)
	return ok
}

// registerTaskRoutines reserves count goroutines in the task runtime. Callers
// hold deleteMu for reading so StopTask cannot race WaitGroup.Add with Wait.
func (e *Engine) registerTaskRoutines(parent context.Context, taskID string, count int) *taskRuntime {
	e.runtimeMu.Lock()
	defer e.runtimeMu.Unlock()
	rt := e.runtimes[taskID]
	if rt == nil {
		ctx, cancel := context.WithCancel(parent)
		rt = &taskRuntime{ctx: ctx, cancel: cancel}
		e.runtimes[taskID] = rt
	}
	rt.wg.Add(count)
	return rt
}

// runTaskRoutine 起一个任务级常驻 goroutine，并兜住 panic。
//
// plannerLoop / workerLoop 里跑的是 LLM 工具调用与图写入，工具 handler 在
// harness 自己的 goroutine 上执行 —— 那里 panic 是 recover 不到的
// （agent/tools.go 的注释写明「会带走整个进程」）。后果不是一个任务挂，
// 而是 15 个 worker × N 个任务一起死：在跑的 LLM 调用全丢（token 白烧），
// 未落库的意图状态只能靠重启时的 ResetRunningIntents 恢复。
//
// 这里兜一层：记 panic + 堆栈，把该任务停在 running 的意图复位，
// 让 goroutine 干净退出，其它任务不受影响。
func (e *Engine) runTaskRoutine(rt *taskRuntime, t *Task, fn func(context.Context)) {
	go func() {
		defer rt.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[engine] task %s 常驻 goroutine panic，已隔离: %v\n%s", t.ID, r, debug.Stack())
				if t.Store != nil {
					if n, err := t.Store.ResetRunningIntents(); err != nil {
						log.Printf("[engine] task %s panic 后复位 running 意图失败: %v", t.ID, err)
					} else if n > 0 {
						log.Printf("[engine] task %s panic 后复位 %d 条 running 意图", t.ID, n)
					}
				}
			}
		}()
		fn(rt.ctx)
	}()
}

// StopTask permanently stops every long-lived goroutine and removes all Engine
// state for a successfully deleted task. The delete barrier remains installed
// until cleanup finishes, so no new task operation can race the teardown.
func (e *Engine) StopTask(taskID string) {
	e.deleteMu.Lock()
	e.deleting.Store(taskID, true)
	e.deleteMu.Unlock()

	e.cancelExec(taskID, agent.AbortTaskDeleted)
	e.runtimeMu.Lock()
	rt := e.runtimes[taskID]
	if rt != nil {
		rt.cancel()
	}
	e.runtimeMu.Unlock()
	if rt != nil {
		rt.wg.Wait()
	}

	e.execMu.Lock()
	for _, cancel := range e.execCancels[taskID] {
		if cancel != nil {
			cancel(agent.AbortTaskDeleted)
		}
	}
	delete(e.execCancels, taskID)
	delete(e.execCtx, taskID)
	e.execMu.Unlock()

	e.runtimeMu.Lock()
	if e.runtimes[taskID] == rt {
		delete(e.runtimes, taskID)
	}
	e.runtimeMu.Unlock()

	e.started.Delete(taskID)
	e.lastAct.Delete(taskID)
	e.llmCalls.Delete(taskID)
	e.paused.Delete(taskID)
	e.dropCnt.Delete(taskID)
	e.plannerRound.Delete(taskID)
	e.p0Reported.Delete(taskID)
	e.settling.Delete(taskID)
	e.deadline.Delete(taskID)
	e.stamped.Delete(taskID)
	e.inflight.Delete(taskID)
	e.coordStarted.Delete(taskID)
	e.deleteMu.Lock()
	e.deleting.Delete(taskID)
	e.deleteMu.Unlock()

	// 期 3b:任务删除/归档连带销毁其 MITM 实例(端口注销;CA/录制树保留)。
	if e.m != nil {
		if id, err := strconv.ParseInt(taskID, 10, 64); err == nil {
			e.m.CloseTaskProxy(id)
		}
	}
}

// cancelExec cancels a task's current per-task exec context (any in-flight
// planner.Plan / worker.Execute), if present. Shared by Pause and the settle
// sequence's hard-drain backstop.
func (e *Engine) cancelExec(taskID string, cause error) {
	e.execMu.Lock()
	if cs := e.execCancels[taskID]; len(cs) > 0 {
		for _, cancel := range cs {
			if cancel != nil {
				cancel(cause)
			}
		}
		// 取消完就清空：这些 ctx 已经没有活着的使用者了，
		// 留着只会让下一次 Pause 重复取消（无害但没意义）。
		delete(e.execCancels, taskID)
		delete(e.execCtx, taskID)
	}
	e.execMu.Unlock()
}

// Resume un-pauses a task and nudges a fresh planning round. The next exec under
// it gets a fresh (uncancelled) context.
func (e *Engine) Resume(t *Task) {
	// BeginDelete owns the pause barrier once deletion starts. A concurrent
	// resume must never clear it and let a planner/worker re-enter while cleanup
	// is waiting for task operations to drain.
	if t == nil {
		return
	}
	e.deleteMu.RLock()
	defer e.deleteMu.RUnlock()
	if e.IsDeleting(t.ID) {
		return
	}
	e.paused.Delete(t.ID)
	t.Notify()
}

// execContextFor returns a live per-task context derived from parent, recreating
// it if a prior pause cancelled it.
func (e *Engine) execContextFor(parent context.Context, taskID string) context.Context {
	e.execMu.Lock()
	defer e.execMu.Unlock()
	if e.IsPaused(taskID) {
		// never hand out a live context while paused (guards the claim→Execute race)
		c, cancel := context.WithCancelCause(parent)
		cancel(agent.AbortPausedRaceGuard)
		return c
	}
	if c := e.execCtx[taskID]; c != nil && c.Err() == nil {
		return c
	}
	c, cancel := context.WithCancelCause(parent)
	e.execCtx[taskID] = c
	// 追加而不是覆盖：上一次建的 ctx 可能还被某个 goroutine 持有
	// （worker.Execute → harness loop），覆盖会让那个 goroutine 收不到取消。
	e.execCancels[taskID] = append(e.execCancels[taskID], cancel)
	return c
}

// IsPaused reports whether a task is user-paused.
func (e *Engine) IsPaused(taskID string) bool {
	v, ok := e.paused.Load(taskID)
	return ok && v.(bool)
}

// Started reports whether the engine loops are running for a task.
func (e *Engine) Started(taskID string) bool {
	_, ok := e.started.Load(taskID)
	return ok
}

// LastActivity returns the unix time of the last planner/worker activity for a
// task (0 if none yet).
func (e *Engine) LastActivity(taskID string) int64 {
	if v, ok := e.lastAct.Load(taskID); ok {
		return v.(int64)
	}
	return 0
}

// BeginLLMCall/EndLLMCall track actual provider calls separately from the
// scheduler's task-operation counter. A task can have live loops while all of
// them are waiting for a trigger; that state must remain idle in the UI.
func (e *Engine) BeginLLMCall(taskID string) {
	v, _ := e.llmCalls.LoadOrStore(taskID, new(int64))
	atomic.AddInt64(v.(*int64), 1)
}

func (e *Engine) EndLLMCall(taskID string) {
	if v, ok := e.llmCalls.Load(taskID); ok {
		p := v.(*int64)
		if atomic.AddInt64(p, -1) <= 0 {
			atomic.StoreInt64(p, 0)
		}
	}
}

func (e *Engine) ActiveLLMCalls(taskID string) int64 {
	if v, ok := e.llmCalls.Load(taskID); ok {
		return atomic.LoadInt64(v.(*int64))
	}
	return 0
}

func (e *Engine) touch(taskID string) { e.lastAct.Store(taskID, time.Now().Unix()) }

func NewEngine(m *Manager) *Engine {
	return &Engine{m: m, debounce: 800 * time.Millisecond, bc: NewBroadcaster(),
		execCancels: map[string][]context.CancelCauseFunc{}, execCtx: map[string]context.Context{},
		work: map[int64]*workExecution{}, steerBox: map[int64][]steerMsg{},
		dupClaimLog: map[int64]time.Time{}, dupClaimHits: map[int64]int{},
		llmBlocks: newLLMBlockTracker(),
		runtimes:  map[string]*taskRuntime{}}
}

// logDuplicateClaim 限频打印「跳过重复领取」：同一意图 30s 内只出一条，并带上这段窗口
// 里的累计次数。暂停→恢复之后，被退回 open 的意图会被池子反复重领，而它上一轮的运行
// 还在退场（收尾里）——守卫这时挡住的是「重复运行」，属于**正常的自愈行为**，不是错误；
// 但每秒一条会把日志刷爆，所以这里收敛成一条带计数的摘要。
func (e *Engine) logDuplicateClaim(worker, taskID string, intentID int64) {
	const quiet = 30 * time.Second
	now := time.Now()
	e.dupClaimMu.Lock()
	hits := e.dupClaimHits[intentID] + 1
	e.dupClaimHits[intentID] = hits
	last := e.dupClaimLog[intentID]
	if !last.IsZero() && now.Sub(last) < quiet {
		e.dupClaimMu.Unlock()
		return
	}
	e.dupClaimLog[intentID] = now
	e.dupClaimHits[intentID] = 0
	e.dupClaimMu.Unlock()
	log.Printf("[worker %s] task %s 意图 #%d 上一轮运行还在收尾，跳过重复领取（近 %s 共 %d 次；自愈，非错误）",
		worker, taskID, intentID, quiet, hits)
}

// registerWork records the cancel for the work currently running intentID, and
// remembers which task it belongs to so the operator can steer the whole task
// without knowing intent ids.
//
// Returns nil when this process already holds a live work for the same intent. The
// work map is keyed by intent id, so a second registration would overwrite the first
// handle — and the first run's teardown would then cancel the SECOND run's context
// mid-stream (a bogus「运行被中断: aborted_streaming」that also kills a healthy run).
// Callers must treat nil as "already running elsewhere, skip this claim".
func (e *Engine) registerWork(intentID int64, taskID string, cancel context.CancelCauseFunc) *workExecution {
	e.workMu.Lock()
	defer e.workMu.Unlock()
	if _, live := e.work[intentID]; live {
		return nil
	}
	run := &workExecution{cancel: cancel, done: make(chan error, 1), taskID: taskID, intentID: intentID}
	e.work[intentID] = run
	return run
}

// detachWork removes the live control handle once Execute has returned. complete
// must be called after the final intent state write so a waiting cancel handler can
// safely delete the worker's blackboard output without racing a late write.
//
// Identity-checked: the map entry is dropped only when it is still THIS handle, and
// the cancel that runs is this handle's own (captured at registration) — never the
// cancel currently sitting in the map. That was the cross-cancel bug: a finished run
// used to cancel whoever had since registered under the same intent id, cutting a
// peer run's live context (surface: 「运行被中断：Worker 已正常结束并释放 context」).
// A nil handle means registration was refused → nothing to detach.
func (e *Engine) detachWork(run *workExecution) (action string, complete func(error)) {
	if run == nil {
		return "", func(error) {}
	}
	e.workMu.Lock()
	if cur := e.work[run.intentID]; cur == run {
		delete(e.work, run.intentID)
	}
	action = run.action
	run.cancel(agent.AbortWorkFinished) // release THIS run's resources (no-op if already cancelled)
	e.workMu.Unlock()
	e.steerMu.Lock()
	delete(e.steerBox, run.intentID) // drop any undelivered steering for a finished work
	e.steerMu.Unlock()
	return action, func(err error) { run.done <- err }
}

// ControlWork requests a user-visible pause or cancellation and waits until the
// worker has fully stopped writing. Cancellation cleanup is performed by the API
// handler after this returns; pause state is committed by runWorkerStep itself.
func (e *Engine) ControlWork(ctx context.Context, intentID int64, action string) error {
	if action != "pause" && action != "cancel" {
		return fmt.Errorf("unsupported work action %q", action)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	e.workMu.Lock()
	run := e.work[intentID]
	if run == nil {
		e.workMu.Unlock()
		return fmt.Errorf("%w: 意图 %d 当前没有运行中的 work（可能已结束或未被领取）", errWorkControlConflict, intentID)
	}
	if run.action != "" {
		e.workMu.Unlock()
		return fmt.Errorf("%w: 意图 %d 正在执行 %s 操作", errWorkControlConflict, intentID, run.action)
	}
	run.action = action
	done := run.done
	cause := error(agent.AbortWorkPausedByUser)
	if action == "cancel" {
		cause = agent.AbortWorkCancelledByUser
	}
	run.cancel(cause)
	e.workMu.Unlock()

	timer := time.NewTimer(workControlWaitTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, ctx.Err())
	case <-timer.C:
		e.releaseWorkControl(intentID, run, action)
		return fmt.Errorf("等待意图 %d %s 收尾: %w", intentID, action, context.DeadlineExceeded)
	}
}

// releaseWorkControl drops only this caller's reservation after its wait is
// cancelled. The work context stays cancelled; runWorkerStep recognizes the
// named cancellation cause and settles the intent into the recoverable paused
// state even if the HTTP caller has gone away.
func (e *Engine) releaseWorkControl(intentID int64, run *workExecution, action string) {
	e.workMu.Lock()
	if current := e.work[intentID]; current == run && current.action == action {
		current.action = ""
	}
	e.workMu.Unlock()
}

func transitionIntentState(store *db.ExplorationStore, intentID int64, expected, state string) error {
	changed, err := store.CompareAndSetIntentState(intentID, expected, state)
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("%w: 意图 %d 不再是 %s 状态", db.ErrIntentStateConflict, intentID, expected)
	}
	return nil
}

// SteerWork queues a mid-run course-correction for the work running intentID (the
// planner's steer_work tool). The worker delivers it before its next tool call and
// re-plans — no kill. Errors if no work is currently running that intent.
func (e *Engine) SteerWork(intentID int64, msg string) error {
	return e.SteerWorkFrom(intentID, msg, steerFromPlanner)
}

// SteerWorkFrom 与 SteerWork 语义相同，额外记录指令来源：规划者的 steer_work 工具
// （steerFromPlanner）或操作员在任务页直接插话（steerFromOperator，见 taskSteer）。
// 不中断任务：worker 的下一次工具调用会被拦下，消息交给模型，由它重新规划。
func (e *Engine) SteerWorkFrom(intentID int64, msg, from string) error {
	if strings.TrimSpace(msg) == "" {
		return fmt.Errorf("纠偏消息不能为空")
	}
	e.workMu.Lock()
	running := e.work[intentID] != nil
	e.workMu.Unlock()
	if !running {
		return fmt.Errorf("意图 %d 当前没有运行中的 work（可能已结束或未被领取）", intentID)
	}
	if from != steerFromOperator {
		from = steerFromPlanner
	}
	e.steerMu.Lock()
	e.steerBox[intentID] = append(e.steerBox[intentID], steerMsg{text: msg, from: from})
	e.steerMu.Unlock()
	return nil
}

// RunningIntentsForTask 返回该任务当前真正在跑的意图 id（升序）。人工插话用它决定
// 广播目标：操作员看到的是任务，不是意图。
func (e *Engine) RunningIntentsForTask(taskID string) []int64 {
	e.workMu.Lock()
	defer e.workMu.Unlock()
	out := make([]int64, 0, len(e.work))
	for id, w := range e.work {
		if w != nil && w.taskID == taskID {
			out = append(out, id)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// PendingSteers 返回某意图上还没被 worker 取走的纠偏条数（界面用于显示"已排队"）。
func (e *Engine) PendingSteers(intentID int64) int {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	return len(e.steerBox[intentID])
}

// drainSteer pops the oldest queued steering message for intentID (FIFO), if any.
func (e *Engine) drainSteer(intentID int64) (steerMsg, bool) {
	e.steerMu.Lock()
	defer e.steerMu.Unlock()
	q := e.steerBox[intentID]
	if len(q) == 0 {
		return steerMsg{}, false
	}
	msg := q[0]
	if len(q) == 1 {
		delete(e.steerBox, intentID)
	} else {
		e.steerBox[intentID] = q[1:]
	}
	return msg, true
}

// steerHooks wraps the guard's hook runner so the planner can steer a running work:
// before each tool call it drains a queued course-correction (if any) and blocks the
// call, handing the message back to the model — which re-plans its next step instead
// of running the tool. No queued message → the guard behaves exactly as before.
// 它同时负责「空转回合」的续跑(见 Stop)与「同质响应停滞检测」(见 PostToolUse,
// chains L1,CHAINS-INTEGRATION-DESIGN.md §3)。
type steerHooks struct {
	inner harness.HookRunner
	drain func() (steerMsg, bool)
	// nudges 是本条意图已注入的空转续跑次数，上限 limit。指针:harness 持有的是
	// steerHooks 的值拷贝，计数必须共享同一份。
	nudges *atomic.Int64
	// limit 是空转续跑的次数上限，由 Engine.emptyTurnNudgeLimit() 从「空响应重试
	// 次数」解析而来。<=0 = 不介入(用户显式关掉了这层)。
	limit int
	// label 形如 "worker-1 · #42"，只用于日志。
	label string
	// det 是同响应停滞检测器(chains L1,POSTMORTEM-RED-SUN-3.md R4):PostToolUse
	// 喂入每步 tool_result,判定"信息梯度为零"后经 PreToolUse drain 注入转向指令。
	// 指针,与 nudges 同理——且有意建在 model_error 重跑循环外(见 runIntent),一条
	// 意图的触发额度(冷却/上限)跨重跑共享,重跑一轮不清零。nil = 关闭。
	det *agent.StuckDetector
	// onStuck 在检测器触发时回调(engine 接线:写 system activity + hint 挂探索图,
	// 让 planner 感知)。nil = 只注入、不留痕。
	onStuck func(ev *agent.StuckEvent)
}

// 空转回合(只有思考、既无正文也无工具调用)续跑次数的默认值，与 SDK 空响应重试的
// 内置默认(norma/llm/openai.go 的 emptyResponseRetries)保持一致——两层共用同一个
// 旋钮，不配置时的行为也该对齐。解析见 Engine.emptyTurnNudgeLimit。
//
// 注意这个数是「一条意图的总量」，不是「连续几次」:harness 自身的 stopHookActive
// 已经限死了连续空转只推一次——推完那一轮若还是空转，Stop 钩子不会再被调到，run 直接
// 收场;只有真正发生过一次工具回合，配额才刷新(norma/harness/query.go:534)。所以这个
// 闸挡的是「工具 → 空转 → 推 → 工具 → 空转」这种病态循环，别让它把意图预算耗光。
const defaultEmptyTurnNudges = 2

// emptyTurnNudge 是空转回合注入的续跑指令。
//
// 这种回合在 harness 眼里是一次自然结束(stop_reason=end_turn 且无 tool_use)，五层
// LLM 重试一层都不适用——它不是错误，是模型「想完了但没动手」。SDK 的空响应重试也
// 够不着:它以「有没有 yield 过事件」判空，而思考增量本身就是事件(norma/llm/openai.go
// 的 SEThinkingDelta)，所以 thinking-only 不算空。何况那层是原样重发整个 prompt，
// 对这种由上下文形状决定的空转，重发只会让模型再想一遍。这里换成追加一条指令，让它
// 带着已经产出的思考继续，输入变了才有理由给出不同的行为。
const emptyTurnNudge = "【空转提醒】你上一轮只输出了思考过程，既没有给出正文回复，也没有调用任何工具，" +
	"这一轮等于没有产出。请直接执行你刚才想好的下一步：要么调用工具，要么给出结论文字。不要重复思考。"

// isThinkingOnlyTurn reports whether the latest assistant turn produced neither
// text nor a tool call — i.e. the model spent the whole round thinking.
func isThinkingOnlyTurn(messages []llm.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != llm.RoleAssistant {
			continue
		}
		return strings.TrimSpace(m.Text()) == "" && len(m.ToolUses()) == 0
	}
	return false
}

func (h steerHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if msg, ok := h.drain(); ok {
		who := "规划者"
		if msg.from == steerFromOperator {
			who = "操作员"
		}
		return true, "【" + who + "实时纠偏】" + msg.text +
			"\n（这是" + who + "对本意图的即时指令；本次工具调用未执行，请据此调整下一步。若与你当前打算冲突，以此为准。）", nil
	}
	// 停滞检测的干预消息排在规划者纠偏之后:都是"先别动手、听完再说",规划者的
	// 指令优先级更高。消息自带完整上下文(签名/次数/未执行说明),无需再加前缀。
	if h.det != nil {
		if msg, ok := h.det.Drain(); ok {
			return true, msg, nil
		}
	}
	if h.inner != nil {
		return h.inner.PreToolUse(ctx, name, input)
	}
	return false, "", nil
}

func (h steerHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	// chains L1:每步 tool_result 先喂停滞检测器(纯函数,~0 成本);触发时注入消息
	// 已由检测器排入 pending(下一次 PreToolUse drain),这里只负责留痕回调。
	if h.det != nil {
		if ev := h.det.Observe(name, string(result), isErr); ev != nil {
			log.Printf("[work %s] 停滞检测触发(%s,连续 %d 次,签名 %s,第 %d 次)", h.label, ev.Kind, ev.Count, ev.Signature, ev.N)
			if h.onStuck != nil {
				h.onStuck(ev)
			}
		}
	}
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
}

// Stop 在 guard 原有语义之上补一层「空转回合」续跑:模型只输出了思考、既没给正文
// 也没调工具时，harness 会把它当成自然结束并以空 summary 收场(query.go 的
// ReasonCompleted + asst.Text())，一条本来还没做完的意图就这样断在半路。此时注入
// 一条续跑指令，让模型带着已有思考接着走。
func (h steerHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	var (
		prevent  bool
		blocking []string
		msg      string
	)
	if h.inner != nil {
		prevent, blocking, msg = h.inner.Stop(ctx, messages)
	}
	// inner 已经决定硬停、或已经要注入自己的续跑消息 → 尊重它，不再叠加。
	// limit<=0 = 用户把「空响应重试次数」配成了 -1，即显式关掉这层。
	if prevent || len(blocking) > 0 || h.nudges == nil || h.limit <= 0 || !isThinkingOnlyTurn(messages) {
		return prevent, blocking, msg
	}
	n := h.nudges.Add(1)
	if n > int64(h.limit) {
		log.Printf("[work %s] 空转回合(仅思考、无正文无工具)已达续跑上限 %d，放行收场", h.label, h.limit)
		return prevent, blocking, msg
	}
	log.Printf("[work %s] 空转回合(仅思考、无正文无工具)，注入续跑指令 (%d/%d)", h.label, n, h.limit)
	return false, []string{emptyTurnNudge}, ""
}

// KillWork cancels the in-flight work running intentID (planner's kill_work tool).
// The work's agent-core session honors ctx cancellation and aborts promptly.
func (e *Engine) KillWork(intentID int64) error {
	return e.KillWorkAs(intentID, agent.AbortKilledByPlanner)
}

// KillWorkAs is KillWork with an explicit named cause, so the activity trace can
// tell WHO terminated the work (planner vs main agent — cancelcause.go 的具名取消
// 规范要求每个取消点都登记原因).
func (e *Engine) KillWorkAs(intentID int64, cause *agent.AbortCause) error {
	e.workMu.Lock()
	run := e.work[intentID]
	e.workMu.Unlock()
	if run == nil {
		return fmt.Errorf("意图 %d 当前没有运行中的 work（可能已结束或未被领取）", intentID)
	}
	run.cancel(cause)
	return nil
}

// Broadcaster exposes the engine's live activity pub/sub (used by the SSE handler).
func (e *Engine) Broadcaster() *Broadcaster { return e.bc }

// emitActivity persists one captured step AND fans it out to live subscribers,
// from a single point so storage and the SSE stream never diverge.
func (e *Engine) emitActivity(t *Task, r db.Activity) db.Activity {
	id, err := e.appendActivity(t, r)
	if err != nil {
		// NO LONGER SILENT: dropping a record breaks command↔result pairing in the
		// trace — a tool_use whose tool_result was lost shows as "执行中" forever, and
		// a lost 'result'/'round' record leaves the session with no summary ("无总结").
		// Everything needed to分析根因 goes into ONE error-level line: reason class,
		// summary preview, running drop count for this task, and — on the FK case — a
		// live probe of WHY the parent exploration is unreachable.
		n := e.bumpDrop(t.ID)
		diag := ""
		// On the FK-parent failure (23503) probe the live DB so the log records WHY the
		// exploration is unreachable (row gone / wrong expID) instead of just that it is.
		if isFKViolation(err) {
			storeID := t.Store.ID()
			if exists, refs, maxID, dErr := e.m.pg.ExplorationDiag(storeID); dErr != nil {
				diag = fmt.Sprintf(" | FK诊断查询失败(store.expID=%d task.ExpID=%d): %v", storeID, t.ExpID, dErr)
			} else {
				diag = fmt.Sprintf(" | FK诊断: store.expID=%d task.ExpID=%d exploration存在=%v 引用它的task数=%d MAX(exploration.id)=%d",
					storeID, t.ExpID, exists, refs, maxID)
			}
		}
		log.Printf("[activity] task %s 丢弃活动记录(该任务累计第 %d 条) worker=%s kind=%s tool=%s tuid=%s reason=%s summary=%q: %v%s",
			t.ID, n, r.Worker, r.Kind, r.Tool, r.ToolUseID, dropReason(err), preview(r.Summary, 80), err, diag)
		e.touch(t.ID)
		return r
	}
	r.ID = id
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	e.bc.Publish(t.ID, r)
	e.touch(t.ID)
	return r
}

// appendActivity persists one activity row, retrying briefly on write failure.
// Concurrent planner + worker inserts into the same exploration's activity log
// occasionally fail; a couple of quick retries recover most. Crucially, every
// failure is now LOGGED (it used to be swallowed by an `if err == nil`), so the
// underlying DB error is finally visible for diagnosis.
func (e *Engine) appendActivity(t *Task, r db.Activity) (int64, error) {
	var id int64
	var err error
	for attempt := 1; attempt <= 3; attempt++ {
		if id, err = t.Store.AppendActivity(r); err == nil {
			if attempt > 1 {
				log.Printf("[activity] task %s 写入第 %d 次重试成功 (worker=%s kind=%s tool=%s)",
					t.ID, attempt, r.Worker, r.Kind, r.Tool)
			}
			return id, nil
		}
		log.Printf("[activity] task %s 写入失败 (第 %d/3 次, worker=%s kind=%s tool=%s expID=%d): %v",
			t.ID, attempt, r.Worker, r.Kind, r.Tool, t.Store.ID(), err)
		time.Sleep(time.Duration(attempt) * 25 * time.Millisecond)
	}
	return 0, err
}

// SetReadiness wires the global "an LLM provider is configured" predicate (read by
// Ready() / the llm_configured indicator). Called once at startup.
func (e *Engine) SetReadiness(fn func() bool) { e.readiness = fn }

// SetAgentResolver installs a per-task planner/worker resolver (wired by the server).
// Called once at startup before any task loop runs, so no lock is needed on reads.
func (e *Engine) SetAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = false
}

// SetAuthoritativeAgentResolver installs a resolver whose nil result must not
// fall through to the global provider. Task-level failover chains use this so a
// fully exhausted chain cannot silently bypass its configured boundary.
func (e *Engine) SetAuthoritativeAgentResolver(fn func(t *Task) (*agent.Planner, *agent.Worker)) {
	e.resolve = fn
	e.resolveAuthoritative = true
}

// snapshotFor returns the planner/worker a task should run on, from the task-router
// resolver. nil,nil means the task is deliberately unavailable (e.g. an exhausted
// failover chain); there is no global-pair fallback.
// notifyTaskCompleted 写入一条「任务完成」通知事件。
//
// 三处把任务落成 done 的地方都调它：
//   · planner 判定所有目标达成（主路径）
//   · goalless 任务（人工直投）frontier 跑干
//   · 任务级超时收尾且 met=true
// 集中在一个函数里，"任务完成必有通知"这条语义只有一处定义，
// 后面再加落 done 的路径时不容易漏。
func (e *Engine) notifyTaskCompleted(t *Task) {
	if e == nil || e.m == nil || e.m.pg == nil || t == nil {
		return
	}
	// 统计直接从任务列表指标里取：它们已经是现成的聚合查询，
	// 不用再为通知单独写一遍 goals/findings/asset 的计数 SQL。
	var (
		goalsMet, goalsTotal int
		findingsTotal        int
		findingsSummary      string
	)
	if all, err := e.m.pg.TaskListMetricsAll(); err == nil {
		if m, ok := all[t.ExpID]; ok {
			goalsMet, goalsTotal = m.Goals.Met, m.Goals.Total
			f := m.Findings
			findingsTotal = f.Critical + f.High + f.Medium + f.Low
			var parts []string
			if f.Critical > 0 {
				parts = append(parts, fmt.Sprintf("严重 %d", f.Critical))
			}
			if f.High > 0 {
				parts = append(parts, fmt.Sprintf("高 %d", f.High))
			}
			if f.Medium > 0 {
				parts = append(parts, fmt.Sprintf("中 %d", f.Medium))
			}
			if f.Low > 0 {
				parts = append(parts, fmt.Sprintf("低 %d", f.Low))
			}
			findingsSummary = strings.Join(parts, " · ")
		}
	} else {
		log.Printf("[notify] task %s 取统计失败（通知照发，只少了细节）: %v", t.ID, err)
	}

	durationSec := int64(0)
	if t.CreatedAt > 0 {
		if d := time.Now().Unix() - t.CreatedAt; d > 0 {
			durationSec = d
		}
	}

	name := strings.TrimSpace(t.Name)
	if name == "" {
		// 没命名就用描述（截断）—— 推送里「任务 #732」这种看着没有信息量
		name = strings.TrimSpace(t.Description)
		if len([]rune(name)) > 40 {
			name = string([]rune(name)[:40]) + "…"
		}
	}
	if name == "" {
		name = "任务 #" + t.ID
	}
	// TaskID 必须是 PG 任务 id（tasks.id），不是 exploration id：
	// 通知的过滤（filter.task_ids）、渠道里配的任务、前端详情页链接全都按 tasks.id 走。
	// 这里原来是 t.ExpID，事件写进去了但按任务查不到，详情链接也会指向错误的 id。
	pgTaskID, _ := strconv.ParseInt(t.ID, 10, 64)
	snap := notify.Snapshot{
		Kind:            notify.EventTaskCompleted,
		TaskID:          pgTaskID,
		TaskName:        name,
		GoalsMet:        goalsMet,
		GoalsTotal:      goalsTotal,
		FindingsTotal:   findingsTotal,
		FindingsSummary: findingsSummary,
		DurationSec:     durationSec,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := e.m.pg.AddNotificationEvent(ctx, notify.EventTaskCompleted, 0, snap); err != nil {
		// 通知失败不影响任务终态：任务已经 done 了，丢一条推送比回滚状态轻得多。
		log.Printf("[notify] task %s 写完成事件失败: %v", t.ID, err)
	}
}

func (e *Engine) snapshotFor(t *Task) (*agent.Planner, *agent.Worker) {
	if e.resolve != nil {
		p, w := e.resolve(t)
		if (p != nil && w != nil) || e.resolveAuthoritative {
			return p, w
		}
	}
	return nil, nil
}

// Ready reports whether a global LLM provider is configured (via the readiness
// predicate wired at startup).
func (e *Engine) Ready() bool {
	return e.readiness != nil && e.readiness()
}

// ReadyFor reports whether a specific task can resolve a planner/worker pair.
// An explicit task profile chain can be runnable even when no global default
// provider is configured, so task status must not rely on Ready alone.
func (e *Engine) ReadyFor(t *Task) bool {
	p, w := e.snapshotFor(t)
	return p != nil && w != nil
}

// Run starts the planner loop + N worker loops for a task. The loops always run
// but no-op until an LLM is configured (so a task created while idle picks up
// automatically once LLM is set from the UI).
func (e *Engine) Run(ctx context.Context, t *Task) {
	// 每任务并发数：任务级 worker_count >0 时用它，否则跟随全局 Workers()。
	// 真正的起停交给 workerPoolLoop —— 它会每 2 秒重读一次，改并发立即生效。
	globalWorkers := e.m.Workers()
	workers := e.desiredWorkers(t)
	e.deleteMu.RLock()
	if e.IsDeleting(t.ID) {
		e.deleteMu.RUnlock()
		return
	}
	if _, loaded := e.started.LoadOrStore(t.ID, true); loaded {
		e.deleteMu.RUnlock()
		t.Notify() // already running — just nudge a planning round
		return
	}
	// 记录实际并发数：任务级覆盖时和全局值不同，便于排查「改了并发没生效」。
	log.Printf("[engine] task %s: %d worker(s) (worker_count=%d, global=%d)", t.ID, workers, t.lifecycleSnapshot().WorkerCount, globalWorkers)
	// 1 个 planner + 1 个并发监督 + 初始 workers（监督会在运行中按需增减）
	rt := e.registerTaskRoutines(ctx, t.ID, 2+workers)
	e.deleteMu.RUnlock()
	e.touch(t.ID)
	e.runTaskRoutine(rt, t, func(loopCtx context.Context) { e.plannerLoop(loopCtx, t) })
	e.runTaskRoutine(rt, t, func(loopCtx context.Context) { e.workerPoolLoop(loopCtx, t, rt) })
	e.startDeadlineCoordinator(ctx, t) // 任务级超时定时器(仅 timeout>0;去重)
	// 仅在「完全没有活动意图(open+running)」时才 kick 首轮规划。带种子意图的任务:种子已
	// 是 open,或已被上面刚起的 worker 抢先 claim 成 running——两种都算「有活干」,一律跳过
	// 首轮 planner,worker 直接领种子意图开跑,跑完由 NotifyDone/心跳唤醒 planner。
	// ⚠️ 不能用 Frontier(只数 open):worker 领取(open→running)与本检查存在竞态,会误 kick。
	// 重启自动恢复时也可能只剩 running 意图,同样应跳过。
	if has, _ := t.Store.HasActiveIntent(); !has {
		t.Notify() // kick the first planning round (acted on once LLM is ready)
	}
}

// workerSlotSet 是某任务当前活着的 worker 集合（下标从 1 开始，对应 work#N）。
type workerSlotSet struct {
	mu     sync.Mutex
	cancel map[int]context.CancelFunc
}

func (s *workerSlotSet) put(i int, cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancel[i] = cancel
	s.mu.Unlock()
}

func (s *workerSlotSet) drop(i int) context.CancelFunc {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cancel[i]
	delete(s.cancel, i)
	return c
}

func (s *workerSlotSet) stopAll() {
	s.mu.Lock()
	for i, c := range s.cancel {
		c()
		delete(s.cancel, i)
	}
	s.mu.Unlock()
}

// desiredWorkers 读「这个任务当前应该开几个 worker」：任务级 worker_count 优先，
// 否则跟随全局 workers 设置。每次热调整都重新读，改完 2 秒内生效。
func (e *Engine) desiredWorkers(t *Task) int {
	n := e.m.Workers()
	if wc := t.lifecycleSnapshot().WorkerCount; wc > 0 {
		n = wc
	}
	if n < 1 {
		n = 1
	}
	if n > 32 { // 单任务上限，防止手滑写成 500 把机器打爆
		n = 32
	}
	return n
}

// workerPoolLoop 常驻监督：每 2 秒比对「想要的并发」与「实际活着的 worker」，
// 少了补、多了收。这样界面上改并发立即生效，不用暂停/恢复任务。
func (e *Engine) workerPoolLoop(ctx context.Context, t *Task, rt *taskRuntime) {
	slotsAny, _ := e.workerSlots.LoadOrStore(t.ID, &workerSlotSet{cancel: map[int]context.CancelFunc{}})
	slots := slotsAny.(*workerSlotSet)
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	defer slots.stopAll()

	syncOnce := func() {
		want := e.desiredWorkers(t)
		// 收：下标超过 want 的取消
		slots.mu.Lock()
		var shrink []int
		for i := range slots.cancel {
			if i > want {
				shrink = append(shrink, i)
			}
		}
		slots.mu.Unlock()
		for _, i := range shrink {
			if c := slots.drop(i); c != nil {
				c()
				log.Printf("[engine] task %s 并发降到 %d，回收 work#%d", t.ID, want, i)
			}
		}
		// 补：缺的下标新起
		for i := 1; i <= want; i++ {
			slots.mu.Lock()
			_, alive := slots.cancel[i]
			slots.mu.Unlock()
			if alive {
				continue
			}
			wctx, cancel := context.WithCancel(ctx)
			slots.put(i, cancel)
			name := fmt.Sprintf("work#%d", i)
			rt.wg.Add(1) // 监督 goroutine 还活着，计数不为 0，此时 Add 是安全的
			e.runTaskRoutine(rt, t, func(_ context.Context) { e.workerLoop(wctx, t, name) })
			log.Printf("[engine] task %s 开 work#%d（目标并发 %d）", t.ID, i, want)
		}
	}

	syncOnce()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			syncOnce()
		}
	}
}

// plannerHeartbeatInterval 解析任务的 planner 心跳间隔。db.CreateTask 已归一
// (低于 600 一律抬到 600);这里再兜一次底,防内存态异常值。
func plannerHeartbeatInterval(t *Task) time.Duration {
	sec := t.PlanHeartbeatSeconds
	if sec < db.MinPlanHeartbeatSeconds { // 下限=默认=600(10min)
		sec = db.MinPlanHeartbeatSeconds
	}
	return time.Duration(sec) * time.Second
}

// resetPlannerTimer 安全重臂一个可能已触发的 Timer(标准 Stop→drain→Reset 模式)。
func resetPlannerTimer(timer *time.Timer, d time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	timer.Reset(d)
}

func (e *Engine) plannerLoop(ctx context.Context, t *Task) {
	interval := plannerHeartbeatInterval(t)
	// 心跳定时器在 loop 入口臂 = 从任务 start 计时:即使是跳过首轮 planner 的 seed 任务
	// (Run 里 frontier 非空不 kick 首轮)、这里一直阻塞,心跳也会在「任务 start + interval」
	// 触发第一轮规划。之后每次唤醒(边沿/心跳)都重臂 = 距上次任意规划触发的时长。
	heartbeat := time.NewTimer(interval)
	defer heartbeat.Stop()

	// runRound 跑一轮规划(含 debounce 合并 + 各 guard)。src 仅用于日志区分触发来源。
	runRound := func(src string) {
		// debounce: coalesce a burst of changes into one planning round
		timer := time.NewTimer(e.debounce)
	drain:
		for {
			select {
			case <-t.notify:
			case <-timer.C:
				break drain
			}
		}
		planner, _ := e.snapshotFor(t)
		if planner == nil {
			return // idle until LLM configured
		}
		if e.IsPaused(t.ID) {
			return // user-paused: don't plan
		}
		if e.IsDeleting(t.ID) {
			return
		}
		// terminal task (goals all met → done, or failed): the run is over. A
		// resume/nudge — e.g. auto-resume of the active task on restart — must NOT
		// re-plan (it would burn an LLM round and re-confirm a settled result).
		if isTerminalStatus(t.lifecycleSnapshot().Status) {
			return
		}
		// 任务级超时收尾中:丢弃普通唤醒——worker 收尾写回、Resume 的 Notify 都不再
		// 触发常规规划轮;终局那一轮由协调器(settleTask)直接驱动,不走这里。
		if e.isSettling(t.ID) {
			return
		}
		// goalless（人工直投）分支：任务已无 open 目标时 planner 不跑——跑了会重判
		// met→cancelExec 杀掉用户经主 agent 直投的意图。是否结束改由 frontier 决定：
		// 还有 open/running 意图 → 保持 running、静默等待；意图已全部跑干 → 落 done。
		// 整段纯 Go、不触发任何 LLM 调用，也不打规划轮 marker。
		if open, err := t.Store.HasOpenGoal(); err == nil && !open {
			t.drainTriggers() // 丢弃累积的 done/finding 触发，避免 goalless 长会话里无界增长
			if active, err := t.Store.HasActiveIntent(); err == nil && !active {
				// frontier 抽干且无在跑意图 → 收尾。用 Guarded 版做 CAS，避免踩到并发的
				// pause/delete/超时收尾的状态转换。
				if won, err := e.m.SetTaskStatusGuarded(t.ID, "done"); err != nil {
					log.Printf("[goalless] task %s 收尾落 done 失败: %v", t.ID, err)
				} else if won {
					e.emitActivity(t, db.Activity{Worker: "system", Kind: "text",
						Summary: "目标已全部达成，直投意图已执行完毕，任务结束"})
					e.notifyTaskCompleted(t)
				}
			}
			return // goalless 分支永不进入 planner.Plan
		}
		if !e.beginTaskOperation(t.ID) {
			return
		}
		defer e.decInflight(t.ID)
		e.stampFirstRun(t) // 首次真正规划 → 盖 first_run_at + 算 deadline(仅带 timeout 的任务)
		e.touch(t.ID)
		emit := func(r db.Activity) { e.emitActivity(t, r) }
		ectx := e.clockCtx(e.execContextFor(ctx, t.ID), t, false) // cancellable by Pause; 带任务 deadline
		if ectx.Err() != nil || e.IsDeleting(t.ID) {
			return
		}
		log.Printf("[planner] task %s 规划中…(%s 触发)", t.ID, src)
		// round marker: each Plan() is one planner round; emit a boundary so the
		// UI can separate rounds in the transcript (kind='round').
		e.emitActivity(t, db.Activity{Worker: "planner", Kind: "round",
			Summary: fmt.Sprintf("第 %d 轮规划", e.nextPlannerRound(t.ID))})
		// what fired this round (worker done / finding; may be several — debounce
		// coalesces a burst; empty for time/heartbeat wakes).
		triggers := t.drainTriggers()
		taskIDInt, _ := strconv.ParseInt(t.ID, 10, 64)
		e.BeginLLMCall(t.ID)
		met, reason, err := planner.Plan(ectx, taskIDInt, e.m.assets, t.Store, t.Goal, triggers, emit)
		e.EndLLMCall(t.ID)
		// 规划停摆（目标未达成却一个意图都不派）多数是模型拒答：写一大段"需要
		// 授权、这是生产环境"然后收手。换兜底模型重规划，最多 2 次。
		// 两种都算停摆：写一段话就收手（ErrPlannerNoIntent），或拒答直接以错误
		// 收场（ErrRefusalGaveUp，假模型/强拒的模型会走这条）。
		plannerStalled := func(e2 error) bool {
			return errors.Is(e2, agent.ErrPlannerNoIntent) || errors.Is(e2, agent.ErrRefusalGaveUp)
		}
		for n := int32(0); plannerStalled(err) && n < 2 && ectx.Err() == nil; n++ {
			ok, attempt := e.plannerToFallback(t)
			if !ok {
				break
			}
			e.emitActivity(t, db.Activity{Worker: "planner", Kind: "hint",
				Summary: "规划未产出任何意图（目标未达成），已切兜底模型重规划"})
			log.Printf("[planner] task %s 规划停摆，切兜底模型重规划（第 %d 次）", t.ID, attempt)
			e.BeginLLMCall(t.ID)
			met, reason, err = planner.Plan(ectx, taskIDInt, e.m.assets, t.Store, t.Goal, triggers, emit)
			e.EndLLMCall(t.ID)
			if !plannerStalled(err) {
				break
			}
		}
		switch {
		case err != nil && ectx.Err() == nil:
			// 鉴权失败 / 上下文超限属于"确定性不可重试"：直接把任务置 blocked 并写清原因，
			// 而不是每轮重试刷日志（2026-12-11 事故：key 失效刷了一整晚没人发现）。
			if e.handleLLMBlock(t.ID, t, err) {
				return
			}
			log.Printf("[planner] task %s 规划出错: %v", t.ID, err)
		case met:
			log.Printf("[planner] task %s 判定目标达成: %s", t.ID, reason)
			// 所有目标达成 → 持久化任务状态为 done（前端 DTO 会优先展示该终态）。
			if err := e.m.SetTaskStatus(t.ID, "done"); err != nil {
				log.Printf("[planner] task %s 标记完成落库失败: %v", t.ID, err)
			} else {
				// 主路径：planner 判定所有目标达成。落库成功才通知，
				// 否则推送说"完成"而库里还是 running，对不上。
				e.notifyTaskCompleted(t)
			}
			// 完成不代表进程自动退：agent 起的 daemon（wmic detached）不会因为
			// 任务 done 就停，不收就一直跑。
			tid := t.ID
			go func() {
				if n := killTaskResidualsForEngine(e.m.dir, tid); n > 0 {
					log.Printf("[cleanup] task %s done, killed %d residual proc", tid, n)
				}
			}()
			// 任务已判完成 → 立刻取消在跑的 worker：它们手头的意图跑出来也没意义了。
			// 下一轮 worker 循环撞终态门就不再领新意图;被取消的这批走下方"任务已完成"分支
			// 归为 stopped(而非 blocked)。
			e.cancelExec(t.ID, agent.AbortGoalMet)
		default:
			log.Printf("[planner] task %s 规划完成", t.ID)
		}
		e.touch(t.ID)
	}

	// P0 意图领取超时巡检:独立于规划心跳(心跳间隔 ≥10min,而 P0 超时是 5min,
	// 且全部 worker 忙碌时 worker 循环都在 runIntent 里,没人会发现 frontier 里的
	// P0 积压)。纯 db 读 + 一次性 hint 写入,不触发 LLM 调用。见 intent_watchdog.go。
	watchdog := time.NewTicker(p0WatchInterval)
	defer watchdog.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-watchdog.C:
			e.reportOverdueP0Intents(t)
			continue // 巡检不是规划触发,不重臂规划心跳
		case <-t.notify:
			runRound("edge") // worker 结束 / finding / kill / resume / seed 首轮
		case <-heartbeat.C:
			// 周期兜底:死锁兜底 + 唤醒去监督飞行中的 worker(steer/kill) + 周期复查。
			runRound("heartbeat")
		}
		// 每次唤醒(边沿或心跳)后重臂心跳:任意规划触发都重算这段静置计时。
		resetPlannerTimer(heartbeat, interval)
	}
}

func (e *Engine) workerLoop(ctx context.Context, t *Task, name string) {
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		_, worker := e.snapshotFor(t)
		if worker == nil {
			if sleepCtx(ctx, 1500*time.Millisecond) {
				return
			}
			continue
		}
		if e.IsPaused(t.ID) {
			if sleepCtx(ctx, 1000*time.Millisecond) {
				return
			}
			continue // user-paused: don't claim/execute intents
		}
		if e.IsDeleting(t.ID) {
			return
		}
		if e.isSettling(t.ID) {
			if sleepCtx(ctx, 1000*time.Millisecond) {
				return
			}
			continue // 任务超时收尾中:不再领新意图(在跑的自行收尾,协调器等其 drain)
		}
		if isTerminalStatus(e.m.TaskStatus(t.ID)) {
			if sleepCtx(ctx, 1000*time.Millisecond) {
				return
			}
			continue // 任务已终态(done/failed/timeout):停止领取遗留意图,别在完成后空跑 frontier
		}
		if !e.beginTaskOperation(t.ID) {
			return
		}
		claimed := e.runWorkerStep(ctx, t, name, worker)
		e.decInflight(t.ID)
		if !claimed && sleepCtx(ctx, 800*time.Millisecond) {
			return
		}
	}
}

// runWorkerStep claims one intent from the frontier and fully settles it via
// runIntent. Returns false when nothing was claimable. The pool worker loop is its
// only caller.
func (e *Engine) runWorkerStep(ctx context.Context, t *Task, name string, worker *agent.Worker) bool {
	intent := e.claimNext(t, name)
	if intent == nil {
		return false
	}
	log.Printf("[worker %s] task %s 领取意图 #%d", name, t.ID, intent.ID)
	return e.runIntent(ctx, t, name, worker, intent, "", "")
}

// runIntent executes and fully settles one already-claimed (state=running) intent.
// Both the pool worker loop (via runWorkerStep) and the human-message handler (via
// runDetachedIntent, a dedicated goroutine outside the worker pool) call it, so the
// execute/retry/state-write logic lives in exactly one place. A non-empty message
// is injected as this turn's input through ExecuteWithMessage; requestID keys the
// transcript marker that dedups re-injection across model_error retries. The caller
// must already hold one task-operation admission for the whole sequence so a delete
// cannot observe quiescence between the LLM return and the final DB writes.
func (e *Engine) runIntent(ctx context.Context, t *Task, name string, worker *agent.Worker, intent *db.Node, requestID, message string) bool {
	hasChatMessage := message != ""
	e.stampFirstRun(t) // 首次真正执行 → 盖 first_run_at + 算 deadline(仅带 timeout 的任务)
	e.touch(t.ID)
	emit := func(r db.Activity) { e.emitActivity(t, r) }
	ectx := e.clockCtx(e.execContextFor(ctx, t.ID), t, false) // cancellable by Pause; 带任务 deadline
	if ectx.Err() != nil || e.IsDeleting(t.ID) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "open"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 领取后回退失败: %v", name, t.ID, intent.ID, err)
		}
		return true
	}
	// per-work child context so the planner's kill_work can stop just this work.
	workCtx, workCancel := context.WithCancelCause(ectx)
	handle := e.registerWork(intent.ID, t.ID, workCancel)
	if handle == nil {
		// 同一意图上已经有一条活着的运行（重复领取：两条运行共用 work map 里一个
		// 键，谁先收尾就会取消对方的 context）。不并行开第二条，直接让出这一轮。
		// 该意图的状态已由活着的运行持有为 running，无需回退；本次刚建的 ctx 立刻释放。
		workCancel(agent.AbortWorkFinished)
		e.logDuplicateClaim(name, t.ID, intent.ID)
		return false
	}
	// wrap the guard hooks so steer_work can inject a mid-run course-correction
	// for THIS intent (drained before the worker's next tool call).
	iid := intent.ID
	taskEmit := func(a db.Activity) {
		nid := iid
		a.NodeID, a.Worker = &nid, name
		emit(a)
	}
	label := fmt.Sprintf("%s · #%d", name, iid)
	workCtx = intercept.WithTaskContext(workCtx, t.ID, label, taskEmit)
	// 这条意图被拒答过、已钉了兜底模型（intent 级，不是任务级）→ 本轮就用它跑。
	// 只影响这一条 intent；同任务其它意图仍走任务/全局的正常 key。
	if ip, err := t.Store.IntentLLMProfile(iid); err == nil && ip > 0 {
		workCtx = WithIntentProfile(workCtx, ip)
		log.Printf("[armor] 意图 #%d 本轮使用钉住的兜底模型 #%d", iid, ip)
	}
	// nudges 有意建在 model_error 重跑循环之外:空转续跑的上限是「这条意图」的总量，
	// 重跑一轮不该把额度清零重来。
	hooks := steerHooks{
		inner:  t.Guard.Hooks(),
		drain:  func() (steerMsg, bool) { return e.drainSteer(iid) },
		nudges: &atomic.Int64{},
		limit:  e.emptyTurnNudgeLimit(),
		label:  label,
	}
	// chains L1 停滞检测器同理:建在重跑循环外,冷却/触发上限按「这条意图」计,
	// 跨 model_error 重跑共享(见 steerHooks.det 注释)。触发时除注入转向指令外,
	// 留两道痕供 planner 感知:
	//  1) system activity —— 进 worker trace,planner 用 get_worker_output 能看到;
	//  2) hint 节点挂探索图 —— TriggerEvent 没有 system 类事件(manager.go 的
	//     pendingTriggers 只有 done/finding/goal*/cancelled),而 planner 每轮
	//     graph overview 必读 hints(agent/tools.go graphOverviewData),这是
	//     现有结构里检测信号进 planner 视野的既有通道(参照 add_hint 路径)。
	hooks.det = agent.NewStuckDetector(agent.DefaultStuckConfig())
	// chains L3 → L1:停滞触发时附上类别化转向建议(按意图 chain_tags 从对应类
	// 骨架抽"转向"条目,无匹配则为空、维持通用措辞)。一次性算好,整条意图不变。
	hooks.det.PivotHint = chainskel.PivotHintsForIntent(intent.Payload, 3)
	hooks.onStuck = func(ev *agent.StuckEvent) {
		taskEmit(db.Activity{Kind: "system", Tool: ev.Tool,
			Summary: fmt.Sprintf("停滞检测:连续 %d 次同质响应(%s,签名 %s)", ev.Count, ev.Kind, ev.Signature),
			Detail:  agent.StuckIntervention(*ev)})
		if t.Store != nil {
			if _, err := t.Store.AddNode(db.KindHint, map[string]any{"text": fmt.Sprintf(
				"【停滞检测】意图 #%d 的 worker 连续 %d 次同质/相似失败响应(签名 %s,工具 %s),信息梯度为零,平台已注入转向指令(第 %d 次)。规划时请避开同轴方向(换参数/信道/漏洞类/入口),或确认该方向已榨干再收尾。",
				iid, ev.Count, ev.Signature, ev.Tool, ev.N)}, 0, "active", "system", nil); err != nil {
				log.Printf("[work %s] 停滞检测 hint 写图失败: %v", label, err)
			}
		}
	}
	wTaskID, _ := strconv.ParseInt(t.ID, 10, 64)
	e.BeginLLMCall(t.ID)
	var reason harness.TerminalReason
	var wrote agent.WriteCounts
	var err error
	if hasChatMessage {
		reason, wrote, err = worker.ExecuteWithMessage(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emit, e.m.enrich, t.NotifyFinding, requestID, message)
	} else {
		reason, wrote, err = worker.Execute(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emit, e.m.enrich, t.NotifyFinding)
	}
	e.EndLLMCall(t.ID)
	// model_error 收场 → 额外重跑几次（退避后再试）。仅在意图仍属本 work、任务
	// 未暂停/未终止/未取消【且未进入收尾】时重试；否则让位给对应分支处理(收尾期不
	// 再重试,避免退避挤占其他 worker 的优雅收尾窗口)。
	maxRetries, retryBackoff := e.modelErrorRetryPolicy()
	for attempt := 1; attempt <= maxRetries &&
		retryableWorkerModelError(reason, err) &&
		workCtx.Err() == nil && ectx.Err() == nil && !e.IsPaused(t.ID) && !e.isSettling(t.ID); attempt++ {
		log.Printf("[worker %s] task %s 意图 #%d model_error 收场，%v 后重试 (%d/%d)",
			name, t.ID, intent.ID, retryBackoff, attempt, maxRetries)
		if sleepCtx(workCtx, retryBackoff) {
			break // 退避期间被取消（终止/暂停）→ 交给下方分支处理
		}
		e.BeginLLMCall(t.ID)
		if hasChatMessage {
			reason, wrote, err = worker.ExecuteWithMessage(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emit, e.m.enrich, t.NotifyFinding, requestID, message)
		} else {
			reason, wrote, err = worker.Execute(workCtx, name, wTaskID, e.m.assets, t.Store, intent, hooks, emit, e.m.enrich, t.NotifyFinding)
		}
		e.EndLLMCall(t.ID)
	}
	// Capture kill state before detachWork cancels workCtx. kill = this work's
	// ctx was cancelled (planner kill_work) while the TASK ctx kept running; a
	// pause cancels the task ctx (ectx) instead. Checking workCtx.Err() AFTER
	// unregister would always be true (unregister cancels it) → every completed
	// work would be wrongly marked stopped.
	workCause := context.Cause(workCtx)
	killed := workCtx.Err() != nil && ectx.Err() == nil
	action, completeWork := e.detachWork(handle)
	// A caller may stop waiting and release its in-memory reservation before the
	// agent honors cancellation. The named context cause remains authoritative and
	// still settles the stopped run into a recoverable state.
	if action == "" {
		switch {
		case errors.Is(workCause, agent.AbortWorkPausedByUser):
			action = "pause"
		case errors.Is(workCause, agent.AbortWorkCancelledByUser):
			action = "cancel"
		}
	}
	var controlErr error
	defer func() { completeWork(controlErr) }()
	if action == "pause" {
		controlErr = transitionIntentState(t.Store, intent.ID, "running", "paused")
		if controlErr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 暂停状态落库失败: %v", name, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s 意图 #%d 已暂停", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	if action == "cancel" {
		// Park the stopped run in paused before handing cleanup to the API. If the
		// request disconnects after cancellation, the intent remains recoverable and
		// a later cancel can finish cleanup instead of leaving a phantom running row.
		controlErr = transitionIntentState(t.Store, intent.ID, "running", "paused")
		if controlErr != nil {
			log.Printf("[worker %s] task %s 意图 #%d 取消栅栏落库失败: %v", name, t.ID, intent.ID, controlErr)
			return true
		}
		log.Printf("[worker %s] task %s 意图 #%d 已停止，等待取消清理", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	// if a pause cancelled this run mid-flight, return the intent to the frontier
	// so it is re-claimed on resume — the worker will resume the prior LLM
	// conversation from its transcript instead of restarting from scratch.
	if ectx.Err() != nil && taskExecutionPaused(context.Cause(ectx)) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "open"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 任务暂停回退失败: %v", name, t.ID, intent.ID, err)
		}
		return true
	}
	// 任务超时收尾的硬兜底 cancel(非 pause、非 kill)取消了本 run → 归为 exhausted(已收尾),
	// 不要误标 blocked。此时 worker 通常已在 settlement 阶段把结果写回。
	if ectx.Err() != nil && e.isSettling(t.ID) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "exhausted"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 超时收尾状态落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 因任务超时收尾结束(exhausted)，写回 %s", name, t.ID, intent.ID, wrote)
		e.touch(t.ID)
		return true
	}
	// 任务已判完成(done via 常规路径)→ 上面 cancelExec 取消了本 run。意图结果已无意义,
	// 标 stopped(不是 blocked),别污染已完成任务的意图状态。
	if ectx.Err() != nil && isTerminalStatus(e.m.TaskStatus(t.ID)) {
		if err := transitionIntentState(t.Store, intent.ID, "running", "stopped"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d 终态停止落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 因任务已完成而取消(stopped)", name, t.ID, intent.ID)
		e.touch(t.ID)
		return true
	}
	// killed by the planner: mark stopped (don't write back results, don't auto-reclaim).
	if killed {
		if err := transitionIntentState(t.Store, intent.ID, "running", "stopped"); err != nil {
			log.Printf("[worker %s] task %s 意图 #%d planner 停止落库失败: %v", name, t.ID, intent.ID, err)
		}
		log.Printf("[worker %s] task %s 意图 #%d 被终止(stopped)", name, t.ID, intent.ID)
		e.touch(t.ID)
		t.Notify()
		return true
	}
	if err != nil {
		log.Printf("[worker %s] intent %d: %v", name, intent.ID, err)
	}
	// 这次运行是否【正常收尾】：没被杀、没被暂停/删除、没出错。终态写落空时靠它决定要不要
	// 抢救补写（见下方终态分支）——正常收尾的结论已经进图，必须落终态，否则会被重复领取。
	settledNormally := err == nil && !killed && action == "" && !taskExecutionPaused(workCause)
	// terminal分流：撞步数上限 ≠ 完成。max_turns→exhausted（规划者据此知道这个方向
	// 试过但没真正做完、需换角度，而非当成已覆盖永久跳过）；出错→blocked；正常→done。
	state := "done"
	switch {
	case err != nil:
		state = "blocked"
	case reason == harness.ReasonMaxTurns:
		state = "exhausted"
		log.Printf("[worker %s] intent %d 撞步数上限(exhausted)，本次写回 %s", name, intent.ID, wrote)
	case reason == harness.ReasonTimeout:
		state = "exhausted"
		log.Printf("[worker %s] intent %d 运行超时(exhausted)，收尾后写回 %s", name, intent.ID, wrote)
	}
	if state == "blocked" && isTaskLLMChainExhausted(err) {
		_ = t.Store.SetIntentBlockedReason(intent.ID, db.IntentBlockedLLMQuota)
	} else {
		if state == "blocked" && errors.Is(err, agent.ErrRefusalGaveUp) {
			// 被模型拒答终结：记下原因，然后**换兜底模型把整条意图重跑**。
			// 不这么做的代价就是人力——拒绝的意图躺在 blocked 里等人一条条点重跑。
			_ = t.Store.SetIntentBlockedReason(intent.ID, db.IntentBlockedRefusal)
		}
		if state == "blocked" && errors.Is(err, agent.ErrEmptyOutput) {
			// 空手而归同样当故障处理：它什么都没证明，不能算"方向已覆盖"。
			_ = t.Store.SetIntentBlockedReason(intent.ID, db.IntentBlockedEmptyOutput)
		}
		if stateErr := transitionIntentState(t.Store, intent.ID, "running", state); stateErr != nil {
			// 库里已经是目标终态 → 视为成功。最典型的来源是 SetIntentBlockedReason：
			// 它顺手把 state 写成 blocked（额度耗尽/拒答/空输出都会走它），于是紧跟
			// 其后的 running→blocked CAS 必然扑空。这不是竞态，是重复写入，别报成失败。
			if cur, e2 := t.Store.GetNode(intent.ID); e2 == nil && cur != nil && cur.State == state {
				stateErr = nil
			}
			// 收尾竞态：暂停/恢复会把 running 的意图退回 open（好让恢复后重跑），而这条运行
			// 当时还在写终态 → running→done 的 CAS 落空。若这次是【正常收尾】，它的结论
			// （事实/资产/漏洞）已经进图，就必须把终态补上——否则意图停在 open 会被再次领取，
			// 同一方向白白重跑（实测同一条意图就这样跑了 3 轮）。只有异常收尾（被杀/出错/暂停）
			// 才让它留在 open 等重跑。
			if errors.Is(stateErr, db.ErrIntentStateConflict) && settledNormally {
				if cur, curErr := t.Store.GetNode(intent.ID); curErr == nil && cur != nil && intentStateReopenable(cur.State) {
					if retryErr := transitionIntentState(t.Store, intent.ID, cur.State, state); retryErr == nil {
						log.Printf("[worker %s] task %s 意图 #%d 收尾竞态:状态曾被退回 %s，已补写终态 %s",
							name, t.ID, intent.ID, cur.State, state)
						stateErr = nil
					}
				}
			}
			if stateErr != nil {
				log.Printf("[worker %s] task %s 意图 #%d 终态 %s 落库失败: %v", name, t.ID, intent.ID, state, stateErr)
			}
		}
	}
	// 这条意图正常收尾（done/exhausted）→ 清掉兜底 pin，以后重跑仍用正常 key；
	// blocked（含拒答/空输出）保留 pin，让紧跟其后的重跑继续用兜底模型。
	if state != "blocked" {
		_ = t.Store.SetIntentLLMProfile(intent.ID, 0)
	}
	// 拒答重跑必须排在终态落库之后：ReopenIntent 要从 blocked 才认，趁 running 时会扑空。
	if state == "blocked" && (errors.Is(err, agent.ErrRefusalGaveUp) || errors.Is(err, agent.ErrEmptyOutput)) {
		e.rerunWithFallback(t, intent.ID, err)
	}
	log.Printf("[worker %s] task %s 意图 #%d 结束: %s (写回 %s)", name, t.ID, intent.ID, state, wrote)
	e.touch(t.ID)
	t.NotifyDone(intent.ID) // results changed the graph -> wake the planner (with the just-finished intent id)
	return true
}

// rerunWithFallback 在意图被"模型没干活"终结后（拒答，或什么都没产出），把
// worker 切到兜底模型并把这条意图重跑一次。
//
// 为什么不用"同一次请求里换 provider"就够了：那层只在兜底模型当场肯回答时才有效，
// 一旦它也照着自己的习惯拒（或者输出为空），这一轮就是空的，意图照样躺进 blocked。
// 重跑是唯一能把"换了模型"落到下一整轮上的办法。
//
// 三处收敛，避免无限打转：
//   - 没配兜底模型 → 不动，保持人工重跑
//   - 同一意图最多自动重跑 2 次
//   - worker 的覆盖是指向兜底模型的**持续**绑定：后续别的 worker 也走它，
//     否则每换一条意图又回到会拒的模型上
// plannerStallCounts 记 planner 因"没派意图"被换兜底模型重规划过几次（每任务上限 2）。
// 放在包级而不是 Engine 字段：Engine 在多处按值传递/重建，字段计数实测会丢。
var plannerStallCounts sync.Map // taskID -> *int32

// plannerToFallback 把任务的 planner 模型钉到兜底模型。返回 false 表示没法切
// （没配兜底 / 已经钉在它上面且本轮已切过上限）。
func (e *Engine) plannerToFallback(t *Task) (bool, int32) {
	if e == nil || e.m == nil || e.m.pg == nil || t == nil {
		return false, 0
	}
	raw, _, _ := e.m.pg.GetSetting(settingArmorFallbackProfile)
	fb := parseInt64(raw)
	if fb <= 0 {
		log.Printf("[planner] task %s 规划停摆，但未配置兜底模型", t.ID)
		return false, 0
	}
	n := int32(0)
	if v, ok := plannerStallCounts.Load(t.ID); ok {
		n = atomic.LoadInt32(v.(*int32))
	}
	log.Printf("[planner] task %s 规划停摆计数 n=%d", t.ID, n)
	if n >= 2 {
		log.Printf("[planner] task %s 规划已切兜底 %d 次仍未成，停止重规划", t.ID, n)
		return false, n
	}
	if _, err := e.m.pg.Exec(
		`UPDATE tasks SET agent_llm_overrides = coalesce(agent_llm_overrides,'{}'::jsonb) || jsonb_build_object('planner', $2::bigint) WHERE id=$1`,
		t.ID, fb); err != nil {
		log.Printf("[planner] task %s 切兜底模型失败: %v", t.ID, err)
		return false, n
	}
	cnt := n + 1
	plannerStallCounts.Store(t.ID, &cnt)
	// 记下钉死时间：llm_recovery 的周期任务据此判断兜底是否该到期解绑
	// （见 llm_recovery.go）。没有这条时间戳，兜底一旦写入就永不回退。
	markPlannerPinStr(t.ID)
	return true, cnt
}

func (e *Engine) rerunWithFallback(t *Task, intentID int64, cause error) {
	if e == nil || e.m == nil || e.m.pg == nil || t == nil || e.admit == nil {
		return
	}
	why := "被拒答"
	if errors.Is(cause, agent.ErrEmptyOutput) {
		why = "空输出"
	}
	raw, _, _ := e.m.pg.GetSetting(settingArmorFallbackProfile)
	fb := parseInt64(raw)
	if fb <= 0 {
		log.Printf("[armor] 意图 #%d %s终结，但未配置兜底模型，留给人工重跑", intentID, why)
		return
	}
	// 开关（设置项，缺省视为开）。关掉后拒绝的意图仍旧只进 blocked 等人处理。
	if v, ok, _ := e.m.pg.GetSetting("armor_auto_rerun_on_refusal"); ok && v == "false" {
		log.Printf("[armor] 意图 #%d %s终结，自动重跑已关闭", intentID, why)
		return
	}
	// 上限可配（破甲面板），缺省 2、夹在 1..5。
	limit := int32(2)
	if raw, _, _ := e.m.pg.GetSetting("armor_refusal_rerun_max"); raw != "" {
		if n := int32(parseInt64(raw)); n > 0 {
			limit = n
		}
	}
	if limit > 5 {
		limit = 5
	}
	n := int32(0)
	if v, ok := e.refusalRerun.Load(intentID); ok {
		n = atomic.LoadInt32(v.(*int32))
	}
	if n >= limit {
		log.Printf("[armor] 意图 #%d 已被兜底模型重跑 %d 次仍未成，停止自动重跑", intentID, n)
		return
	}
	// 只钉【这一条意图】，绝不写 tasks.agent_llm_overrides：
	//
	// 老实现把兜底模型写到任务级 worker 覆盖上，等于整条任务永久换模型 —— 第一条
	// 意图被拒后，后面所有意图（包括本来用官方 key 跑得好好的那些）全被拖到兜底
	// 模型上跑。现在改成意图级的 llm_profile_id，跑完这条就回到正常链路。
	var cur int64
	_ = e.m.pg.QueryRow(`SELECT coalesce(llm_profile_id,0) FROM exploration_nodes WHERE id=$1`, intentID).Scan(&cur)
	switched := cur != fb
	if switched {
		if err := t.Store.SetIntentLLMProfile(intentID, fb); err != nil {
			log.Printf("[armor] 意图 #%d 钉兜底模型失败，不自动重跑: %v", intentID, err)
			return
		}
	}
	reopened, err := t.Store.ReopenIntent(intentID)
	if err != nil || !reopened {
		log.Printf("[armor] 意图 #%d 重开失败(可能已被抢): err=%v reopened=%v", intentID, err, reopened)
		return
	}
	cnt := n + 1
	e.refusalRerun.Store(intentID, &cnt)
	if _, err := e.admit(t, "resume"); err != nil {
		log.Printf("[armor] 意图 #%d 已指向兜底模型 #%d 但任务复活失败: %v", intentID, fb, err)
		return
	}
	if switched {
		log.Printf("[armor] 意图 #%d %s终结 → 仅这条意图改用兜底模型 #%d 重跑（第 %d 次），其它意图仍走原 key", intentID, why, fb, cnt)
	} else {
		log.Printf("[armor] 意图 #%d %s终结 → 这条意图已在兜底模型 #%d 上，直接重跑（第 %d 次）", intentID, why, fb, cnt)
	}
}

// runDetachedIntent runs one paused intent OUTSIDE the worker pool in its own
// goroutine — the human-message path. It transitions the intent paused->running
// itself (never through 'open'), so the pool, which only claims 'open', can never
// race it; the "at most one run per intent" invariant still holds because winning
// the CAS is the sole entry and work[intentID] was cleared when the pause settled.
// Because it does not compete for a frontier slot, a user message continues the
// worker immediately even when all pool slots are busy (mirroring how the
// main-agent chat handler starts its run directly). The spawned goroutine owns one
// task-operation admission for the whole run and roots its context at ctx (pass the
// server root, never the HTTP request, so a disconnect cannot strand the run while
// task pause/delete/shutdown still stops it). Returns an error if the run could not
// be started; the intent is left untouched in that case.
func (e *Engine) runDetachedIntent(ctx context.Context, t *Task, intentID int64, requestID, message, agentMessage string) error {
	if !e.beginTaskOperation(t.ID) {
		return fmt.Errorf("task is being deleted")
	}
	release := true
	defer func() {
		if release {
			e.decInflight(t.ID)
		}
	}()
	_, worker := e.snapshotFor(t)
	if worker == nil {
		return fmt.Errorf("worker 尚未就绪")
	}
	node, err := t.Store.GetNode(intentID)
	if err != nil {
		return err
	}
	if node == nil || node.Kind != db.KindIntent {
		return fmt.Errorf("intent not found")
	}
	changed, err := t.Store.CompareAndSetIntentState(intentID, "paused", "running")
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("%w: 意图不再是 paused 状态", db.ErrIntentStateConflict)
	}
	node.State, node.Owner = "running", "chat"
	// Record the human turn as a visible activity BEFORE the run starts, so it is
	// ordered ahead of any worker step and never appears without the run happening.
	// Keep the UI copy concise; ExecuteWithMessage writes the server-resolved
	// reference snapshot into the intent transcript as the LLM input.
	uid := intentID
	e.emitActivity(t, db.Activity{NodeID: &uid, Worker: "user", Kind: "user", Summary: message, Detail: message})
	release = false // ownership of the admission passes to the goroutine
	go func() {
		defer e.decInflight(t.ID)
		e.runIntent(ctx, t, "chat", worker, node, requestID, agentMessage)
	}()
	return nil
}

// intentStateReopenable 报告某个意图状态是否是「被暂停/删除退回、等着重跑」的状态。
// 只有在这两种状态下，一条【正常收尾】的运行才允许把终态补写上去——终态
// (done/exhausted/blocked/stopped)与 running 一律不许覆盖。
func intentStateReopenable(state string) bool {
	return state == "open" || state == "paused"
}

func taskExecutionPaused(cause error) bool {
	var abort *agent.AbortCause
	if !errors.As(cause, &abort) {
		return false
	}
	switch abort.Code {
	case "paused_by_user", "paused_by_orchestrator", "paused_on_reload", "paused_race_guard",
		"queued_for_admission", "llm_unavailable_queued", "task_deleted":
		return true
	default:
		return false
	}
}

func sleepCtx(ctx context.Context, d time.Duration) (done bool) {
	select {
	case <-ctx.Done():
		return true
	case <-time.After(d):
		return false
	}
}

func (e *Engine) claimNext(t *Task, name string) *db.Node {
	fr, _ := t.Store.Frontier(20)
	for _, in := range fr {
		if ok, _ := t.Store.ClaimIntent(in.ID, name); ok {
			return in
		}
	}
	return nil
}
