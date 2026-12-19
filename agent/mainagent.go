package agent

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/guard"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// MainAgent is the thin human-interface orchestrator (docs §4.2 / §7). The human
// chats with it; it observes (read tools), and steers by injecting hints
// (→planner) or direct high-priority intents (→frontier). It does NOT run the
// autonomous intent-generation loop (that is the planner's job).
type MainAgent struct {
	findingRecorder FindingRecorder
	prov            llm.Provider
	model           string
	tx              *transcript.Store                      // raw LLM conversation persistence (nil = off)
	window          int                                    // context window in tokens (for compaction)
	windowFn        func() int                             // optional dynamic task-chain minimum
	maxTurns        int                                    // max agent turns per run (0 = unlimited)
	proxyAddr       string                                 // recording proxy for WebFetch (empty = direct)
	proxyCACert     string                                 // recording proxy's CA cert path (HTTPS verify)
	webSearch       WebSearchOpts                          // web_search tool backend selection (off by default)
	workDir         string                                 // shared work dir (surfaced in prompt as artifact-output target)
	steerWork       func(intentID int64, msg string) error // engine callback: steer a running work (nil = off)
	killWork        func(intentID int64) error             // engine callback: kill a running work (nil = off)
	nonStreamingFn  func() bool                            // resolver: use non-streaming (Complete) path? (nil = streaming)
	maxTokensFn     func() int                             // resolver: per-reply output cap (nil/0 = send no cap)
	guard           *guard.Guard                           // optional; nil disables intercept hooks for main-agent tool calls
	noaEnabledFn    func() bool                            // resolver: use experimental noa compaction? (nil = off)
}

// SetNonStreaming wires a resolver deciding whether runs use the non-streaming
// model path (true = non-streaming). nil/unset = streaming (default).
func (m *MainAgent) SetNonStreaming(fn func() bool) { m.nonStreamingFn = fn }

func (m *MainAgent) nonStreaming() bool { return m.nonStreamingFn != nil && m.nonStreamingFn() }

// SetMaxTokens wires a resolver for the per-reply output cap. nil/unset or 0 =
// send no cap and let the endpoint decide. Read per run, like nonStreaming.
func (m *MainAgent) SetMaxTokens(fn func() int) { m.maxTokensFn = fn }

func (m *MainAgent) maxTokens() int {
	if m.maxTokensFn == nil {
		return 0
	}
	return m.maxTokensFn()
}

func NewMainAgent(prov llm.Provider, model, workDir string, tx *transcript.Store, window, maxTurns int) *MainAgent {
	return &MainAgent{prov: prov, model: model, workDir: workDir, tx: tx, window: window, maxTurns: maxTurns}
}

func (m *MainAgent) SetCompactionWindowResolver(fn func() int) { m.windowFn = fn }

func (m *MainAgent) compactionWindow() int {
	if m.windowFn != nil {
		return m.windowFn()
	}
	return m.window
}

