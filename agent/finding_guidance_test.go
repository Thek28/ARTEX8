package agent

import (
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

// report_finding 可用时，系统提示里必须同时出现流量证据和复现步骤两段引导。
//
// 回归背景：findingTrafficGuidance 曾经定义了却没人引用（死代码），
// reproduction 字段在 schema 里可选、提示词里又没提，实测模型从不填。
func TestFindingGuidanceIncludesReproduction(t *testing.T) {
	oldPolicy := FindingTrafficBindingEnabled
	t.Cleanup(func() { FindingTrafficBindingEnabled = oldPolicy })
	FindingTrafficBindingEnabled = func() bool { return true }

	ts := NewToolSet(nil, "fixture")
	_, guidance := findingWorkflowTools("worker", []actool.CoreTool{ts.addFinding()})

	for _, want := range []string{"reproduction", "漏洞复现步骤", "entry_point", "prerequisites", "step_index", "traffic_refs"} {
		if !strings.Contains(guidance, want) {
			t.Errorf("guidance 缺少 %q —— 模型不会填这个字段", want)
		}
	}
}

// 没有 report_finding 的角色不该被塞这些引导。
func TestFindingGuidanceSkippedWithoutReportTool(t *testing.T) {
	oldPolicy := FindingTrafficBindingEnabled
	t.Cleanup(func() { FindingTrafficBindingEnabled = oldPolicy })
	FindingTrafficBindingEnabled = func() bool { return true }

	ts := NewToolSet(nil, "fixture")
	_, guidance := findingWorkflowTools("worker", []actool.CoreTool{ts.addHint()})
	if strings.Contains(guidance, "漏洞复现步骤") {
		t.Error("没有 report_finding 却注入了复现引导")
	}
}
