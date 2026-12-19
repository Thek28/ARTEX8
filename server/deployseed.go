package server

// 出厂配置包：把「作者本机调好的那一套」做成全新安装的默认值。
//
// 为什么不是继续堆代码常量：提示词、拦截规则、破甲预设、MCP、可见性这些东西
// 本来就是"跑起来之后在界面里调"的，散落在十几个 seed 函数里逐个改成常量既
// 容易漏，也没法整体更新。这里改成数据包：
//
//   server/deployseed/defaults.json   ← 由 cmd/seedexport 从一台调好的实例导出
//   applyDeployDefaults()             ← 首次启动按包铺一遍
//
// 幂等与边界：
//   - 由 settings 键 deploy_defaults_v1 去重，铺过一次就不再动，用户后续修改不会被覆盖。
//   - 只铺配置类数据：提示词 / 拦截规则 / 破甲预设 / MCP / 可见性 / 触发器 / 设置。
//   - 明确不含：LLM key、出口与 IP 代理池、授权码、账号口令、通知 token。
//     key 与代理池由使用者在界面里自己填。

import (
	"strings"
	"runtime"
	"path/filepath"
	"os/exec"
	"os"
	"embed"
	"encoding/json"
	"fmt"
	"log"
	"sync"

	"github.com/Autumn-27/artex/db"
)

//go:embed deployseed/defaults.json
var deployDefaultsFS embed.FS

const deployDefaultsKey = "deploy_defaults_v1"

type deployDefaults struct {
	Version              int                `json:"version"`
	Settings             map[string]string  `json:"settings"`
	Prompts              []deployPrompt     `json:"prompts"`
	InterceptRules       []deployRule       `json:"intercept_rules"`
	AssetInterceptRules  []deployAssetRule  `json:"asset_intercept_rules"`
	ArmorPresets         []deployArmor      `json:"armor_presets"`
	MCPServers           []deployMCP        `json:"mcp_servers"`
	AgentVisibility      []deployVisibility `json:"agent_visibility"`
	AgentSkillVisibility []deploySkillVis   `json:"agent_skill_visibility"`
	AgentTriggers        []deployTrigger    `json:"agent_triggers"`
}

type deployPrompt struct {
	Agent string `json:"agent"`
	Text  string `json:"text"`
}

