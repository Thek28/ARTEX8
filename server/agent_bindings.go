package server

import "log"

// seedOperationalToolBindings 给执行类/对话类 agent 补齐立足点与隧道工具，并让
// ces（破甲测试）不再是空壳。历史上 session/tunnel 工具只 seed 给 worker/mainagent
// （seedSessionTools）和 exploit/cloud/avevasion（后补），漏了 pentest 与自定义 agent。
//
// 一次性 + settings flag 幂等：AddAgentToToolBinding 本身也幂等，但 flag 避免每次
// 启动都跑一串 UPDATE。用户之后手动解绑不会被这里重新加回来（flag 已置位）。
func (s *Server) seedOperationalToolBindings() {
	const flag = "operational_tool_bindings_v3"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	sessionKeys := []string{
		"list_sessions", "register_session", "session_exec", "session_eval",
		"session_read", "session_write", "session_recon",
	}
	tunnelKeys := []string{"tunnel_probe", "tunnel_deploy", "tunnel_list", "tunnel_teardown"}
	genKeys := []string{"generate_webshell", "reverse_listen"}
	credKeys := []string{"add_credential", "list_credentials"}

	bind := func(agentKey string, keys []string) bool {
		if err := s.m.pg.AddAgentToToolBinding(agentKey, keys); err != nil {
			log.Printf("[tools] 绑定 %s 失败: %v", agentKey, err)
			return false
		}
		return true
	}

	// 已有 agent 补齐 list_sessions（其余工具本来就有）。
	for _, key := range []string{"worker", "exploit", "cloud", "avevasion"} {
		if !bind(key, sessionKeys) {
			return
		}
	}

	// pentest（独立渗透）：一人从侦察到收尾，必须能登记/操作会话、建隧道、生成马。
	all := append(append([]string{}, sessionKeys...), tunnelKeys...)
	all = append(all, genKeys...)
	all = append(all, credKeys...)
	if !bind("pentest", all) {
		return
	}

	_ = s.m.pg.SetSetting(flag, "true")
	log.Printf("[tools] 已补齐 pentest 的执行面绑定（list_sessions / 会话 / 隧道 / 马生成）")
}

