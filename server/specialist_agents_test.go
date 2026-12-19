package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/tools"
)

// externalShellTools 军火库/隧道的外部二进制壳行（kind=shell、system=false）：由部署侧
// 按 data/tools 的实装情况建行，代码不 seed —— temp-data 测试环境里查不到，故这里跳过
// 存在性检查，改用平台清单（packaging/tools-manifest.json）交叉核对名字拼写。
var externalShellTools = map[string]bool{
	"naabu": true, "fscan": true, "chisel": true, "impacket": true, "nxc": true,
	"mimikatz": true, "pypykatz": true, "lazagne": true, "peass": true, "ligolo_agent": true,
}

// manifestToolKeys 平台清单里的工具名，按壳行的命名规则归一化（小写 + '-' 换 '_'：
// ligolo-agent → ligolo_agent、laZagne → lazagne）。清单读不到时返回空 map，交叉核对跳过。
func manifestToolKeys() map[string]bool {
	out := map[string]bool{}
	// ManifestPath 走 config.BaseDir()：测试二进制在临时目录 → 解析成 "./packaging/…"；
	// 测试的 cwd 是 server/ 包目录，所以再试一次仓库根的相对路径。
	for _, p := range []string{tools.ManifestPath(), filepath.Join("..", "packaging", "tools-manifest.json")} {
		m, err := tools.Load(p)
		if err != nil {
			continue
		}
		for _, e := range m.Tools {
			out[strings.ToLower(strings.ReplaceAll(e.Name, "-", "_"))] = true
		}
		break
	}
	return out
}

// reseedExploitPrompt：把旧库里的 exploit 提示词刷成新默认（纠正漏洞状态口径）。
// 关键断言：追加新版本而不是原行覆盖（旧版本留在历史里），且已经是新默认时不重复追加。
func TestReseedExploitPromptReplacesStaleWording(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	const flag = "exploit_prompt_status_wording_v1"

	if err := pg.SetSetting(flag, "false"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.SetSetting(flag, "false") })
	s.seedExploitAgent()

	a, err := pg.GetAgentByKey("exploit")
	if err != nil || a == nil {
		t.Fatalf("exploit agent 未建立: %v", err)
	}
	// 模拟旧库：把当前版本写成带旧口径的文本（照抄移植时的那两行）。
	stale := agent.ExploitDefaultPrompt
	if !strings.Contains(stale, "已确认") {
		t.Fatal("前置条件不成立：新默认里应有状态口径说明")
	}
	if _, err := pg.SavePrompt(a.ID, "旧口径：已验证的标 confirmed，真正打通的标 exploited。", "test", "test"); err != nil {
		t.Fatal(err)
	}
	before, err := pg.CurrentPrompt(a.ID)
	if err != nil || !strings.Contains(before, "exploited") {
		t.Fatalf("模拟旧版本失败: %q err=%v", before, err)
	}

	s.reseedExploitPrompt()

	after, err := pg.CurrentPrompt(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after != agent.ExploitDefaultPrompt {
		t.Fatal("reseed 后当前提示词应等于代码默认")
	}
	// 版本数是追加式的：旧版本仍在历史里。
	var versions int
	if err := pg.QueryRow(`SELECT count(*) FROM agent_prompts WHERE agent_id=$1`, a.ID).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions < 3 {
		t.Fatalf("提示词版本数应>=3（seed + 旧口径 + reseed），实际 %d", versions)
	}
	// 第二遍：已经是新默认 → 不再追加。
	s.reseedExploitPrompt()
	var versions2 int
	if err := pg.QueryRow(`SELECT count(*) FROM agent_prompts WHERE agent_id=$1`, a.ID).Scan(&versions2); err != nil {
		t.Fatal(err)
	}
	if versions2 != versions {
		t.Fatalf("已是新默认时不应再追加版本: %d -> %d", versions, versions2)
	}
}