type deployRule struct {
	Name           string `json:"name"`
	Enabled        bool   `json:"enabled"`
	Priority       int    `json:"priority"`
	MatchTarget    string `json:"match_target"`
	MatchType      string `json:"match_type"`
	Pattern        string `json:"pattern"`
	Action         string `json:"action"`
	Message        string `json:"message"`
	TimeoutEnabled bool   `json:"timeout_enabled"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	TimeoutAction  string `json:"timeout_action"`
	Builtin        bool   `json:"builtin"`
}

type deployAssetRule struct {
	Enabled bool   `json:"enabled"`
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
	Note    string `json:"note"`
	Builtin bool   `json:"builtin"`
}

type deployArmor struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

type deployMCP struct {
	Name      string          `json:"name"`
	Transport string          `json:"transport"`
	Command   *string         `json:"command"`
	Args      json.RawMessage `json:"args"`
	Env       json.RawMessage `json:"env"`
	URL       *string         `json:"url"`
	Enabled   bool            `json:"enabled"`
	Insecure  bool            `json:"insecure"`
}

type deployVisibility struct {
	Agent        string `json:"agent"`
	ResourceKind string `json:"resource_kind"`
	ResourceID   int64  `json:"resource_id"`
	// ResourceName 只在 resource_kind='mcp' 时用：按名字（ScopeSentry/browser）挂授权，
	// 而不是按自增 id。出厂包里的 id 是导出那台机器的，换台机器 id 对不上，
	// 表现就是「MCP 页面上所有 agent 勾选都是空的」。
	ResourceName string `json:"resource_name,omitempty"`
	MCPToolName  string `json:"mcp_tool_name"`
	Enabled      bool   `json:"enabled"`
}

type deploySkillVis struct {
	Agent   string `json:"agent"`
	Skill   string `json:"skill"`
	Enabled bool   `json:"enabled"`
}

type deployTrigger struct {
	Agent              string `json:"agent"`
	Enabled            bool   `json:"enabled"`
	IntervalSec        int    `json:"interval_sec"`
	OnFinding          bool   `json:"on_finding"`
	OnGoalMet          bool   `json:"on_goal_met"`
	OnTaskTimeout      bool   `json:"on_task_timeout"`
	OnToolCall         bool   `json:"on_tool_call"`
	OnTaskCreate       bool   `json:"on_task_create"`
	IntervalMessage    string `json:"interval_message"`
	FindingMessage     string `json:"finding_message"`
	GoalMessage        string `json:"goal_message"`
	TaskTimeoutMessage string `json:"task_timeout_message"`
	ToolCallMessage    string `json:"tool_call_message"`
	TaskCreateMessage  string `json:"task_create_message"`
	ToolNames          string `json:"tool_names"`
}

// deployPromptCache caches the parsed bundle so agent-creation sites can reuse the
// 出厂文本（exploit/retester/verifier/avevasion/kb_curator/cloud 这些 agent 是
// 后续按需创建的，创建时的 SeedPromptIfEmpty 也必须用出厂文本，否则它们会退回代码默认）。
var (
	deployPromptOnce sync.Once
	deployPromptMap  map[string]string
)

// deployPromptFor 返回某个 agent 的出厂提示词正文；没有配置包时 ok=false。
func deployPromptFor(key string) (string, bool) {
	deployPromptOnce.Do(func() {
		deployPromptMap = map[string]string{}
		raw, err := deployDefaultsFS.ReadFile("deployseed/defaults.json")
		if err != nil {
			return
		}
		var d deployDefaults
		if err := json.Unmarshal(raw, &d); err != nil {
			return
		}
		for _, p := range d.Prompts {
			if p.Agent != "" && p.Text != "" {
				deployPromptMap[p.Agent] = p.Text
			}
		}
	})
	v, ok := deployPromptMap[key]
	return v, ok
}

// applyDeployDefaults 在首次启动时把出厂配置包铺进库。失败只记日志，不阻断启动。
func applyDeployDefaults(pg *db.DB, dataDir string) {
	if pg == nil {
		return
	}
	if v, _, err := pg.GetSetting(deployDefaultsKey); err == nil && v == "done" {
		return
	}
	raw, err := deployDefaultsFS.ReadFile("deployseed/defaults.json")
	if err != nil {
		log.Printf("[deployseed] 读取配置包失败: %v", err)
		return
	}
	var d deployDefaults
	if err := json.Unmarshal(raw, &d); err != nil {
		log.Printf("[deployseed] 解析配置包失败: %v", err)
		return
	}

	stat := map[string]int{}

	// 1) 设置：只补缺，不覆盖已有值（用户已经改过的一律保留）。
	for k, v := range d.Settings {
		if _, ok, err := pg.GetSetting(k); err != nil || ok {
			continue
		}
		if err := pg.SetSetting(k, v); err == nil {
			stat["settings"]++
		}
	}

	// 2) 提示词：写成新版本并设为当前（出厂文本优先于代码常量）。
	for _, p := range d.Prompts {
		a, err := pg.GetAgentByKey(p.Agent)
		if err != nil || a == nil {
			continue
		}
		if _, err := pg.SavePrompt(a.ID, p.Text, "出厂默认配置", "system"); err == nil {
			stat["prompts"]++
		}
	}

	// 3) 拦截规则：整表替换成出厂集合（新装时库里的只是代码种子，用户还没动过）。
	if _, err := pg.Exec(`DELETE FROM intercept_rules`); err != nil {
		log.Printf("[deployseed] 清空拦截规则失败: %v", err)
		return
	}
	for _, r := range d.InterceptRules {
		if _, err := pg.Exec(`
INSERT INTO intercept_rules(name, enabled, priority, match_target, match_type, pattern, action, message,
  timeout_enabled, timeout_seconds, timeout_action, builtin)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
			r.Name, r.Enabled, r.Priority, r.MatchTarget, r.MatchType, r.Pattern, r.Action, r.Message,
			r.TimeoutEnabled, r.TimeoutSeconds, r.TimeoutAction, r.Builtin); err == nil {
			stat["intercept_rules"]++
		}
	}

	// 4) 资产拦截规则：同样整表替换。
	if _, err := pg.Exec(`DELETE FROM asset_intercept_rules`); err != nil {
		log.Printf("[deployseed] 清空资产规则失败: %v", err)
		return
	}
	for _, r := range d.AssetInterceptRules {
		if _, err := pg.Exec(`
INSERT INTO asset_intercept_rules(enabled, kind, pattern, note, builtin) VALUES ($1,$2,$3,$4,$5)`,
			r.Enabled, r.Kind, r.Pattern, r.Note, r.Builtin); err == nil {
			stat["asset_rules"]++
		}
	}

	// 5) 破甲预设：整表替换。
	_, _ = pg.Exec(`DELETE FROM armor_presets`)
	for _, p := range d.ArmorPresets {
		if _, err := pg.Exec(`INSERT INTO armor_presets(name, text) VALUES ($1,$2)`, p.Name, p.Text); err == nil {
			stat["armor_presets"]++
		}
	}

	// 6) MCP 服务器（密钥在导出时已置空，使用者自己填）：整表替换。
	_, _ = pg.Exec(`DELETE FROM mcp_servers`)
	for _, m := range d.MCPServers {
		command, args, env, enabled, insecure := sanitizeMCP(&m, dataDir)
		if _, err := pg.Exec(`
INSERT INTO mcp_servers(name, transport, command, args, env, url, enabled, insecure)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			m.Name, m.Transport, command, args, env, m.URL, enabled, insecure); err == nil {
			stat["mcp_servers"]++
		}
	}

	// 7) Agent 资源可见性：整表替换。
	_, _ = pg.Exec(`DELETE FROM agent_visibility`)
	for _, v := range d.AgentVisibility {
		var err error
		if v.ResourceKind == "mcp" && v.ResourceName != "" {
			// 按名字挂：mcp_servers 的自增 id 每台机器都可能不同。
			_, err = pg.Exec(`
INSERT INTO agent_visibility(agent_id, resource_kind, resource_id, mcp_tool_name, enabled)
SELECT a.id, 'mcp', m.id, $3, $4 FROM agents a JOIN mcp_servers m ON m.name=$2 WHERE a.key=$1
ON CONFLICT DO NOTHING`, v.Agent, v.ResourceName, v.MCPToolName, v.Enabled)
		} else {
			_, err = pg.Exec(`
INSERT INTO agent_visibility(agent_id, resource_kind, resource_id, mcp_tool_name, enabled)
SELECT id, $2, $3, $4, $5 FROM agents WHERE key=$1
ON CONFLICT DO NOTHING`, v.Agent, v.ResourceKind, v.ResourceID, v.MCPToolName, v.Enabled)
		}
		if err == nil {
			stat["agent_visibility"]++
		}
	}

	// 8) Agent 技能可见性：整表替换。
	_, _ = pg.Exec(`DELETE FROM agent_skill_visibility`)
	for _, s := range d.AgentSkillVisibility {
		if _, err := pg.Exec(`
INSERT INTO agent_skill_visibility(agent_id, skill_name, enabled)
SELECT id, $2, $3 FROM agents WHERE key=$1
ON CONFLICT (agent_id, skill_name) DO NOTHING`, s.Agent, s.Skill, s.Enabled); err == nil {
			stat["skill_visibility"]++
		}
	}

	// 9) Agent 触发器：整表替换。
	_, _ = pg.Exec(`DELETE FROM agent_triggers`)
	for _, t := range d.AgentTriggers {
		if _, err := pg.Exec(`
INSERT INTO agent_triggers(agent_key, enabled, interval_sec, on_finding, on_goal_met, on_task_timeout,
  on_tool_call, on_task_create, interval_message, finding_message, goal_message,
  task_timeout_message, tool_call_message, task_create_message, tool_names)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
			t.Agent, t.Enabled, t.IntervalSec, t.OnFinding, t.OnGoalMet, t.OnTaskTimeout,
			t.OnToolCall, t.OnTaskCreate, t.IntervalMessage, t.FindingMessage, t.GoalMessage,
			t.TaskTimeoutMessage, t.ToolCallMessage, t.TaskCreateMessage, t.ToolNames); err == nil {
			stat["triggers"]++
		}
	}

	if err := pg.SetSetting(deployDefaultsKey, "done"); err != nil {
		log.Printf("[deployseed] 写入完成标记失败: %v", err)
		return
	}
	log.Printf("[deployseed] 出厂配置已铺开: %s", fmt.Sprint(stat))
}

