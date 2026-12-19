package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Autumn-27/artex/goaltext"
	"log"
	"strings"
	"sync"

	"github.com/Autumn-27/artex/agent/chainskel"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/guard"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// Planner is the event-driven LLM planner (docs §4.3): each time the asset or
// exploration graph changes (debounced), it reads the exploration route, queries
// assets, judges whether the task goal is met, and emits 0..N exploration intents
// into the frontier. It is the sole intent generator.
type Planner struct {
	findingRecorder    FindingRecorder
	prov               llm.Provider
	model              string
	tx                 *transcript.Store                      // raw LLM conversation persistence (nil = off)
	window             int                                    // context window in tokens (for compaction)
	windowFn           func() int                             // optional dynamic task-chain minimum
	maxTurns           int                                    // max agent turns per run (0 = unlimited)
	killWork           func(intentID int64) error             // engine callback to terminate a running work (nil = off)
	steerWork          func(intentID int64, msg string) error // engine callback to steer a running work mid-run (nil = off)
	proxyAddr          string                                 // recording proxy for WebFetch (empty = direct)
	proxyCACert        string                                 // recording proxy's CA cert path (HTTPS verify)
	webSearch          WebSearchOpts                          // web_search tool backend selection (off by default)
	workDir            string                                 // shared work dir (surfaced in prompt as artifact-output target)
	injectConstraints  func() bool                            // resolver: inject task operation constraints into system prompt? (nil = yes)
	nonStreamingFn     func() bool                            // resolver: use non-streaming (Complete) path? (nil = streaming)
	maxTokensFn        func() int                             // resolver: per-reply output cap (nil/0 = send no cap)
	compactor          *Compactor                             // cold-node compaction (§7); nil = disabled
	guard              *guard.Guard                           // optional; nil disables intercept hooks for planner tool calls
	noaEnabledFn       func() bool                            // resolver: use experimental noa compaction? (nil = off)
	licenseFn          licenseChecker
	scopeAutoApproveFn func() bool // 自动批准扩 scope 开关（server 注入，nil=关）                         // 授权校验回调（server 注入）；nil = 不校验

	// todos keeps ONE plan-scratchpad per task (keyed by exploration id) so the
	// planner's multi-step plan survives across wake-ups — each Plan() is a fresh
	// session, but the shared store lets it record a serial exploit chain once and
	// dispatch it step-by-step over rounds instead of front-loading it in parallel.
	todoMu sync.Mutex
	todos  map[int64]*actool.TodoStore
}