// cleanDanglingAgentBindings 清掉 tools.agents 里指向「不存在 agent」的 key。
//
// 这类脏绑定的来源：
//   - reporter agent 已下线（见 orchestration.go 的 seedReporterAgent 调用点注释），
//     但 finding_workflow / finding_traffic 里仍按历史布局绑了它；
//   - 别的分支改过 agent key（如 recon → pentest），旧 key 留在数组里；
//   - AddAgentToToolBinding 不校验 agent 是否存在，任何调用方拼错都会写进去。
//
// 后果是工具清单显示「有绑定」但实际没有任何 agent 能拿到它，排查时极具误导性。
// 每次启动清一遍，幂等且只动指针不动工具本身。
func (s *Server) cleanDanglingAgentBindings() {
	res, err := s.m.pg.Exec(`
		UPDATE tools t SET agents = (
			SELECT COALESCE(jsonb_agg(elem), '[]'::jsonb)
			FROM jsonb_array_elements_text(t.agents) AS elem
			WHERE elem IN (SELECT key FROM agents)
		)
		WHERE t.agents IS NOT NULL
		  AND jsonb_array_length(t.agents) > 0
		  AND EXISTS (
			SELECT 1 FROM jsonb_array_elements_text(t.agents) AS elem
			WHERE elem NOT IN (SELECT key FROM agents)
		  )`)
	if err != nil {
		log.Printf("[tools] 清理悬空 agent 绑定时出错: %v", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("[tools] 已清理 %d 个工具里的悬空 agent 绑定（key 不存在）", n)
	}
}

// cleanDeadIntranetBindings 清掉 worker.intranet 上的工具/技能绑定。
//
// worker.intranet 只是提示词变体：运行时工具解析固定用 key "worker"（见
// agent/worker.go 的 AugmentTools(ctx, "worker", base)），所以这些绑定永远不会生效，
// 留在表里只会让工具清单和排查结论失真。agent 行本身保留（提示词槽位仍需要）。
func (s *Server) cleanDeadIntranetBindings() {
	if res, err := s.m.pg.Exec(`UPDATE tools SET agents = agents - 'worker.intranet' WHERE agents ? 'worker.intranet'`); err != nil {
		log.Printf("[tools] 清理 worker.intranet 工具绑定失败: %v", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("[tools] 已清理 worker.intranet 的无效工具绑定（%d 个工具）", n)
	}
	// 技能绑定不再清理：worker.intranet 是 worker 的变体，预查里已经把
	// agentKey 归一成 worker，它自己那层绑定仍然有意义（可以给内网任务单独
	// 加技能）。早先这里会整行删除，导致「给 intranet 配了技能、重启就没了」。
}

// cleanDanglingSkillVisibility 删除指向不存在技能文件的可见性行。
//
// 这三条是历史遗留：browser-automation / kimi-webbridge 在磁盘上从来没有对应文件；
// gogo-intranet 的真实技能名是 gogo-scan。留着它们只会让预查提示出现“可见但加载
// 失败”的技能。gogo-scan 由 builtinSkillVisibility 重新 seed。
func (s *Server) cleanDanglingSkillVisibility() {
	if res, err := s.m.pg.Exec(`
DELETE FROM agent_skill_visibility
WHERE skill_name IN ('browser-automation', 'kimi-webbridge', 'gogo-intranet')`); err != nil {
		log.Printf("[skills] 清理悬空技能绑定失败: %v", err)
	} else if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("[skills] 已清理悬空技能绑定 %d 条（browser-automation/kimi-webbridge/gogo-intranet）", n)
	}
}

// seedSpecialistExtraBindings 补齐各专家 agent「提示词要求但没绑定」的工具。
//
// 起因：核对 12 个 agent 的提示词与工具绑定，发现几处对不上 ——
//   · pentest 提示词让「先 traffic_search / traffic_get 核对真实记录」，
//     但这两个工具从没绑给它，那句话等于空话；
//   · pentest / exploit 动手前要查知识库弹药，却没 kb_get；
//   · planner 要求「想方向前先查历史打法」，没 kb_search；
//   · auto 有 kb_search 没收 kb_get，搜到条目也看不全文。
//
// 用 v1 flag 一次性补，新老库都覆盖。之后再手动解绑不会被重新加回来。
func (s *Server) seedSpecialistExtraBindings() {
	const flag = "specialist_extra_bindings_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	plan := map[string][]string{
		"pentest": {"kb_get", "traffic_search", "traffic_get"},
		"planner": {"kb_search"},
		"auto":    {"kb_get"},
	}
	for agent, keys := range plan {
		if err := s.m.pg.AddAgentToToolBinding(agent, keys); err != nil {
			log.Printf("[tools] 给 %s 补绑 %v 失败: %v", agent, keys, err)
			return
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
	log.Printf("[tools] 已补齐专家 agent 的提示词-工具缺口（pentest/exploit/planner/auto）")
}

// seedHoneypotL3Bindings 把蜜罐 L3 两个工具补绑给"已经能用 session_exec 的 agent"。
//
// 为什么不直接写死 agent 列表:会话工具的绑定是分阶段长出来的（worker/mainagent
// 由 seedSessionTools，exploit/cloud/avevasion/pentest 由 seedOperationalToolBindings
// 补），用户还可能手动解绑。所以这里以"谁有 session_exec"为准动态补，幂等 + flag。
func (s *Server) seedHoneypotL3Bindings() {
	const flag = "honeypot_l3_tool_bindings_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	rows, err := s.m.pg.AgentsBoundToTool("session_exec")
	if err != nil {
		log.Printf("[tools] 读取 session_exec 绑定失败: %v", err)
		return
	}
	keys := []string{"honeypot_login_check", "honeypot_egress_check"}
	n := 0
	for _, agentKey := range rows {
		if err := s.m.pg.AddAgentToToolBinding(agentKey, keys); err == nil {
			n++
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
	log.Printf("[tools] 蜜罐 L3 工具已补绑到 %d 个会话 agent", n)
}
