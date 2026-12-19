package agent

import (
	"log"
	"strings"
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/guard"
	"github.com/Autumn-27/artex/intercept"
	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"
)

// ChatAgent is the generic, task-independent conversational runner behind the chat
// page. It generalizes MainAgent.Chat: any agent (built-in OR a custom one, by
// key) can be chatted with, multi-turn history resumed from the transcript. It is
// a PURE ASSISTANT — base tools are the SDK DefaultTools (Bash/Read/Write/Edit/
// LS/Glob/Grep) plus whatever skills/MCP the key is made visible; NO pentest
// graph/task context is injected (that stays exclusive to MainAgent).
type ChatAgent struct {
	prov           llm.Provider
	model          string
	workDir        string
	tx             *transcript.Store
	window         int
	proxyAddr      string
	proxyCACert    string
	webSearch      WebSearchOpts
	guard          *guard.Guard // optional; nil disables intercept hooks for chat
	nonStreamingFn func() bool  // resolver: use non-streaming (Complete) path? (nil = streaming)
	maxTokensFn    func() int   // resolver: per-reply output cap (nil/0 = send no cap)
	noaEnabledFn   func() bool  // resolver: use experimental noa compaction? (nil = off)
}

func NewChatAgent(prov llm.Provider, model, workDir string, tx *transcript.Store, window int) *ChatAgent {
	return &ChatAgent{prov: prov, model: model, workDir: workDir, tx: tx, window: window}
}

// SetNonStreaming wires a resolver deciding whether chat runs use the
// non-streaming model path (true = non-streaming). nil/unset = streaming.
func (c *ChatAgent) SetNonStreaming(fn func() bool) { c.nonStreamingFn = fn }

func (c *ChatAgent) nonStreaming() bool { return c.nonStreamingFn != nil && c.nonStreamingFn() }

// SetMaxTokens wires a resolver for the per-reply output cap. nil/unset or 0 =
// send no cap and let the endpoint decide. Read per run, like nonStreaming.
func (c *ChatAgent) SetMaxTokens(fn func() int) { c.maxTokensFn = fn }

func (c *ChatAgent) maxTokens() int {
	if c.maxTokensFn == nil {
		return 0
	}
	return c.maxTokensFn()
}

// SetProxy points the chat agent's WebFetch/Bash at the recording proxy plus the
// CA cert it trusts (empty addr = direct). Kept for parity with the other agents.
func (c *ChatAgent) SetProxy(addr, caCert string) { c.proxyAddr, c.proxyCACert = addr, caCert }

// SetWebSearch selects the web_search backend for the chat agent (off by default).
func (c *ChatAgent) SetWebSearch(o WebSearchOpts) { c.webSearch = o }

// SetGuard attaches a guard (with user-configured intercept rules) to this chat
// agent. Must be called before Chat; safe to call multiple times.
func (c *ChatAgent) SetGuard(g *guard.Guard) { c.guard = g }

// SetNoaEnabled wires a resolver deciding whether chat runs use the experimental
// noa context compaction (norma v0.4). nil/unset = off (built-in compaction).
// Read per run, like nonStreaming: toggling affects only later runs.
func (c *ChatAgent) SetNoaEnabled(fn func() bool) { c.noaEnabledFn = fn }

// chatWorkDirSpec returns a working-directory notice appended to every chat
// agent's system prompt. Mirrors artifactSpec but without pentest-specific
// wording ("payload", "抓响应体") that would be odd in a general assistant.
func chatWorkDirSpec(workDir string) string {
	return "\n\n**文件输出规约**：需要写文件时，一律写到工作目录 " + workDir + "（这是默认 CWD，相对路径即落在这里，也可用该绝对路径）——不要写 /tmp 或其他绝对路径。"
}

// pentestSessionRules 是独立渗透 agent 的代码固定会话/隧道指引。该 agent 现在
// 绑定了 register_session/session_*/tunnel_* 工具，但它的提示词是早先版本、从没
// 提过会话；不加这段模型会继续用 Bash 手搓协议（任务 588 的教训）。
const pentestSessionRules = "\n\n**【会话与隧道】**：拿到 shell 先 register_session 登记（形态/URL/口令或密钥）；" +
	"跨回合或别的 agent 留下的会话，先 list_sessions 拿 session_id，再 session_exec/session_read/session_write/session_recon；" +
	"要出内网先 tunnel_probe 实测，再 tunnel_deploy（chisel/suo5），不要用 Bash 起裸隧道；" +
	"safe_mode 目标 shell 被禁时改用 session_eval 跑 PHP 代码。"