// sanitizeMCP 把出厂包里的 MCP 条目按当前机器改写成可用的形态。
//
// 出厂包是从开发机导出的，里面 stdio 型 MCP 的 command/args 常带着开发机的
// 绝对路径（C:\Users\...\node.exe、D:\ARTEX\...\python.exe）。换一台机器
// 这些路径不存在，agent 一调 MCP 就报找不到命令。这里按平台改写：
//
//   browser  → Linux/mac 用全局 playwright-mcp（没有就 npx -y @playwright/mcp），
//              --config 指向本机 dataDir 下的 browser-mcp-proxy.json，
//              并把捕获代理的账号口令写进那个文件
//   其它     → 命令在本机不存在时直接置为停用（而不是留一条跑不起来的启用项）
func sanitizeMCP(m *deployMCP, dataDir string) (command *string, args json.RawMessage, env json.RawMessage, enabled bool, insecure bool) {
	command, args, env, enabled, insecure = m.Command, m.Args, m.Env, m.Enabled, m.Insecure
	if len(args) == 0 {
		args = json.RawMessage("[]")
	}
	if len(env) == 0 {
		env = json.RawMessage("{}")
	}

	localExists := func(p string) bool {
		if p == "" {
			return false
		}
		st, err := os.Stat(p)
		return err == nil && st.Mode().IsRegular()
	}

	if strings.EqualFold(m.Name, "browser") && runtime.GOOS != "windows" {
		cfgPath := filepath.Join(dataDir, "browser-mcp-proxy.json")
		writeBrowserMCProxyConfig(cfgPath, dataDir)
		bin := "playwright-mcp"
		if _, err := exec.LookPath(bin); err != nil {
			bin = "npx"
			args = json.RawMessage(fmt.Sprintf(`["-y","@playwright/mcp","--headless","--config",%q]`, cfgPath))
		} else {
			args = json.RawMessage(fmt.Sprintf(`["--headless","--config",%q]`, cfgPath))
		}
		command = &bin
		env = json.RawMessage(fmt.Sprintf(`{"NODE_EXTRA_CA_CERTS":%q}`,
			filepath.Join(dataDir, "traffic", "_ca", "mitmproxy-ca-cert.pem")))
		enabled = true
		return
	}

	if command != nil && *command != "" && !strings.ContainsAny(*command, `\\/`) {
		if _, err := exec.LookPath(*command); err == nil {
			return
		}
	}
	if command != nil && *command != "" && !localExists(*command) {
		// 本机没有这个可执行文件：停用，别留一条会失败的启用项
		enabled = false
	}
	return
}

// writeBrowserMCProxyConfig 生成 playwright MCP 的代理配置，账号口令取本机
// dataDir/traffic/_auth（ARTEX 录制代理自己生成的）。已存在则不覆盖。
func writeBrowserMCProxyConfig(cfgPath, dataDir string) {
	if _, err := os.Stat(cfgPath); err == nil {
		return
	}
	authRaw, err := os.ReadFile(filepath.Join(dataDir, "traffic", "_auth"))
	if err != nil {
		return
	}
	var auth struct {
		User string `json:"user"`
		Pass string `json:"pass"`
	}
	if json.Unmarshal(authRaw, &auth) != nil || auth.User == "" {
		return
	}
	cfg := map[string]any{"browser": map[string]any{"launchOptions": map[string]any{"proxy": map[string]any{
		"server": "http://127.0.0.1:8788", "username": auth.User, "password": auth.Pass,
	}}}}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return
	}
	_ = os.WriteFile(cfgPath, raw, 0o600)
}
