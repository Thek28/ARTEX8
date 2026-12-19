package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

// frontier 硬上限判定(纯函数):open 计数达到 MaxOpenIntents 即满。
func TestFrontierFull(t *testing.T) {
	if MaxOpenIntents != 8 {
		t.Fatalf("MaxOpenIntents=%d, want 8(红日 3 R2 修复契约:frontier 硬上限 8 open)", MaxOpenIntents)
	}
	for _, tc := range []struct {
		open int
		want bool
	}{
		{0, false}, {1, false}, {MaxOpenIntents - 1, false},
		{MaxOpenIntents, true}, {MaxOpenIntents + 5, true}, {36, true},
	} {
		if got := FrontierFull(tc.open); got != tc.want {
			t.Errorf("FrontierFull(%d)=%v, want %v", tc.open, got, tc.want)
		}
	}
}

// capFrontierTools 必须把 add_intent 包上门卫、追加 cancel_intent,其余工具原样。
func TestCapFrontierToolsWrapsAddIntentAndAppendsCancel(t *testing.T) {
	ts := NewToolSet(nil, "planner")
	base := ts.PlannerTools()
	out := ts.capFrontierTools(base)
	if len(out) != len(base)+1 {
		t.Fatalf("capFrontierTools len=%d, want %d(+cancel_intent)", len(out), len(base)+1)
	}
	var wrapped, hasCancel bool
	for _, tool := range out {
		switch tool.Name() {
		case "add_intent":
			if _, ok := tool.(*frontierCapTool); !ok {
				t.Fatal("add_intent 未被 frontierCapTool 包装")
			}
			wrapped = true
		case "cancel_intent":
			hasCancel = true
		}
	}
	if !wrapped || !hasCancel {
		t.Fatalf("wrapped=%v hasCancel=%v", wrapped, hasCancel)
	}
}

// nil store(如 toolcatalog 的 seed 构造)下门卫必须原样放行,不能 panic。
func TestFrontierCapToolPassesThroughWithNilStore(t *testing.T) {
	inner := &stubTool{name: "add_intent"}
	tool := &frontierCapTool{CoreTool: inner, ts: nil}
	if _, err := tool.Call(context.Background(), json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	if !inner.called {
		t.Fatal("nil store 时门卫未放行到内层工具")
	}
	if tool.Name() != "add_intent" {
		t.Fatalf("Name()=%q, want add_intent(身份必须委托)", tool.Name())
	}
}

// MainAgentTools 现在带 kill_work/cancel_intent;cancel_intent 的 schema 只要求 intent_id。
func TestMainAgentToolsIncludeKillAndCancel(t *testing.T) {
	ts := NewToolSet(nil, "human")
	var kill, cancel actool.CoreTool
	for _, tool := range ts.MainAgentTools() {
		switch tool.Name() {
		case "kill_work":
			kill = tool
		case "cancel_intent":
			cancel = tool
		}
	}
	if kill == nil || cancel == nil {
		t.Fatalf("kill_work=%v cancel_intent=%v, mainagent 必须同时绑定", kill != nil, cancel != nil)
	}
	if !strings.Contains(kill.Description(), "cancel_intent") || !strings.Contains(kill.Description(), "steer_work") {
		t.Fatal("kill_work 描述必须写明与 steer_work/cancel_intent 的区别")
	}
	if !strings.Contains(cancel.Description(), "kill_work") || !strings.Contains(cancel.Description(), "open") {
		t.Fatal("cancel_intent 描述必须写明只作废 open、与 kill_work 的区别")
	}
}

type stubTool struct {
	actool.CoreTool
	name   string
	called bool
}

func (s *stubTool) Name() string { return s.name }
func (s *stubTool) Call(context.Context, json.RawMessage, *actool.ToolContext) (actool.Result, error) {
	s.called = true
	return actool.Text("ok"), nil
}

// 意图预算必须按「活跃」判定，不能按「累计」。
//
// 客户真实案例：某任务累计派出 499 条意图（上限当时是 400），其中绝大部分
// 已是 done/stopped/exhausted，真正在流转的只有几十条，planner 却被永久
// 挡住，只能改用 steer_work 往在跑的 worker 里塞方向。这条测试锁住修复。
func TestIntentBudgetUsesActiveNotTotal(t *testing.T) {
	// 累计 499、活跃 49：不能拒（这正是修复前的误判）
	if r := IntentBudgetExceeded(49, 3); r != "" {
		t.Fatalf("活跃 49 / blocked 3 不该被拒，却返回: %s", r)
	}
	// 累计 499 也不该触发极端兜底
	if r := IntentTotalExceeded(499); r != "" {
		t.Fatalf("累计 499 不该触发极端兜底，却返回: %s", r)
	}
	// 活跃撞顶才拒
	if r := IntentBudgetExceeded(MaxActiveIntents, 0); r == "" {
		t.Fatal("活跃达到上限应拒绝")
	}
	// blocked 撞顶才拒
	if r := IntentBudgetExceeded(10, MaxFailedIntents); r == "" {
		t.Fatal("blocked 达到上限应拒绝")
	}
	// 累计的极端兜底仍然存在
	if r := IntentTotalExceeded(MaxTotalIntents); r == "" {
		t.Fatal("累计达到极端兜底应拒绝")
	}
	// 活跃上限必须比 frontier 的 open 上限宽松得多，否则等于没放开
	if MaxActiveIntents <= MaxOpenIntents {
		t.Fatalf("MaxActiveIntents(%d) 必须远大于 MaxOpenIntents(%d)", MaxActiveIntents, MaxOpenIntents)
	}
}