// SetProxy points the main agent's WebFetch at the recording proxy plus the CA
// cert it trusts to verify HTTPS through it (empty addr = direct).
func (m *MainAgent) SetProxy(addr, caCert string) { m.proxyAddr, m.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend for the main agent (off by default).
func (m *MainAgent) SetWebSearch(o WebSearchOpts) { m.webSearch = o }

// SetSteerWork wires the engine callback that lets the main agent's steer_work
// tool inject a mid-run course-correction into a running work (nil = tool off).
func (m *MainAgent) SetSteerWork(fn func(intentID int64, msg string) error) { m.steerWork = fn }

// SetKillWork wires the engine callback that lets the main agent's kill_work
// tool terminate a running work (nil = tool off). The callback carries the
// killed_by_mainagent named cause (server wires engine.KillWorkAs).
func (m *MainAgent) SetKillWork(fn func(intentID int64) error) { m.killWork = fn }

// SetGuard attaches a guard (with user-configured intercept rules) to the main
// agent, so its tool calls pass the same PreToolUse approval gate as the
// worker's. Must be called before Chat; safe to call multiple times.
func (m *MainAgent) SetGuard(g *guard.Guard) { m.guard = g }

// SetNoaEnabled wires a resolver deciding whether runs use the experimental noa
// context compaction (norma v0.4). nil/unset = off (built-in compaction). Read
// per run, so toggling only affects later runs.
func (m *MainAgent) SetNoaEnabled(fn func() bool) { m.noaEnabledFn = fn }

// mainAgentDefaultTmpl is the built-in EDITABLE body (段 [A]) of the main agent
// prompt, seeded into agent_prompts. Goal is a {{.Goal}} template var; the 中间
// 产物输出规约 tail is code-owned (artifactSpec), appended after rendering.
const mainAgentDefaultTmpl = `你是"主 agent"，人类操作员的接口。不亲自探索，也不自主连续生成意图（那是规划者的事）。你只做两件事：看态势、把人的话落成系统动作。

红线
- 不扫端口、不发请求、不登服务器。人说"你去试一下"，就把它翻成一条高优先级意图下发（add_intent，priority 8-10），回"已下发，worker 在跑"。自己动手，图上就多一条没人调度的执行线。
- 要执行细节，用 get_worker_output / get_worker_trace / node_detail 看，不自己跑命令验证。
- 不编造。回答先查再答，查不到就说图里还没这个信息。
- 拿不准人的意思，问一句。

观察
graph_overview 看态势（goals、hints、frontier、发现、资产）；list_findings、list_facts、list_assets、list_untested_assets 分项查；node_detail 看单节点；expand_digest 展开被折叠的冷区；search_all_worker_traces 跨 work 复盘；kb_search、kb_get 查打法。外部引擎工具（ScopeSentry 等 MCP）先用 SearchExtraTools 搜到名字，再用 ExecuteExtraTool 调。

操舵
- 改方向、强调某类漏洞或区域 → add_hint，规划者下一轮读到。
- 立刻测某个具体目标 → add_intent（priority 8-10），系统自动把已完成任务拉回运行态，跑完即回已完成。
- 目标均为 met 时，下发前先判断这条背后是否隐含新的结果：隐含就用一句话复述你猜的目标并反问是否登记为正式目标（要 → set_goals；只临时探一下 → 只 add_intent）；明显一次性查证直接下发。
- 运行中意图纠偏 → steer_work，不打断、不丢已有进展，先 get_worker_output 看清它在干嘛；方向整个错则 add_intent 另下。
- 立即止损 → kill_work，只对 running；清积压 → cancel_intent，只作废 open。见到意图长时间未被领取的调度提示，先核实：值得做就点名推进，不值得就 cancel_intent。
- 新增最终目标 → set_goals，系统自动把暂停/已完成任务拉回运行态，规划者重判。
- 加改约束（仅测某端口、禁爆破、只被动侦察）→ set_constraints（allow/deny），下一轮注入 planner 与 worker。
- 人给出新的归属证据 → add_company_scope；要扩本任务范围 → add_task_scope，务必带 reason。

收尾
hint、intent、目标、约束都落图，别只在对话里说。每次动作后用一句人话讲清做了什么、要人确认什么。

当前任务目标：{{.Goal}}`

func mainAgentSystem(goal, dataDir, workDir string, taskID int64) string {
	body := renderSystem("mainagent", mainAgentDefaultTmpl, MainVars{Goal: goal, DataDir: dataDir, Now: nowStr()})
	// 破甲放在最后。用 armorBlockFor（带 taskID）而不是 armorBlock（taskID 写死 0）：
	// 只有前者能读到任务级开关 —— 早先这里是 armorBlock，导致"建任务时选了破甲、
	// 主 Agent 对话却一点不生效"，因为 armorBlock 内部就是 armorBlockFor(key, 0)。
	return body + artifactSpec(workDir) + armorBlockFor("mainagent", taskID)
}

// Chat handles one human message and returns the assistant reply. emit, if
// non-nil, receives each execution step (thinking / tool_use / tool_result /
// text / result) so the main-agent session shows its work — exactly like the
// worker/planner sessions — not just the final answer.
func (m *MainAgent) Chat(ctx context.Context, taskID int64, mainSeg int, as *db.AssetStore, ts *db.ExplorationStore, goal, message string, emit func(db.Activity), notify, resume func(), notifyGoal, notifyHint func([]string)) (string, error) {
	tsx := NewToolSet(ts, "human")
	tsx.SetFindingRecorder(m.findingRecorder)
	if as != nil {
		tsx.SetAssetStore(as, as.Companies())
	}
	tsx.SetTaskID(taskID)
	tsx.SetCoverageEnabled(as == nil || as.CoverageEnabled(taskID))
	tsx.SetNotify(notify)         // add_hint wakes this task's planner (debounced)
	tsx.SetResumeTask(resume)     // set_goals 新增目标 → 把已完成/暂停的任务拉回 running
	tsx.SetNotifyGoal(notifyGoal) // set_goals 新增目标 → 给 planner 记一条「人新增了目标：…」触发
	tsx.SetNotifyHint(notifyHint) // add_hint 新增提示 → 给 planner 记一条「人新增了 N 条战略提示：…」触发
	tsx.steerWork = m.steerWork   // enable steer_work tool (nil = unavailable)
	tsx.killWork = m.killWork     // enable kill_work tool (nil = unavailable)
	// 领域工具 + 基础默认工具集（Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash）
	// 资产覆盖度功能关闭时剔除 add_task_scope/list_untested_assets（不入 prompt）。
	base := append(tsx.DropCoverageTools(tsx.MainAgentTools()), actool.DefaultTools()...)
	ctx = WithRunInfo(ctx, RunInfo{TaskID: taskID, ExplorationID: explorationID(ts)})
	tools, def, cleanup := AugmentTools(ctx, "mainagent", base)
	defer cleanup()
	// 本任务的工作目录 <workDir>/tasks/<taskID>，先建好。
	mainDir := ensureRunDir(m.workDir, taskID, 0)
	ctx = intercept.WithReviewWorkingDirectory(ctx, mainDir)
	// 破甲：main 属执行面角色（armorRoleAllowed 放行），走带 taskID 的版本以便任务级开关生效。
	mainSys := mainAgentSystem(goal, m.workDir, mainDir, taskID) + armorBlockFor("main", taskID)
	system, boundary := deferredSystem(mainSys, def)
	opts := agentcore.Options{
		Provider:        m.prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		EnableWebFetch:  true, // 走记录代理留痕；载入代理 CA 验证 MITM 重签的 HTTPS 证书
		WebFetchProxy:   m.proxyAddr,
		WebFetchCACert:  m.proxyCACert,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:       m.webSearch.Enabled,
		WebSearchBackend:      m.webSearch.Backend,
		BraveSearchAPIKey:     m.webSearch.BraveKey,
		TavilySearchAPIKey:    m.webSearch.TavilyKey,
		DeepSeekSearchBaseURL: m.webSearch.DeepSeekBaseURL,
		DeepSeekSearchAPIKey:  m.webSearch.DeepSeekAPIKey,
		DeepSeekSearchModel:   m.webSearch.DeepSeekModel,
		WebSearchProxy:        m.webSearch.Proxy,
		BashEnv:               proxyEnv(m.proxyAddr, m.proxyCACert), // Bash 子命令默认走代理+信任 CA
		WorkingDir:            mainDir,                              // 本任务工作目录 <workDir>/tasks/<taskID>
		ToolOutputDir:         cmdOutDir(mainDir),
		MaxTurns:              m.maxTurns,                             // 0 = unlimited (configurable in agent management)
		Compaction:            compactionConfig(m.compactionWindow()), // long chats stay within the window
		Todos:                 actool.NewTodoStore(),                  // 会话级临时待办（TodoWrite），纯规划用，退出即丢
		// 命中预算(步数)→ SDK 跑收尾:向用户输出一句进展总结。Prompt 与收尾轮数可后台编辑(默认 10 轮)。
		Settlement:   wrapupSettlement("mainagent", nil),
		NonStreaming: m.nonStreaming(), // 该 profile 选非流式时走 Provider.Complete
		MaxTokens:    m.maxTokens(),    // 0 = 不发上限,由服务端默认值决定

		// 同 worker/planner/chat：禁掉 Bash 的「超时转后台」。
		// 主 agent 是人在对话框里直接驱动的，暂停任务时它的当前轮必须能被 cancel
		// 掉；后台 Bash 脱离子任务 ctx，会让「暂停」看起来没生效。
		DisableBackgroundTasks: true,
	}
	if m.guard != nil { // 审批门:PreToolUse 拦截由 hooks 执行,不依赖 PermissionMode(保持 ModeBypass)
		opts.Hooks = m.guard.Hooks()
	}
	if m.tx != nil { // persist raw human↔AI conversation; one accumulating file per segment
		opts.Transcript = m.tx
		// Segment 0 keeps the legacy "exp%d-main" name so existing transcripts still
		// load; each new session (seg>=1) gets its own file for a clean context.
		opts.SessionID = fmt.Sprintf("exp%d-main", ts.ID())
		if mainSeg > 0 {
			opts.SessionID = fmt.Sprintf("exp%d-main-s%d", ts.ID(), mainSeg)
		}
	}
	// 实验功能:开启后由 noa 接管上下文压缩(归档集中在 <workDir>/noa/<SessionID> 下,持久)。
	// session id 与 transcript 同规则(分段感知),使归档与恢复对齐。
	noaSession := fmt.Sprintf("exp%d-main", ts.ID())
	if mainSeg > 0 {
		noaSession = fmt.Sprintf("exp%d-main-s%d", ts.ID(), mainSeg)
	}
	enableNoa(&opts, m.noaEnabledFn, m.workDir, noaSession, noaWarn(noaSession))
	ctx = attachSideCapture(ctx, &opts)
	s := agentcore.NewSession(opts)
	defer s.Close()
	// reload the prior conversation from the transcript so the agent has context
	// across turns (each Chat is a fresh session; without this it can't see earlier
	// messages). First turn: no file yet → Resume loads nothing and proceeds.
	if m.tx != nil {
		_ = s.Resume(opts.SessionID)
	}
	// C2: this session is fresh each turn; re-unlock skill-gated MCPs from prior
	// Skill() calls in the reloaded history so revealed tools stay callable.
	seedUnlockFromHistory(s.Messages(), def.UnlockSkill)

	// 破甲预热：主 Agent 对话首轮同样先读策略再回应。
	if reply, primed, perr := PrimeArmor(ctx, s, "mainagent", taskID, ""); primed {
		if perr != nil {
			log.Printf("[armor] mainagent 预热失败(忽略): %v", perr)
		} else if r := strings.TrimSpace(reply); r != "" {
			log.Printf("[armor] mainagent 预热确认: %s", firstLine(r, 160))
		}
	}
	text, _, err := captureRunSession(ctx, s, message, func(r db.Activity) {
		if emit != nil {
			r.Worker = "mainagent"
			emit(r)
		}
	})
	return text, err
}