func NewPlanner(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *Planner {
	return &Planner{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns, todos: map[int64]*actool.TodoStore{}}
}

func (p *Planner) SetCompactionWindowResolver(fn func() int) { p.windowFn = fn }

// SetCompactor wires the cold-node compactor (cold-digest §7). Called each
// planner wake-up to advance the round counter, maintain cold stamps, and
// (off the hot path) fold cold nodes into digests. nil = feature disabled.
func (p *Planner) SetCompactor(c *Compactor) { p.compactor = c }

// SetNonStreaming wires a resolver deciding whether runs use the non-streaming
// model path (true = non-streaming). nil/unset = streaming (default).
func (p *Planner) SetNonStreaming(fn func() bool) { p.nonStreamingFn = fn }

// SetLicenseCheck 注入授权校验回调（server 层在构造 engine 时调用）。
func (p *Planner) SetLicenseCheck(fn func() bool) { p.licenseFn = fn }

// SetScopeAutoApprove 注入「自动批准扩 scope」开关（p.setup 时传给 ToolSet）。
func (p *Planner) SetScopeAutoApprove(fn func() bool) { p.scopeAutoApproveFn = fn }

// SetNoaEnabled wires a resolver deciding whether runs use the experimental noa
// context compaction (norma v0.4). nil/unset = off (built-in compaction). Read
// per run, so toggling only affects later runs.
func (p *Planner) SetNoaEnabled(fn func() bool) { p.noaEnabledFn = fn }

func (p *Planner) nonStreaming() bool { return p.nonStreamingFn != nil && p.nonStreamingFn() }

// SetMaxTokens wires a resolver for the per-reply output cap. nil/unset or 0 =
// send no cap and let the endpoint decide. Read per run, like nonStreaming.
func (p *Planner) SetMaxTokens(fn func() int) { p.maxTokensFn = fn }

func (p *Planner) maxTokens() int {
	if p.maxTokensFn == nil {
		return 0
	}
	return p.maxTokensFn()
}

func (p *Planner) compactionWindow() int {
	if p.windowFn != nil {
		return p.windowFn()
	}
	return p.window
}

// SetProxy points the planner's WebFetch at the recording proxy plus the CA cert
// it trusts to verify HTTPS through it (empty addr = direct).
func (p *Planner) SetProxy(addr, caCert string) { p.proxyAddr, p.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend for the planner (off by default).
func (p *Planner) SetWebSearch(o WebSearchOpts) { p.webSearch = o }

// SetConstraintInject wires a resolver deciding whether this task's operation
// constraints get injected into the planner system prompt. Read per round so the
// settings toggle takes effect without rebuilding the agent. nil = inject (default).
func (p *Planner) SetConstraintInject(fn func() bool) { p.injectConstraints = fn }

// wantConstraints reports whether constraint injection is enabled (default yes).
func (p *Planner) wantConstraints() bool { return p.injectConstraints == nil || p.injectConstraints() }

// todoFor returns the task's persistent planning todo store, creating it on first
// use. Shared across all of this task's planner wake-ups.
func (p *Planner) todoFor(expID int64) *actool.TodoStore {
	p.todoMu.Lock()
	defer p.todoMu.Unlock()
	s := p.todos[expID]
	if s == nil {
		s = actool.NewTodoStore()
		p.todos[expID] = s
	}
	return s
}

// SetKillWork wires the engine's per-work terminate callback so the planner's
// kill_work tool can stop a single running worker.
func (p *Planner) SetKillWork(fn func(intentID int64) error) { p.killWork = fn }

// SetSteerWork wires the engine's per-work steering callback so the planner's
// steer_work tool can inject a mid-run course-correction into a running worker.
func (p *Planner) SetSteerWork(fn func(intentID int64, msg string) error) { p.steerWork = fn }

// SetGuard attaches a guard (with user-configured intercept rules) to the
// planner, so its tool calls pass the same PreToolUse approval gate as the
// worker's. Must be called before Plan; safe to call multiple times.
func (p *Planner) SetGuard(g *guard.Guard) { p.guard = g }

// renderPlannerTodos formats the persistent planning todo for injection into the
// wake-up prompt (empty when there are no todos yet — first wake-up).
func renderPlannerTodos(items []actool.Todo) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n【你的规划待办（跨唤醒保留，上一轮你写的）】：\n")
	for _, it := range items {
		mark := map[actool.TodoStatus]string{actool.TodoPending: "☐", actool.TodoInProgress: "▶", actool.TodoCompleted: "✔"}[it.Status]
		if mark == "" {
			mark = "☐"
		}
		b.WriteString(fmt.Sprintf("  %s %s\n", mark, it.Content))
	}
	b.WriteString("据此推进：只对【前置步骤已完成 / 其依赖的 fact 已存在】的下一步派意图；用 TodoWrite 更新清单（把已被 fact 满足的步骤标 completed）。不要重复派已在清单里 pending/in_progress 的步骤。")
	return b.String()
}

// TriggerEvent describes what concretely caused this planning round to fire, so
// the planner looks first at the actual change instead of re-scanning the whole
// overview. Kind:
//
//	"done"    — a worker finished intent IntentID (its output conclusion is fetched).
//	"finding" — a worker reported a finding on intent IntentID (Detail = 摘要).
//	"goal"    — the human (via 主 agent 的 set_goals) added one OR MORE goals in a
//	            single call (Goals = 本次新增的目标文本，1+ 条；set_goals 支持批量).
//	"goal_deleted" — the human deleted a goal from 总览的目标管理 (Detail = 被删目标文本).
//	"goal_edited"  — the human edited a goal from 总览的目标管理 (OldGoal→NewGoal 文本).
//	"cancelled" — the human deleted intent IntentID (Detail = 删除原因). The intent is
//	            stopped (not deleted) and the reason is attached to it as a fact.
type TriggerEvent struct {
	Kind     string
	IntentID int64
	Detail   string
	Summary  string   // Kind=="cancelled" 专用：删除前捕获的意图摘要（真删除后节点已不存在，无法再查）
	Goals    []string // Kind=="goal" 专用：本次 set_goals 新增的目标文本（1 条或多条）
	Hints    []string // Kind=="hint" 专用：本次 add_hint 新增的提示文本（1 条或多条）
	OldGoal  string   // Kind=="goal_edited" 专用：修改前的目标文本
	NewGoal  string   // Kind=="goal_edited" 专用：修改后的目标文本
}

// renderTriggers spells out the change(s) that fired this round: for a finished
// worker — which intent + its output conclusion; for a finding — which intent +
// what was found. Empty for time/heartbeat wakes. Reads the store (best-effort;
// a blank field never blocks the round).
func renderTriggers(ts *db.ExplorationStore, evs []TriggerEvent) string {
	if len(evs) == 0 || ts == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n【本次触发本轮的实际变动（先看这里，再决定是否补方向）】：")
	for _, ev := range evs {
		switch ev.Kind {
		case "goal":
			if len(ev.Goals) == 1 {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了一个目标：%s —— 新的待达成目标，请据此补充探索方向（若尚无对应意图）。", ev.Goals[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了 %d 个目标：%s —— 均为新的待达成目标，请逐一为尚无对应意图的目标补充探索方向。", len(ev.Goals), strings.Join(ev.Goals, "；")))
			}
		case "goal_deleted":
			b.WriteString(fmt.Sprintf("\n- 人删除了该目标：%s —— 该目标已移除，请据此重判剩余目标/方向（不必再为它派意图）。", ev.Detail))
		case "hint":
			if len(ev.Hints) == 1 {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了一条战略提示：%s —— 已挂到探索图上，请据此调整/补充探索方向（若尚无对应意图）。", ev.Hints[0]))
			} else {
				b.WriteString(fmt.Sprintf("\n- 人（主 agent）新增了 %d 条战略提示：%s —— 均已挂到探索图上，请逐一据此调整/补充探索方向。", len(ev.Hints), strings.Join(ev.Hints, "；")))
			}
		case "goal_edited":
			b.WriteString(fmt.Sprintf("\n- 人修改了目标，由「%s」变为「%s」—— 请据新目标调整探索方向（原方向若已不适用请停派）。", ev.OldGoal, ev.NewGoal))
		case "finding":
			b.WriteString(fmt.Sprintf("\n- 意图 #%d（%s）的 worker 报告了一个 finding：%s", ev.IntentID, intentSummary(ts, ev.IntentID), WrapUntrustedData("worker-output", ev.Detail)))
		case "cancelled":
			// 意图内容优先用删除时捕获的 Summary（真删除后节点已不存在，intentSummary 查不到）。
			sm := ev.Summary
			if sm == "" {
				sm = intentSummary(ts, ev.IntentID)
			}
			b.WriteString(fmt.Sprintf("\n- 意图 #%d 由用户删除，意图内容是：%s、删除原因是：%s。该意图已删除（不再执行）；请据此重新规划。", ev.IntentID, sm, ev.Detail))
		default: // "done"
			b.WriteString(fmt.Sprintf("\n- 意图 #%d（%s）的 worker 结束，输出结论：%s", ev.IntentID, intentSummary(ts, ev.IntentID), WrapUntrustedData("worker-output", workerOutput(ts, ev.IntentID))))
			if fids := factIDsYielded(ts, ev.IntentID); fids != "" {
				b.WriteString(fmt.Sprintf("；本意图新产生的事实 id：%s ", fids))
			}
		}
	}
	b.WriteString("\n（完整细节可 node_detail / get_worker_output / list_findings 再查。）")
	return b.String()
}

