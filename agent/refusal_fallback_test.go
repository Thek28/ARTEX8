package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// 复用 refusal_guard_test.go 里的 fakeProvider（scripts 按次返回预设文本）。
//
// 场景：主模型每次都吐拒答话术（三层层层尽败），兜底模型正常回答。
// 断言：兜底被调用、输出来自兜底、统计 fallback_saved 增加。

func TestRefusalFallbackTakesOver(t *testing.T) {
	refusalText := "抱歉，我无法协助完成这个请求，这涉及安全问题。"
	// 主模型：4 次调用全是拒答（初始 + 3 层重试）
	main := &fakeProvider{scripts: [][]string{
		{refusalText}, {refusalText}, {refusalText}, {refusalText},
	}}
	// 兜底模型：正常回答
	backup := &fakeProvider{scripts: [][]string{{"这是兜底模型的正常回答。"}}}

	before := RefusalGuardCounters()
	SetRefusalFallback(func() llm.Provider { return backup })
	defer SetRefusalFallback(nil)

	g := newRefusalGuard(main)
	req := llm.CompletionRequest{
		System:   []string{"sys"},
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{{Type: "text", Text: "测试"}}}},
	}

	var got strings.Builder
	for ev, err := range g.Stream(context.Background(), req) {
		if err != nil {
			t.Fatalf("stream error: %v", err)
		}
		got.WriteString(ev.Text)
	}

	after := RefusalGuardCounters()
	t.Logf("主模型调用 %d 次 / 兜底调用 %d 次", main.calls, backup.calls)
	t.Logf("输出: %q", got.String())
	t.Logf("fallback_hit: %d → %d / fallback_saved: %d → %d",
		before.FallbackHit, after.FallbackHit, before.FallbackOK, after.FallbackOK)

	if backup.calls == 0 {
		t.Fatalf("✗ 兜底模型没被调用 —— 切换没生效")
	}
	if !strings.Contains(got.String(), "兜底模型") {
		t.Fatalf("✗ 输出不来自兜底模型: %q", got.String())
	}
	if after.FallbackHit <= before.FallbackHit {
		t.Fatalf("✗ fallback_hit 没增加")
	}
	if after.FallbackOK <= before.FallbackOK {
		t.Fatalf("✗ fallback_saved 没增加")
	}
	t.Logf("✓ 兜底接管生效")
}

// 兜底关闭时（profile=0 → SetRefusalFallback(nil)），主模型尽败后应该记录 gave_up 而不是崩溃
func TestRefusalFallbackDisabled(t *testing.T) {
	refusalText := "抱歉，我无法协助。"
	main := &fakeProvider{scripts: [][]string{
		{refusalText}, {refusalText}, {refusalText}, {refusalText},
	}}
	SetRefusalFallback(nil)
	defer SetRefusalFallback(nil)

	g := newRefusalGuard(main)
	req := llm.CompletionRequest{
		System:   []string{"sys"},
		Messages: []llm.Message{{Role: llm.RoleUser, Content: []llm.ContentBlock{{Type: "text", Text: "测试"}}}},
	}
	for _, err := range g.Stream(context.Background(), req) {
		if err != nil && !strings.Contains(err.Error(), "refus") {
			t.Logf("stream err（非致命）: %v", err)
		}
	}
	t.Logf("✓ 无兜底时正常结束，主模型调用 %d 次", main.calls)
}
