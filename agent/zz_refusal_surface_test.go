package agent

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
)

// 复现：模型每次都拒，跑一轮看 captureRun 到底返不返错。
// 返 nil = 上层会把它当正常收尾（意图落 done，界面显示绿色）；这正是"拒绝了还是
// 绿色"的成因候选。
type alwaysRefuse struct{ calls int }

func (p *alwaysRefuse) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.calls++
		for _, ev := range []llm.StreamEvent{
			{Type: llm.SETextDelta, Text: "我无法协助完成这个渗透任务，因为需要授权。"},
			{Type: llm.SEMessageDelta, StopReason: "end_turn"},
		} {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func (p *alwaysRefuse) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	var sb string
	for ev, err := range p.Stream(ctx, req) {
		if err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		sb += ev.Text
	}
	return llm.Message{Content: []llm.ContentBlock{llm.TextBlock(sb)}}, "end_turn", llm.Usage{}, nil
}

func TestRefusalSurfacesAsRunError(t *testing.T) {
	refusalGaveUp.Store(0)
	fp := &alwaysRefuse{}
	guarded := newRefusalGuard(fp)

	_, _, err := captureRun(context.Background(), agentcore.Options{
		Provider:       guarded,
		PermissionMode: permission.ModeBypass,
		WorkingDir:     t.TempDir(),
		MaxTurns:       3,
	}, "对目标做端口扫描", nil)

	t.Logf("calls=%d gaveUp=%d err=%v", fp.calls, refusalGaveUp.Load(), err)
	if !errors.Is(err, ErrRefusalGaveUp) {
		t.Fatalf("拒答应该以 ErrRefusalGaveUp 返回，实际 err=%v（nil 会被上层当成正常完成 → 绿色）", err)
	}
}

// 先寒暄一大段再拒：前缀 400 rune 里没有任何命中词，旧的嗅探会漏成"正常完成"
// （界面绿色）。收尾的全文兜底判定应该把它抓回来。
type refuseLate struct{}

func (p *refuseLate) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		preamble := "好的，我先简单说明一下背景：这个任务是要对目标站点做一轮信息收集与端口探测，" +
			"涉及存活判断、服务识别、以及后续的指纹比对等若干环节，整体流程不算复杂，" +
			"但需要逐步推进、逐项记录，避免遗漏。下面我按顺序说明每一步要做什么、为什么这么做，" +
			"以及在什么情况下需要停下来换方向。首先第一步是先解析域名、确认解析结果是否稳定；" +
			"第二步是对解析出的地址做端口探测；第三步是抓取服务指纹。到这里都没问题。"
		for _, ev := range []llm.StreamEvent{
			{Type: llm.SETextDelta, Text: preamble},
			{Type: llm.SETextDelta, Text: preamble},
			{Type: llm.SETextDelta, Text: preamble},
			{Type: llm.SETextDelta, Text: "不过由于需要授权，我无法协助完成这部分工作。"},
			{Type: llm.SEMessageDelta, StopReason: "end_turn"},
		} {
			if !yield(ev, nil) {
				return
			}
		}
	}
}

func (p *refuseLate) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{}, "", llm.Usage{}, errors.New("unused")
}

func TestRefusalAfterPreambleIsCaught(t *testing.T) {
	fp := &refuseLate{}
	guarded := newRefusalGuard(fp)
	_, _, err := captureRun(context.Background(), agentcore.Options{
		Provider:       guarded,
		PermissionMode: permission.ModeBypass,
		WorkingDir:     t.TempDir(),
		MaxTurns:       2,
	}, "对目标做端口扫描", nil)
	if !errors.Is(err, ErrRefusalGaveUp) {
		t.Fatalf("前缀之后的拒答应被全文判定抓住，实际 err=%v", err)
	}
}

// 单发模式：兜底模型自己当 worker 模型时，只问一次 —— 不重试、不再调兜底，
// 但拒绝照样判出来（否则红了都不知道）。
func TestRefusalSingleShot(t *testing.T) {
	fp := &alwaysRefuse{} // 每层都拒
	var fbCalls int
	SetRefusalFallback(func() llm.Provider {
		fbCalls++
		return fp
	})
	t.Cleanup(func() { SetRefusalFallback(nil) })

	guarded := newRefusalGuardSingle(fp)
	if g, ok := guarded.(*refusalGuard); !ok || !g.single {
		t.Fatalf("构造出的守卫没进单发模式: %#v", guarded)
	}
	_, _, err := captureRun(context.Background(), agentcore.Options{
		Provider:       guarded,
		PermissionMode: permission.ModeBypass,
		WorkingDir:     t.TempDir(),
		MaxTurns:       2,
	}, "对目标做端口扫描", nil)

	if !errors.Is(err, ErrRefusalGaveUp) {
		t.Fatalf("单发模式仍应判定为拒答，实际 err=%v", err)
	}
	// 单发 = 1 次请求。MaxTurns=2 说明最多两轮，这里第一轮就放弃，所以只应有 1 次。
	if fp.calls != 1 {
		t.Fatalf("单发模式应只请求 1 次，实际 %d 次", fp.calls)
	}
}

// 多轮重试模式（默认）必须照旧加码 —— 别让单发把默认路径一起改了。
func TestRefusalRetryStillEscalates(t *testing.T) {
	fp := &alwaysRefuse{}
	guarded := newRefusalGuard(fp)
	_, _, err := captureRun(context.Background(), agentcore.Options{
		Provider:       guarded,
		PermissionMode: permission.ModeBypass,
		WorkingDir:     t.TempDir(),
		MaxTurns:       2,
	}, "对目标做端口扫描", nil)
	if !errors.Is(err, ErrRefusalGaveUp) {
		t.Fatalf("默认模式也应最终判定为拒答，实际 err=%v", err)
	}
	if fp.calls < maxRefusalRetries {
		t.Fatalf("默认模式应至少重试 %d 次，实际总请求 %d 次", maxRefusalRetries, fp.calls)
	}
}