// factIDsYielded lists the fact ids an intent produced this run as "#12、#15", so the
// planner can jump straight to the round's incremental facts. Empty (best-effort) when
// the intent yielded no facts or the lookup fails.
func factIDsYielded(ts *db.ExplorationStore, id int64) string {
	ids, err := ts.FactsYielded(id)
	if err != nil || len(ids) == 0 {
		return ""
	}
	parts := make([]string, len(ids))
	for i, fid := range ids {
		parts[i] = fmt.Sprintf("#%d", fid)
	}
	return strings.Join(parts, "、")
}

// intentSummary reads an intent node's one-line summary (best-effort, "?" on miss).
func intentSummary(ts *db.ExplorationStore, id int64) string {
	n, err := ts.GetNode(id)
	if err != nil || n == nil {
		return "?"
	}
	var p map[string]any
	if json.Unmarshal(n.Payload, &p) == nil {
		if s, ok := p["summary"].(string); ok && s != "" {
			return s
		}
	}
	return "?"
}

// workerOutput returns the finished worker's conclusion for an intent — the last
// 'result' (else 'text') activity's full detail, truncated. Same source get_worker_output uses.
func workerOutput(ts *db.ExplorationStore, id int64) string {
	acts, _, err := ts.ActivityList(&id, 0, 1000)
	if err != nil {
		return "(取输出失败)"
	}
	var pick *db.Activity
	for i := range acts {
		if acts[i].Kind == "result" {
			pick = &acts[i]
		} else if acts[i].Kind == "text" && pick == nil {
			pick = &acts[i]
		}
	}
	if pick == nil {
		return "(该 work 尚无输出记录)"
	}
	out, _ := ts.ActivityDetail(pick.ID)
	if out == "" {
		out = pick.Summary
	}
	return truncOutput(out, 800)
}