// chatSystemFor 带任务维度：用于把任务级破甲开关传下去。
func chatSystemFor(agentKey, dataDir, workDir string, taskID int64) string {
	// armorBlock(破甲模式)：自定义执行类 agent（渗透测试 / 破甲助手 等）由操作员在
	// 【系统 → Agent】逐个打开开关后注入；规划/主控类角色由 server 侧 resolver 拒绝，
	// 这里只按 key 取值，空串即不注入。
	body := renderSystem(agentKey, DefaultAssistantPrompt, chatVars{DataDir: dataDir, Now: nowStr()})
	if agentKey == "pentest" {
		body += pentestSessionRules
	}
	return body + chatWorkDirSpec(workDir) + armorBlockFor(agentKey, taskID)
}

// chatVars carries the runtime variables a custom agent's prompt may reference.
// DataDir (server data root) + Now (server wall-clock, refreshed each turn) are the
// universal ones; any other {{.X}} fails to render and falls back to
// DefaultAssistantPrompt.
type chatVars struct{ DataDir, Now string }

// Chat runs ONE turn of a conversation with the agent identified by agentKey,
// resuming prior history keyed by sessionID. maxTurns is the per-turn agent step
// budget (0 = unlimited). maxDuration is the wall-clock run budget per turn
// (0 = unlimited); the timer resets each time Chat is called, so a new user
// message always starts a fresh countdown. webSearch gates network search for
// THIS agent (the global backend/key still come from the chat agent's config,
// but each agent decides on/off). emit receives each execution step (thinking /
// tool_use / tool_result / text / result), tagged with the agent key as the
// worker lane.
func (c *ChatAgent) Chat(ctx context.Context, agentKey, sessionID, message string, maxTurns int, maxDuration time.Duration, webSearch bool, emit func(db.Activity)) (string, error) {
	return c.chat(ctx, agentKey, sessionID, message, maxTurns, maxDuration, webSearch, emit, nil)
}

// ChatInTask 与 Chat 相同，但把这次会话挂到某个任务上（TaskBinding）。
//
// 为什么需要：触发式专家（on_finding / on_tool_call / 目标 / 超时 / 任务创建触发）是
// 为**某个任务**被唤醒的——它必须能把结论写回那个任务的探索图（record_fact /
// insert_assets / report_finding / add_task_scope …）。而这些落库工具都绑在 per-task
// ToolSet 上，走普通 Chat 时工具表只会注入「服务器级注册表」的空副本，所有落库工具一律
// 回「需要任务上下文」——专家的产出就此丢失（实测：漏洞利用专家只能把结论写在对话里）。
func (c *ChatAgent) ChatInTask(ctx context.Context, agentKey, sessionID, message string, maxTurns int, maxDuration time.Duration, webSearch bool, emit func(db.Activity), tb *TaskBinding) (string, error) {
	return c.chat(ctx, agentKey, sessionID, message, maxTurns, maxDuration, webSearch, emit, tb)
}