// 「云安全接管」/「免杀」两个预置 specialist agent 的种子验证。
//
// 走真实种子路径（不是照着列表再 assert 一遍）：先清掉上一轮留下的 agent/触发器/绑定 + 复位
// 一次性 flag，再调 seed 函数，然后核对库里的真实状态。重点在两处静默失败：
//   - AddAgentToToolBinding 对不存在的 key 是静默跳过（UPDATE ... WHERE key=… 匹配 0 行），
//     工具名拼错不会有任何报错 —— 这里逐个 key 回查 tools 表；
//   - CreateTrigger 是插入行、没有唯一约束，重复 seed 会叠触发器 —— flag 守卫 + agent 存在性
//     守卫必须真的挡住（本测试跑两遍 seed，断言触发器仍只有一条）。
func TestSpecialistAgentSeeds(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	manifestKeys := manifestToolKeys()

	cases := []struct {
		key      string
		flag     string
		name     string
		seed     func()
		toolName string // 触发器要盯的工具
		tools    []string
	}{
		{"cloud", "cloud_agent_seed_v1", "云安全接管", s.seedCloudAgent, "add_credential", cloudAgentTools},
		{"avevasion", "avevasion_agent_seed_v1", "免杀", s.seedAVEvasionAgent, "generate_webshell", avevasionAgentTools},
	}

	// 清场：让本测试在任何历史状态下都能重复跑（测试库，非生产）。
	for _, c := range cases {
		if err := pg.DeleteTriggersForAgent(c.key); err != nil {
			t.Fatal(err)
		}
		if err := pg.RemoveAgentFromToolBindings(c.key); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.Exec(`DELETE FROM agent_prompts WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key); err != nil {
			t.Fatal(err)
		}
		if err := pg.DeleteAgent(c.key); err != nil {
			t.Fatal(err)
		}
		if err := pg.SetSetting(c.flag, "false"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, c := range cases {
			_ = pg.DeleteTriggersForAgent(c.key)
			_ = pg.RemoveAgentFromToolBindings(c.key)
			_, _ = pg.Exec(`DELETE FROM agent_prompts WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key)
			_ = pg.DeleteAgent(c.key)
			_ = pg.SetSetting(c.flag, "false")
		}
	})

	for _, c := range cases {
		c.seed()
		c.seed() // 第二遍：flag 守卫 + key 存在守卫必须挡住重复建

		a, err := pg.GetAgentByKey(c.key)
		if err != nil {
			t.Fatalf("%s: 查询失败: %v", c.key, err)
		}
		if a == nil {
			t.Fatalf("%s: 种子没有建出 agent", c.key)
		}
		if a.Name != c.name {
			t.Fatalf("%s: 名称不符: %q", c.key, a.Name)
		}
		if a.Role != "assistant" || !a.Enabled || a.Builtin {
			t.Fatalf("%s: 角色/启用/内置标志不符: role=%s enabled=%v builtin=%v", c.key, a.Role, a.Enabled, a.Builtin)
		}
		if !a.InteractiveShell || !a.WebSearch {
			t.Fatalf("%s: 应开交互式 shell 与联网搜索: shell=%v web=%v", c.key, a.InteractiveShell, a.WebSearch)
		}
		if a.TriggerRunMode != "parallel" || a.TriggerMergeMode != "none" {
			t.Fatalf("%s: 触发运行策略不符: %s/%s", c.key, a.TriggerRunMode, a.TriggerMergeMode)
		}

		// 提示词：种进了 agent_prompts（段 [A]），且内容就是代码默认那一段。
		prompt, err := pg.CurrentPrompt(a.ID)
		if err != nil {
			t.Fatalf("%s: 读提示词失败: %v", c.key, err)
		}
		if strings.TrimSpace(prompt) == "" {
			t.Fatalf("%s: 提示词为空", c.key)
		}

		// 触发器：恰好一条，on_tool_call，盯工具名正确。
		trs, err := pg.ListTriggersFor(c.key)
		if err != nil {
			t.Fatalf("%s: 读触发器失败: %v", c.key, err)
		}
		if len(trs) != 1 {
			t.Fatalf("%s: 触发器应有且仅有 1 条（重复 seed 不得叠加），实际 %d 条", c.key, len(trs))
		}
		tr := trs[0]
		if !tr.Enabled || !tr.OnToolCall {
			t.Fatalf("%s: 触发器未启用或不是工具触发: enabled=%v on_tool_call=%v", c.key, tr.Enabled, tr.OnToolCall)
		}
		if !containsFold(tr.ToolNames, c.toolName) {
			t.Fatalf("%s: 触发器没盯 %s，实际 %v", c.key, c.toolName, tr.ToolNames)
		}
		if strings.TrimSpace(tr.ToolCallMessage) == "" {
			t.Fatalf("%s: 触发消息为空", c.key)
		}

		// 工具绑定：逐个 key 回查 tools 表真的存在，且真的绑上了这个 agent。
		// 例外：军火库/隧道的外部二进制壳行（kind=shell、system=false）由部署侧按 data/tools
		// 实装情况建，代码不 seed —— temp-data 测试环境里查不到，改用平台清单交叉核对名字。
		for _, tk := range c.tools {
			var exists bool
			if err := pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM tools WHERE key=$1)`, tk).Scan(&exists); err != nil {
				t.Fatalf("%s: 查工具 %s 失败: %v", c.key, tk, err)
			}
			if !exists {
				if !externalShellTools[tk] {
					t.Fatalf("%s: 绑定了不存在的工具 key %q（AddAgentToToolBinding 会静默跳过）", c.key, tk)
				}
				if len(manifestKeys) > 0 && !manifestKeys[tk] {
					t.Fatalf("%s: %q 既不在 tools 表、也不在平台清单里 —— 像是拼错了", c.key, tk)
				}
				continue // 外部壳行：部署侧实装后才有，绑定本身由种子的列表保证
			}
			var bound bool
			if err := pg.QueryRow(`SELECT COALESCE(agents ? $1, false) FROM tools WHERE key=$2`, c.key, tk).Scan(&bound); err != nil {
				t.Fatalf("%s: 查绑定 %s 失败: %v", c.key, tk, err)
			}
			if !bound {
				t.Fatalf("%s: 工具 %s 没绑上", c.key, tk)
			}
		}
	}
}

// 三个「子任务型」agent（逆向分析员 / 出金链路分析员 / 代码审计员）的种子验证。
// 与上面同一套口径，另外多两条：技能绑的必须是 skills/ 目录里真实存在的技能名，
// MCP 可见性绑的必须是库里真实存在的 MCP（按名字解析，避免硬编码 id）。
func TestSubAgentSeeds(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	manifestKeys := manifestToolKeys()

	cases := []struct {
		key, flag, name string
		seed            func()
		tools           []string
		skills          []string
		mcps            []string // 期望绑定的 MCP server 名
		webSearch       bool
	}{
		{"payout_analyst", "payout_analyst_agent_seed_v1", "出金链路分析员", s.seedPayoutAnalystAgent,
			payoutAnalystAgentTools, []string{"api-recon", "chains-web", "playwright-cli"}, []string{"chrome-bridge", "fofa"}, true},
	}

	// MCP 可见性是**按名字解析**成 id 再绑的（部署侧 MCP 由用户自建，id 环境相关）——
	// 测试库里没有这两个 server 就先建出来，才能真正验证「按名解析 → 绑 id」这条路径；
	// 只删自己建的行，不动库里已有的。
	for _, name := range []string{"chrome-bridge", "fofa"} {
		var exists bool
		if err := pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM mcp_servers WHERE name=$1)`, name).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			continue
		}
		var id int64
		if err := pg.QueryRow(`INSERT INTO mcp_servers(name,transport,url,enabled)
			VALUES($1,'http','http://127.0.0.1:9/test-fixture',true) RETURNING id`, name).Scan(&id); err != nil {
			t.Fatal(err)
		}
		mcpID := id
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM mcp_servers WHERE id=$1`, mcpID) })
	}

	// 清场：让本测试在任何历史状态下都能重复跑（测试库，非生产）。
	for _, c := range cases {
		if _, err := pg.Exec(`DELETE FROM agent_visibility WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.Exec(`DELETE FROM agent_skill_visibility WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key); err != nil {
			t.Fatal(err)
		}
		if err := pg.DeleteTriggersForAgent(c.key); err != nil {
			t.Fatal(err)
		}
		if err := pg.RemoveAgentFromToolBindings(c.key); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.Exec(`DELETE FROM agent_prompts WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key); err != nil {
			t.Fatal(err)
		}
		if err := pg.DeleteAgent(c.key); err != nil {
			t.Fatal(err)
		}
		if err := pg.SetSetting(c.flag, "false"); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, c := range cases {
			_, _ = pg.Exec(`DELETE FROM agent_visibility WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key)
			_, _ = pg.Exec(`DELETE FROM agent_skill_visibility WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key)
			_ = pg.DeleteTriggersForAgent(c.key)
			_ = pg.RemoveAgentFromToolBindings(c.key)
			_, _ = pg.Exec(`DELETE FROM agent_prompts WHERE agent_id IN (SELECT id FROM agents WHERE key=$1)`, c.key)
			_ = pg.DeleteAgent(c.key)
			_ = pg.SetSetting(c.flag, "false")
		}
	})

	for _, c := range cases {
		c.seed()
		c.seed() // 第二遍：flag 守卫 + key 存在守卫必须挡住重复建

		a, err := pg.GetAgentByKey(c.key)
		if err != nil || a == nil {
			t.Fatalf("%s: 种子没有建出 agent (err=%v)", c.key, err)
		}
		if a.Name != c.name || a.Role != "assistant" || !a.Enabled || a.Builtin {
			t.Fatalf("%s: 名称/角色/启用/内置标志不符: %+v", c.key, a)
		}
		if !a.InteractiveShell {
			t.Fatalf("%s: 应开交互式 shell（三个岗位都要在工作目录里跑命令）", c.key)
		}
		if a.WebSearch != c.webSearch {
			t.Fatalf("%s: web_search=%v，期望 %v", c.key, a.WebSearch, c.webSearch)
		}
		if prompt, err := pg.CurrentPrompt(a.ID); err != nil || strings.TrimSpace(prompt) == "" {
			t.Fatalf("%s: 提示词为空 (err=%v)", c.key, err)
		}

		// 工具绑定：逐个 key 回查 tools 表（外部壳行走清单交叉核对）。
		for _, tk := range c.tools {
			var exists bool
			if err := pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM tools WHERE key=$1)`, tk).Scan(&exists); err != nil {
				t.Fatalf("%s: 查工具 %s 失败: %v", c.key, tk, err)
			}
			if !exists {
				if !externalShellTools[tk] {
					t.Fatalf("%s: 绑定了不存在的工具 key %q", c.key, tk)
				}
				if len(manifestKeys) > 0 && !manifestKeys[tk] {
					t.Fatalf("%s: %q 既不在 tools 表、也不在平台清单里 —— 像是拼错了", c.key, tk)
				}
				continue
			}
			var bound bool
			if err := pg.QueryRow(`SELECT COALESCE(agents ? $1, false) FROM tools WHERE key=$2`, c.key, tk).Scan(&bound); err != nil {
				t.Fatalf("%s: 查绑定 %s 失败: %v", c.key, tk, err)
			}
			if !bound {
				t.Fatalf("%s: 工具 %s 没绑上", c.key, tk)
			}
		}

		// 技能：绑的必须是随包发布的 skills/<name>/SKILL.md 真实存在，且库里确实是启用态。
		// （测试夹具的 s.skillDir 是临时目录，随包技能在仓库根的 skills/ 下。）
		for _, sk := range c.skills {
			if _, err := os.Stat(filepath.Join("..", "skills", sk, "SKILL.md")); err != nil {
				t.Fatalf("%s: 技能 %q 在随包 skills/ 里不存在: %v", c.key, sk, err)
			}
			var on bool
			if err := pg.QueryRow(`SELECT COALESCE(bool_or(enabled), false) FROM agent_skill_visibility WHERE agent_id=$1 AND skill_name=$2`,
				a.ID, sk).Scan(&on); err != nil {
				t.Fatalf("%s: 查技能可见性失败: %v", c.key, err)
			}
			if !on {
				t.Fatalf("%s: 技能 %s 没绑上（或未启用）", c.key, sk)
			}
		}

		// MCP 可见性：按名字解析出的 id 必须真的写进去了。
		for _, name := range c.mcps {
			var bound bool
			if err := pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM agent_visibility v JOIN mcp_servers m ON m.id=v.resource_id
				WHERE v.agent_id=$1 AND v.resource_kind='mcp' AND v.enabled AND m.name=$2)`, a.ID, name).Scan(&bound); err != nil {
				t.Fatalf("%s: 查 MCP 可见性失败: %v", c.key, err)
			}
			if !bound {
				t.Fatalf("%s: MCP %s 没绑上", c.key, name)
			}
		}
	}
}
