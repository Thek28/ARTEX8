package server

import (
	"os"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
)

// TestProdLikeGuidance 用"生产现状"的配置验证复现引导确实注入了。
//
// 生产的真实状态是 agent_traffic_binding = false（流量证据绑定关着），
// 历史 bug 就是在这个状态下 findingWorkflowTools 直接 early return，
// 连 reproduction 引导一起砍掉 —— 于是任务 604 的漏洞全都只有 evidence
// 长文本、reproduction 是 NULL。
//
// 这条测试锁定修复后的契约：流量绑定关着，reproduction 引导仍必须在。
func TestProdLikeGuidance(t *testing.T) {
	if os.Getenv("ARTEX_PG_DSN") == "" {
		t.Skip("需要 ARTEX_PG_DSN")
	}
	s, _, _ := trafficEvidenceServer(t)
	// 显式关掉流量绑定，复刻生产
	if err := s.m.pg.SetBool(settingAgentTrafficBinding, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.m.pg.SetBool(settingAgentTrafficBinding, false) })

	tools, def, cleanup := agent.AugmentTools(t.Context(), "worker", nil)
	defer cleanup()

	hasReport := false
	for _, tl := range tools {
		if tl.Name() == "report_finding" {
			hasReport = true
			break
		}
	}
	if !hasReport {
		t.Skip("worker 没有 report_finding，本条不适用")
	}
	if !strings.Contains(def.FindingGuidance, "reproduction") {
		t.Fatalf("流量绑定关着时 reproduction 引导丢了 —— 这正是 604 填不出复现的根因。guidance=%q", def.FindingGuidance)
	}
	if strings.Contains(def.FindingGuidance, "**漏洞流量证据") {
		t.Fatal("流量绑定关着，不该注入流量证据引导")
	}
}