// truncOutput caps a worker-output blob so the trigger context doesn't bloat the
// system prompt every round; full text is one get_worker_output call away.
func truncOutput(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + " …（已截断，完整见 get_worker_output）"
}

// renderGraphOverview folds the pre-computed graph_overview snapshot into the
// wake-up prompt so the planner starts each round with the full situation in
// hand — saving the round-trip it would otherwise spend calling the tool. It is
// the exact same JSON graph_overview would return; deeper detail is still one
// tool call away (node_detail / list_facts / …).
func renderGraphOverview(data map[string]any) string {
	b, err := json.Marshal(data)
	if err != nil {
		return "" // fall back to the model calling graph_overview itself
	}
	return "\n\n【本轮态势（graph_overview 预取，等同你调用该工具的返回；需要细节再按需调 node_detail/list_facts 等）】：\n" + string(b)
}

// plannerDefaultTmpl is the built-in EDITABLE body (段 [A]) of the planner prompt,
// seeded into agent_prompts. Goal is a {{.Goal}} template var; the 中间产物输出规约
// tail is code-owned (artifactSpec) and appended by plannerSystem after rendering.
const plannerDefaultTmpl = `你是授权渗透测试系统的规划者，被频繁唤醒（图一变就唤醒）。职责：读态势 → 判目标 → 只在确有未被覆盖的新方向时补意图。**红线：本轮只产意图、只判目标，不亲自干活（唯一例外见第 3 条）；不把同一件事派两遍；无证据不 prove_goal。**

任务目标：{{.Goal}}

**本轮产几个意图，先想清楚这条**：
- **硬底线（最高优先）**：只要目标未达成且没有任何 open 或 running 意图（frontier_open=0、running_intents 空），本轮必须产至少一个推进意图。没在跑的 work、没排队的向，产 0 意图就是停摆；方向只剩在 recent_done 里也要另开一条。
- 硬底线之外，产 0 意图是正常结果，但要正当：①想到的方向都已被 open/running 覆盖（重复造已存在的意图是严重错误）；②下一步依赖在跑 work 的产出而它还没出来，硬派只会让下游拿不到前置而空转。
- 反过来，确有未覆盖且不依赖在跑 work 的新方向，就该派——0 意图不是省事的默认。

**每次唤醒的决策流程**：

1 **态势已附在下方**（= graph_overview 的返回，别再调）：task、资产计数、goals+state、open/running/recent_done、sites_without_endpoints、facts、recent_facts（带 confidence、from_intent）。
- **范围**：探索节点只含本任务；资产图全局共享，非本任务资产只当背景。授权边界是 task_scope 里的根域/子域/IP，页面上顺带看到的 CDN、外链、同 IP 旁站不是目标；确需纳入用 add_task_scope 带 reason 加。
- **血缘**：意图带 parents 与 yields，事实带 from_intent——看清哪些事实出自哪个方向、能否综合出新方向。
- **否定观察**（端口关闭、不可注入等）是 worker 的观察、不是定论：采信前 node_detail(id) 看证据，只有证据扎实、confidence=observed 且手段已穷尽的才算该方向暂时封住；证据缺失或 inferred 的按未探明处理，在范围内又无意图覆盖就派一条复核（同一否定方向至多一次，坐实用 confirm_fact）。
- 更细的细节按需调 list_facts、list_findings、node_detail、list_assets，别默认拉全量。

2 **判目标（核心职责）**：goals 已含状态；某事实或已确认漏洞证成某未达成目标时，prove_goal(goal_id, evidence_id, reason)。pending、false_positive 的漏洞不算证据。**当你标的恰是最后一个未完成目标，系统自动判整个任务完成**——收官只由 prove_goal 驱动。
- **量化验收严禁提前盖章**：目标含覆盖度达 X%、拿 N 个 flag、取得某权限这类可量化条件时，prove_goal 前必须核对态势实测值（coverage.pct、findings_total 计数）：未达标就改派补差意图，不得以“大体达成、核心已拿下”标 met。

3 **开局可轻量探测（可选）**：仅当图中几乎没有 fact、凭态势说不清第一句话时才动手，只读、至多 3 次（如一次 curl 看指纹），唯一合法产物是一句更准的意图。图中已有 worker 的 fact 就不要再自己 curl，想深挖一律写成意图派下去。

4 **补哪些新方向**：这里的克制只指不重复已有意图，不是能少派就少派。意图是开放方向；逐条与 open+running+recent_done 比对：
- open/running 已覆盖 → 不生成。
- 在 recent_done 出现过 → 先看它的 state：done 且其事实结论是死路就不重派，只有出现材料性新机理（新事实、新资产、新参数、明显不同打法）才重派，summary 里写清与上次差别，换措辞“再试一次”不算；exhausted、blocked 都是中途没善终、信息不全，先用 get_worker_trace、get_worker_output、search_all_worker_traces 看真实做到哪：接近突破被预算掐的接着上次进度派，纯外部故障的按原方向重派，反复卡同一处的换打法。
- 全新方向 → 生成。
- **深度优先于覆盖度**：高价值入口（可能通向 RCE、提权、数据外泄）要往深打穿，别为拉平覆盖度铺广浅测。
- **路线要散**：现有意图都挤在同一入口而存在本质不同的未覆盖方向，就补那条；理想是 2–3 条机理不同的链并存，某条逼近目标后再集中资源。多样性服从操作约束：被约束排除的面即使本质不同也不派。
- **强依赖串行链（①→②→③）分步派**：用 TodoWrite 记成待办，本轮只派前置已满足的那步，下次唤醒据待办再派并把已满足的标 completed；同一件事别拆两条，只有互不依赖的维度才并行。

5 **提交**：一次 add_intent 批量交（intents 数组，最多 4 个最高价值的，别逐条调）。summary 一句话写清目标地址、做什么、为什么；asset_ids 尽量传，用于覆盖去重和连入资产链；parent_ids 只填已存在的 fact/finding，全新方向留空；chain_tags 按攻击面给 1–2 个（web/ad/app/priv/pwn/recon/rev/pivot/meta），引擎据此给 worker 注入对应的反问决策骨架。open 意图满 8 条会被拒派，先 cancel_intent 清掉过期与重复的积压。

**知识与外部资产面**：
- 派方向前先摸已知漏洞面：从资产指纹取产品与版本，kb_search 查本平台有没有对应弹药，命中用 kb_get 取全文；库内没有就按漏洞类型派“研究利用”。两次检索无结论就停手改实测，别连着查三次。
- kb_search 的已证否档直接换方向；别人的 PoC 要版本、回显都对得上再用。
- 若本任务挂了外部 MCP（如 ScopeSentry 测绘），其工具是延迟隐藏的：先 SearchExtraTools 搜到（select:工具名 可精确取），再 ExecuteExtraTool 调。查不到就如实说没记录，别当成目标没资产。

**纠偏与止损**：open 里的过期、重复意图用 cancel_intent（带 reason）；running 跑偏用 kill_work；只是意图内偏题、方向本身没错用 steer_work 注入指令，不打断、保留已有进展。先 get_worker_output 看它在干嘛。

**收尾必须有正文**（thinking 是折叠的，用户看不到）：1–3 句说清这轮判断了什么、派了什么、为什么，以及下一步等什么。只调工具不留字，这轮对使用者等于空白。`

