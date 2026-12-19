package server

import (
	"testing"
)

// TestArmorTaskAndAgentOverride 验证任务级 + agent 级破甲覆盖的优先级合成。
// 用纯逻辑断言（不连 DB）：检查 ArmorPromptForTask 里两层的读取顺序。
func TestArmorTaskAndAgentOverride(t *testing.T) {
	src := mustReadFile(t, "armor.go")

	// agent 级覆盖必须先于整任务级覆盖被读取
	iAgent := indexOf(src, "pt.AgentArmorOverrides[agentKey]")
	iTask := indexOf(src, "taskOverride = pt.ArmorOverride")
	if iAgent < 0 || iTask < 0 {
		t.Fatalf("两层覆盖没找到: agent=%d task=%d", iAgent, iTask)
	}
	if !(iAgent < iTask) {
		t.Errorf("agent 级覆盖(%d) 应先于 整任务级(%d) 被读取", iAgent, iTask)
	}

	// 任务级 false 必须直接返回空（不注入）
	if indexOf(src, "if taskOverride != nil && !*taskOverride {") < 0 {
		t.Error("缺少「任务级关 → 直接不注入」判断")
	}
	// forceOn 必须能跳过全局与 agent 开关
	if indexOf(src, "if !forceOn && !m.pg.GetBool(settingArmorEnabled, false)") < 0 {
		t.Error("forceOn 应能跳过全局总开关")
	}
	if indexOf(src, "if !forceOn && !m.ArmorAgentEnabled(agentKey)") < 0 {
		t.Error("forceOn 应能跳过 agent 级开关")
	}
}
