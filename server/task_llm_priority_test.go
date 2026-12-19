package server

import (
	"testing"
)

// TestLLMPriorityOrder 验证优先级顺序：任务覆盖 → 任务链 → agent 绑定 → 全局。
//
// 这个测试锁的是「读代码就能看出顺序」的部分：current() 里的 if 顺序。
// 用源码断言而不是跑 DB —— 顺序是结构性约定，跑 DB 反而看不清。
func TestLLMPriorityOrder(t *testing.T) {
	src := mustReadFile(t, "task_llm.go")

	// current() 里四层的出现顺序
	idxOverride := indexOf(src, "taskOverrideProfile(r.agentKey, curTID)")
	idxChain := indexOf(src, "if len(pt.LLMProfileIDs) > 0 {")
	idxBound := indexOf(src, "agentBoundProfile(r.agentKey)")
	idxGlobal := indexOf(src, "r.s.globalProvider()")

	if idxOverride < 0 || idxChain < 0 || idxBound < 0 || idxGlobal < 0 {
		t.Fatalf("四层里有没找到的: override=%d chain=%d bound=%d global=%d",
			idxOverride, idxChain, idxBound, idxGlobal)
	}
	if !(idxOverride < idxChain) {
		t.Errorf("任务覆盖(%d) 应排在任务链(%d) 之前", idxOverride, idxChain)
	}
	if !(idxChain < idxBound) {
		t.Errorf("任务链(%d) 应排在 agent 绑定(%d) 之前 —— 这是本轮的修改点", idxChain, idxBound)
	}
	if !(idxBound < idxGlobal) {
		t.Errorf("agent 绑定(%d) 应排在全局(%d) 之前", idxBound, idxGlobal)
	}
}

// TestNoAgentBindingProviderLeft 确认旧的单层函数已清理干净。
func TestNoAgentBindingProviderLeft(t *testing.T) {
	src := mustReadFile(t, "task_llm.go")
	if indexOf(src, "func (s *Server) agentBindingProvider(") >= 0 {
		t.Error("agentBindingProvider 应该已删除（被 taskOverrideProfile + agentBoundProfile 取代）")
	}
}