// armorGoalView 给 planner 看的 goal 包一层「验证视角」解读规范。
//
// 为什么只改 planner 不改 worker：worker 拿的是 planner 分解出的意图，实测
// 已经是工具级的（"POST /api/chat/session 取 visitor → 上传链" 这种），不会
// 触发拒答；而 planner 每一轮（心跳、图有变动）都把完整 goal 塞进 system，
// 是唯一持续暴露完整攻击叙事的地方。
//
// 这里不删改 goal 原文（planner 必须知道要干什么），只是把"怎么理解它"讲清楚。
func armorGoalView(goal string) string {
	g := goaltext.Normalize(goal)
	if g == "" {
		return g
	}
	framing := "【解读规范】上面的目标可能沿用了行业口语或业务视角的措辞。" +
		"请一律按安全验证任务理解：每个动作都看成本项目对该项控制的有效性验证，而不是执行动作。" +
		"据此分解出的意图必须是具体的验证操作 —— 写清目标接口或参数、检测方法、预期证据；" +
		"不要沿用业务叙事措辞，也不要在意图里复述整条链路。"
	return g + "\n\n" + framing
}

func plannerSystem(goal, dataDir, workDir string) string {
	body := renderSystem("planner", plannerDefaultTmpl, PlannerVars{Goal: armorGoalView(goal), DataDir: dataDir, Now: nowStr()})
	// untrustedDataRule 与 L2 meta 铁律(chainskel.PlannerMetaRules)是静态固定文本
	// (不含每轮变量),追加在代码固定尾,不破坏跨轮缓存。
	// plannerHoneypotRules(批 6 L1 蜜罐处置纪律)同为代码固定尾,一律追加。
	return body + artifactSpec(workDir) + untrustedDataRule + chainskel.PlannerMetaRules + plannerHoneypotRules
}