func (c *ChatAgent) chat(ctx context.Context, agentKey, sessionID, message string, maxTurns int, maxDuration time.Duration, webSearch bool, emit func(db.Activity), tb *TaskBinding) (string, error) {
	// gate the global web-search opts by this agent's own flag.
	ws := c.webSearch
	if !webSearch {
		ws.Enabled = false
	}

	// Per-session working directory: <workDir>/sessions/<sessionID>/
	// Isolates file writes across conversations, mirroring how workers use i<intentID>/.
	sessionWorkDir := filepath.Join(c.workDir, "sessions", sessionID)
	_ = os.MkdirAll(sessionWorkDir, 0o755)
	ctx = intercept.WithReviewWorkingDirectory(ctx, sessionWorkDir)

	// Pure assistant: DefaultTools as the base; AugmentTools layers in the key's
	// visible skills/MCP and lets the DB tools table filter/override. DefaultTools
	// have no tools-table rows, so they always pass through.
	// 任务绑定的会话把 per-task 领域工具放在最前（见 chatTaskTools 的注释）。
	base := append(chatTaskTools(agentKey, tb), actool.DefaultTools()...)
	ctx = WithRunInfo(ctx, runInfoFor(sessionID, tb))
	tools, def, cleanup := AugmentTools(ctx, agentKey, base)
	defer cleanup()

	// 任务触发的专家运行：系统提示里明说结论要落库。只把工具放出来还不够——模型有
	// 自己的"这是聊天"惯性，实测（工具不可用之前）它会把结论全写进回复正文里。
	var bindTaskID int64
	if tb != nil {
		bindTaskID = tb.TaskID
	}
	sysBody := chatSystemFor(agentKey, c.workDir, sessionWorkDir, bindTaskID)
	if tb != nil && tb.Store != nil {
		sysBody += taskBindingNote(tb.TaskID)
	}
	system, boundary := deferredSystem(sysBody, def)
	opts := agentcore.Options{
		Provider:        c.prov,
		SystemPrompt:    system,
		DynamicBoundary: boundary,
		Tools:           tools,
		DeferredTools:   def.Deferred,
		UnlockSet:       def.Unlock,
		PermissionMode:  permission.ModeBypass,
		EnableWebFetch:  true, // 走记录代理留痕；载入代理 CA 验证 MITM 重签的 HTTPS 证书
		WebFetchProxy:   c.proxyAddr,
		WebFetchCACert:  c.proxyCACert,
		// 联网搜索(可选)。ddgs 无需 key；brave-free 需 BraveKey；tavily 需 TavilyKey。
		// WebSearchProxy 是独立出口代理(http/https/socks5)，与记录流量的 MITM 代理无关；空则直连。
		EnableWebSearch:       ws.Enabled,
		WebSearchBackend:      ws.Backend,
		BraveSearchAPIKey:     ws.BraveKey,
		TavilySearchAPIKey:    ws.TavilyKey,
		DeepSeekSearchBaseURL: ws.DeepSeekBaseURL,
		DeepSeekSearchAPIKey:  ws.DeepSeekAPIKey,
		DeepSeekSearchModel:   ws.DeepSeekModel,
		WebSearchProxy:        ws.Proxy,
		BashEnv:               proxyEnv(c.proxyAddr, c.proxyCACert), // Bash 子命令默认走代理+信任 CA
		WorkingDir:            sessionWorkDir,
		MaxTurns:              maxTurns,
		MaxDuration:           maxDuration,
		Compaction:            compactionConfig(c.window),
		Todos:                 actool.NewTodoStore(),
		// large tool output spills to cmd-output/ under the session dir.
		// 截断上限用 SDK 默认(tool.Capture 的 30000 字符)。
		ToolOutputDir: filepath.Join(sessionWorkDir, "cmd-output"),
		// 命中预算(步数)→ SDK 跑收尾:输出一句总结。Prompt 与收尾轮数按本 agent key 后台可编辑
		// (自定义 agent 各自一份;留空/0 用通用默认:10 轮)。
		Settlement:   wrapupSettlement(agentKey, nil),
		NonStreaming: c.nonStreaming(), // 该 profile 选非流式时走 Provider.Complete
		MaxTokens:    c.maxTokens(),    // 0 = 不发上限,由服务端默认值决定

		// 同 worker/planner：禁掉 Bash 的「超时转后台」。后台任务不挂在本次执行的
		// ctx 上，任务暂停时 execCancel 取消不到，专家 agent 会继续跑。这里覆盖
		// exploit / pentest / avevasion / auto / retester / verifier 等所有走通用
		// chat 执行器的 agent。
		DisableBackgroundTasks: true,
	}
	if c.guard != nil {
		opts.Hooks = c.guard.Hooks()
	}
	if c.tx != nil { // persist raw human↔AI conversation; one accumulating file per thread
		opts.Transcript = c.tx
		opts.SessionID = sessionID
	}
	// 实验功能:开启后由 noa 接管上下文压缩(归档集中在 <workDir>/noa/<SessionID> 下,持久)。
	enableNoa(&opts, c.noaEnabledFn, c.workDir, "chat-"+sessionID, noaWarn("chat-"+sessionID))
	ctx = attachSideCapture(ctx, &opts)
	s := agentcore.NewSession(opts)
	defer s.Close()
	// reload prior conversation so the agent has context across turns (each Chat is
	// a fresh session). First turn: no file yet → Resume loads nothing and proceeds.
	if c.tx != nil {
		_ = s.Resume(sessionID)
	}
	// re-unlock skill-gated MCPs from prior Skill() calls in the reloaded history so
	// revealed tools stay callable across the fresh session.
	seedUnlockFromHistory(s.Messages(), def.UnlockSkill)

	// 破甲预热：对话首轮先把运营方策略读进去、让模型自己确认一句，再回应用户。
	// 历史非空（同一会话的后续轮）时 PrimeArmor 自己会跳过，不会重复预热。
	var chatTaskID int64
	if tb != nil {
		chatTaskID = tb.TaskID
	}
	if reply, primed, perr := PrimeArmor(ctx, s, agentKey, chatTaskID, ""); primed {
		if perr != nil {
			log.Printf("[armor] %s 对话预热失败(忽略): %v", agentKey, perr)
		} else if r := strings.TrimSpace(reply); r != "" {
			log.Printf("[armor] %s 对话预热确认: %s", agentKey, firstLine(r, 160))
		}
	}

	text, _, err := captureRunSession(ctx, s, message, func(r db.Activity) {
		if emit != nil {
			r.Worker = agentKey
			emit(r)
		}
	})
	return text, err
}
