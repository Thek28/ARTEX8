package server

// 内置 MCP 的自动注册。
//
// 为什么做成真实记录而不是「模板按钮」：
//   模板按钮点开只是填个表单，用户还得自己保存、自己开开关、自己刷工具；
//   而 ScopeSentry / browser 那两条是**真实记录**，带开关、可见性授权、
//   工具数缓存。内建的 FOFA 应该和它们完全一样 —— 出现在同一片网格里，
//   操作方式也一样。
//
// 策略：
//   · 服务启动时检查一次，没有就插一条（enabled=false）
//   · 默认关闭，因为还没填 FOFA_EMAIL / FOFA_KEY，开了也连不上
//   · 用户填完凭据自己开开关，行为和其他 MCP 一致
//   · 用户删掉后不会强行重建（记一个标记），尊重"我不想要它"

import (
	"encoding/json"
	"log"
	"path/filepath"

	"github.com/Autumn-27/artex/db"
)

const builtinMCPName = "fofa"

// ensureBuiltinMCP 在启动时补齐内置 MCP 记录。幂等。
func (s *Server) ensureBuiltinMCP() {
	pg := s.m.pg
	if pg == nil {
		return
	}

	list, err := pg.ListMCP()
	if err != nil {
		return
	}
	for _, m := range list {
		if m.Name == builtinMCPName {
			return // 已存在（用户可能改过路径或删了又建）
		}
	}
	py, ok := s.pythonForMCP()
	if !ok {
		log.Printf("[mcp] 未找到 Python 解释器，跳过内置 %s 注册", builtinMCPName)
		return
	}
	script := filepath.Join(s.dataDir, "tools", "mcp", "fofa_mcp.py")
	if !fileExists(script) {
		log.Printf("[mcp] 未找到 %s，跳过内置 MCP 注册", script)
		return
	}

	args, _ := json.Marshal([]string{script})
	env, _ := json.Marshal(map[string]string{
		"FOFA_EMAIL": "",
		"FOFA_KEY":   "",
	})

	id, err := pg.SaveMCP(&db.MCPServer{
		Name:      builtinMCPName,
		Transport: "stdio",
		Command:   py,
		Args:      args,
		Env:       env,
		Enabled:   false, // 凭据还没填，开了也连不上
	})
	if err != nil {
		log.Printf("[mcp] 注册内置 %s 失败: %v", builtinMCPName, err)
		return
	}
	// 注册完必须立刻授权，否则 tools 装配时 AgentVisible 返回空集，
	// 这个 MCP 对任何 agent 都不存在 —— 用户填了 key 也不会被调用，
	// 而且界面上看不出来（开关是开的、工具也能刷出来，就是不生效）。
	//
	// 默认授权给侦察/执行相关的 agent：FOFA 是资产测绘，查完交给规划与执行，
	// 和 ScopeSentry 的授权面一致。判据类（verifier）、复测（retester）、
	// 出金分析（payout_analyst）这些用不上资产面。
	// 只授权"真的会调 AugmentTools"的 key：
	//   planner / worker / mainagent  —— 任务主链路（agent/planner.go、worker.go、mainagent.go）
	//   pentest / auto / exploit      —— 对话里可选的执行类 agent（agent/chat.go）
	// worker.intranet 不在这里：worker.go 装配时硬编码 agentKey="worker"，
	// 内网期只是换 prompt 变体，查可见性用的还是 "worker"。
	grantTo := []string{"planner", "worker", "mainagent", "pentest", "auto", "exploit"}
	granted := 0
	for _, key := range grantTo {
		a, err := pg.GetAgentByKey(key)
		if err != nil || a == nil {
			continue
		}
		if err := pg.ToggleVisibility(a.ID, "mcp", id, true); err != nil {
			log.Printf("[mcp] 授权 %s → %s 失败: %v", builtinMCPName, key, err)
			continue
		}
		granted++
	}

	log.Printf("[mcp] 已注册内置 %s MCP（id=%d，已授权 %d 个 agent，需填写凭据后启用）",
		builtinMCPName, id, granted)
}