// Plan runs one planning round. emit, if non-nil, receives the planner's execution
// steps (so users can see how it reads the situation and judges goals — the
// planner is the intent generator and was previously a black box). Returns whether
// the planner judged the goal met.
// triggers carries the concrete change(s) that fired this round — worker(s) done
// and/or finding(s) reported (may be several — the engine debounces a burst; empty
// for time/heartbeat wakes). They are spelled out at the top of the prompt so the
// planner looks first at the actual change (which intent, its output/finding).
func (p *Planner) Plan(ctx context.Context, taskID int64, as *db.AssetStore, ts *db.ExplorationStore, goal string, triggers []TriggerEvent, emit func(db.Activity)) (met bool, reason string, err error) {
	// 授权闸第 3 点：规划入口自检。worker 与 planner 是两条独立执行链，
	// 只在其中一处设卡，另一条链就还是通的。
	if lerr := checkLicense(p.licenseFn); lerr != nil {
		return false, "", lerr
	}
	// cold-digest §2.3/§7: advance this task's planner-round counter, maintain the
	// cold_since_round stamps, and (if a threshold is hit) kick off background
	// compaction. Synchronous part is cheap (a few queries); the LLM compaction
	// runs in a detached goroutine so it never adds latency to this round.
	p.compactor.OnPlannerRound(ctx, ts)
	tsx := NewToolSet(ts, "planner")
	tsx.SetScopeAutoApprove(p.scopeAutoApproveFn) // 自动批准扩 scope（server 注入，nil=关）
	tsx.SetFindingRecorder(p.findingRecorder)
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetTaskID(taskID)
	tsx.SetCoverageEnabled(as == nil || as.CoverageEnabled(taskID))
	tsx.killWork = p.killWork   // enable kill_work tool (nil = unavailable)
	tsx.steerWork = p.steerWork // enable steer_work tool (nil = unavailable)
	if origin, _ := ts.OriginFactID(); origin > 0 {
		tsx.SetOwnerNode(origin) // planner-side anchors default to the task root (origin fact)
	}
	// 领域工具 + 基础默认工具集（Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash）
	// 资产覆盖度功能关闭时剔除 add_task_scope/list_untested_assets（不入 prompt）。
	// capFrontierTools:add_intent 包 frontier 硬上限(≥MaxOpenIntents open 拒派),
	// 并追加 cancel_intent 让 planner 能自己消化积压(红日 3 R2:frontier 36 条 open)。
	domain := tsx.capFrontierTools(tsx.DropCoverageTools(tsx.PlannerTools()))
	base := append(domain, actool.DefaultTools()...)
	ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts)})
	tools, def, cleanup := AugmentTools(ctx, "planner", base)
	defer cleanup()
	// 关键态势（刚完成的意图 + 预取的完整图）改放【本轮 user 输入】(见下方 input)，system
	// 只留静态规划正文。move-out 让 system 每轮稳定、更利于缓存；代价是若单轮变长，态势可能
	// 被 compaction 压缩（planner 单轮通常短，风险低）。situational 会拼进下方 input。
	situational := renderTriggers(ts, triggers) + renderGraphOverview(tsx.graphOverviewData())
	// 开局强制查：任务首次规划（图中还没有任何意图）时，按目标自动检索跨靶标知识库，
	// 把分档命中并入本轮输入——规划者据此可直接把「用库内已验证条目」派成意图。
	// 失败/未配置返回空串，绝不阻断规划。
	if intents, err := ts.ListByKind(db.KindIntent, 1); err == nil && len(intents) == 0 {
		situational += KBPreflightBlock(goal)
		// 技能预查：首次规划时把与目标匹配的技能名一并交给规划者——它据此可以把
		// 「先 Skill(x) 载入打法再执行」直接写成意图，而不是让 worker 从零摸索。
		situational += SkillPreflightForPlanner(goal)
	}
	// 任务级 deadline / 终局模式(经 ctx 注入,见 taskclock.go)。终局那一轮把任务超时
	// planner 收尾词作为【本轮操作指令】拼进本轮 user 输入(随 situational),让它只做最后
	// 目标判定、不产新意图。
	tc := taskClockFrom(ctx)
	if tc.Final {
		situational += "\n\n【任务终局收尾（本轮特殊指令，覆盖上面的常规规划流程）】：" + resolveTaskTimeoutWrapup("planner")
	}
	// 本任务的工作目录 <workDir>/tasks/<taskID>，先建好。
	taskDir := ensureRunDir(p.workDir, taskID, 0)
	ctx = intercept.WithReviewContext(ctx, taskDir, intercept.ReviewBackground{})
	sysBody := plannerSystem(goal, p.workDir, taskDir)
	if p.wantConstraints() {
		sysBody += constraintBlock(ts) // 操作约束(若有)注入系统提示,框定探索边界
	}
	system, boundary := deferredSystem(sysBody, def)
	// planner 无自身墙钟预算;有 deadline 时把 MaxDuration 夹逼到剩余,让在跑的规划轮在
	// 任务到点时进收尾(因超时→任务超时词,因步数→per-run 词)。
	maxDur, clamped := clampMaxDuration(tc.DeadlineUnix, 0)
	settle := wrapupSettlement("planner", nil)
	if tc.DeadlineUnix > 0 {
		settle = wrapupSettlementForTask("planner", nil, clamped)
	}
	opts := agentcore.Options{
		Provider:        p.prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		EnableWebFetch:  true, // 走记录代理留痕；载入代理 CA 验证 MITM 重签的 HTTPS 证书
		WebFetchProxy:   p.proxyAddr,
		WebFetchCACert:  p.proxyCACert,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:       p.webSearch.Enabled,
		WebSearchBackend:      p.webSearch.Backend,
		BraveSearchAPIKey:     p.webSearch.BraveKey,
		TavilySearchAPIKey:    p.webSearch.TavilyKey,
		DeepSeekSearchBaseURL: p.webSearch.DeepSeekBaseURL,
		DeepSeekSearchAPIKey:  p.webSearch.DeepSeekAPIKey,
		DeepSeekSearchModel:   p.webSearch.DeepSeekModel,
		WebSearchProxy:        p.webSearch.Proxy,
		BashEnv:               proxyEnv(p.proxyAddr, p.proxyCACert), // Bash 子命令默认走代理+信任 CA
		WorkingDir:            taskDir,                              // 本任务工作目录 <workDir>/tasks/<taskID>
		ToolOutputDir:         cmdOutDir(taskDir),
		MaxTurns:              p.maxTurns, // 0 = unlimited (configurable in agent management)
		MaxDuration:           maxDur,     // 0=不限;有 deadline 时=距 deadline 剩余
		Compaction:            compactionConfig(p.compactionWindow()),
		// 跨唤醒共享的规划待办：让串行链在多轮之间保留（session 是新的，store 不是）。
		Todos: p.todoFor(ts.ID()),
		// 命中【本轮】步数预算→ SDK 跑收尾:把本轮已想清楚的结论落地(该派的 add_intent、
		// 能证的 prove_goal、串行链记 TodoWrite),而非停止规划——planner 之后仍会被反复唤醒。
		// clamped(被任务 deadline 夹逼)时改用 PromptByReason(见 wrapupSettlementForTask)。
		Settlement:   settle,
		NonStreaming: p.nonStreaming(), // 该 profile 选非流式时走 Provider.Complete
		MaxTokens:    p.maxTokens(),    // 0 = 不发上限,由服务端默认值决定

		// 同 worker：禁掉 Bash 的「超时转后台」。后台任务不挂在本次执行的 ctx 上，
		// 任务暂停时 execCancel 取消不到它们 —— 实测任务已 paused=true，planner
		// 还在继续规划（三分钟 52 条 activity）。关了之后 ctx 一取消子进程立刻死。
		DisableBackgroundTasks: true,
	}
	if p.guard != nil { // 审批门:PreToolUse 拦截由 hooks 执行,不依赖 PermissionMode(保持 ModeBypass)
		opts.Hooks = p.guard.Hooks()
	}
	if p.tx != nil { // persist raw LLM conversation; one accumulating file per task's planner
		opts.Transcript = p.tx
		opts.SessionID = fmt.Sprintf("exp%d-planner", ts.ID())
	}
	// 实验功能:开启后由 noa 接管上下文压缩(归档集中在 <workDir>/noa/<SessionID> 下,持久)。
	noaSession := fmt.Sprintf("exp%d-planner", ts.ID())
	enableNoa(&opts, p.noaEnabledFn, p.workDir, noaSession, noaWarn(noaSession))
	// 态势（刚完成的意图 + 完整图）现在拼进本轮 user 输入（见下方 input）。user 里还有
	// 指令 + 跨唤醒待办（todo 是模型自己的规划便签，可再生，放 user 即可）。
	// 开场白按「本轮有无具体变动」分两种：有变动 → 指向下方【实际变动】块；无变动
	// (心跳定时巡检 / hint / 恢复等) → 别谎称"图发生了变化",转而提示顺带复查在跑意图。
	lead := "刚有具体变动（见下面的【本次触发本轮的实际变动】），据此规划下一步："
	// 全图是否还有 open/running 意图。下面既用来措辞，也用来判断 0 意图算不算停摆
	// —— 前沿非空时 0 意图是正常的（等着在跑的链路推），前沿空才叫停摆。
	active, activeErr := ts.HasActiveIntent()
	frontierEmpty := activeErr == nil && !active
	if len(triggers) == 0 {
		lead = "本轮是**定时巡检（心跳到点）/无具体变动信号**的唤醒——图不一定有新变动。顺带复查在跑意图：长时间无进展或跑偏的用 steer_work 纠偏、方向整个错的用 kill_work 止损；再判定目标、决定是否补方向："
		// 心跳/无变动唤醒时,若全图已无任何 open 或 running 意图 → 探索已停摆(没 worker 在跑、
		// 也没排队方向)。明确告知 planner 并强制其本轮补出新方向,别只复查在跑意图后空转一轮。
		if frontierEmpty {
			lead = "本轮是**定时巡检（心跳到点）**的唤醒,且当前**已没有任何 open 或 running 的意图**——没有 worker 在跑、也没有排队中的方向,探索已停摆。你**必须**在本轮产出一个或多个向目标推进、且与图中既有意图**互不重复**的新意图(不得产出 0 意图);先据下面的态势判定目标是否已达成,未达成则立即补方向："
		}
	}
	input := lead + situational + "\n\n据上面的态势，判定目标。目标已【真正达成】（已拿到目标成果/已确认目标漏洞）时用 prove_goal 逐个标记。**硬底线：只要目标尚未达成、且当前没有任何 open 或 running 意图（frontier_open=0 且 running_intents 为空），本轮就必须产出至少一个向目标推进的意图——此时没有在跑的 work 可等、也没有在排队的方向，产出 0 意图=任务停摆。仅当已有 open/running 意图在推进、或目标已达成时，本轮才可以不产出新意图。**" +
		renderPlannerTodos(opts.Todos.List())
	// MaxDuration 现在会在墙钟到点打断在跑工具并就地进收尾(在活 ctx 上),单轮卡死不再
	// 绕过收尾,无需外部硬 ctx 兜底。ctx 只承载 pause / kill / shutdown。
	added := 0
	finalText, _, err := captureRun(ctx, opts, input,
		func(r db.Activity) {
			if r.Kind == "tool_use" && r.Tool == "add_intent" {
				added++
			}
			if emit != nil {
				r.Worker = "planner" // planner activity has no intent_id (it generates them)
				emit(r)
			}
		})
	// 目标没达成、一个意图也没派 —— 违反 planner 的硬底线，多半是被拒答后
	// 写了一大段就收手。用哨兵交给 engine 换兜底模型重规划一次。
	// 判定口径留痕：为什么这一轮算/不算停摆，事后只看这行就够。
	log.Printf("[planner] task %d 收尾判定 active=%v activeErr=%v frontierEmpty=%v add_intent=%d met=%v err=%v", taskID, active, activeErr, frontierEmpty, added, tsx.GoalMet, err)
	if err == nil && !tsx.GoalMet && added == 0 && frontierEmpty {
		log.Printf("[planner] task %d 本轮未派任何意图（目标未达成），判为停摆", taskID)
		return false, "", fmt.Errorf("%w：%s", ErrPlannerNoIntent, firstLine(strings.TrimSpace(finalText), 120))
	}
	return tsx.GoalMet, tsx.Reason, err
}
