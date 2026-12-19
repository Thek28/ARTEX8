package intercept

import (
	"context"
	"errors"
	"testing"
	"time"
)

// 第一次返回非法动作，第二次返回 allow —— 应该成功，且只调用两次。
func TestReviewWithRetry_RecoversAfterInvalidVerdict(t *testing.T) {
	calls := 0
	rv := func(ctx context.Context, profileID int64, prompt string, in ReviewInput) (Decision, error) {
		calls++
		if calls == 1 {
			return Decision{Action: "garbage"}, nil
		}
		return Decision{Action: "allow"}, nil
	}
	cfg := JudgeConfig{RetryCount: 3, RetryIntervalMS: 1, TimeoutSeconds: 5}
	out, err := reviewWithRetry(context.Background(), cfg, rv, ReviewInput{})
	if err != nil {
		t.Fatalf("应该成功，却报错: %v", err)
	}
	if out.Action != "allow" {
		t.Fatalf("应该 allow，实际 %q", out.Action)
	}
	if calls != 2 {
		t.Fatalf("应该调用 2 次，实际 %d 次", calls)
	}
}

// 每次都是 error —— 应该跑满 (RetryCount+1) 次后返回最后一次错误。
func TestReviewWithRetry_ExhaustsRetries(t *testing.T) {
	calls := 0
	rv := func(ctx context.Context, profileID int64, prompt string, in ReviewInput) (Decision, error) {
		calls++
		return Decision{}, errors.New("boom")
	}
	cfg := JudgeConfig{RetryCount: 2, RetryIntervalMS: 1}
	_, err := reviewWithRetry(context.Background(), cfg, rv, ReviewInput{})
	if err == nil {
		t.Fatal("应该返回错误")
	}
	if calls != 3 {
		t.Fatalf("RetryCount=2 应该尝试 3 次，实际 %d 次", calls)
	}
}

// RetryCount=0 —— 不重试，一次失败就返回。
func TestReviewWithRetry_NoRetry(t *testing.T) {
	calls := 0
	rv := func(ctx context.Context, profileID int64, prompt string, in ReviewInput) (Decision, error) {
		calls++
		return Decision{}, errors.New("boom")
	}
	cfg := JudgeConfig{RetryCount: 0}
	_, _ = reviewWithRetry(context.Background(), cfg, rv, ReviewInput{})
	if calls != 1 {
		t.Fatalf("RetryCount=0 应该只尝试 1 次，实际 %d 次", calls)
	}
}

// ctx 取消时立刻返回，不再重试。
func TestReviewWithRetry_CtxCancel(t *testing.T) {
	calls := 0
	rv := func(ctx context.Context, profileID int64, prompt string, in ReviewInput) (Decision, error) {
		calls++
		return Decision{}, errors.New("boom")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg := JudgeConfig{RetryCount: 5, RetryIntervalMS: 1}
	_, err := reviewWithRetry(ctx, cfg, rv, ReviewInput{})
	if err == nil {
		t.Fatal("应该返回 ctx 错误")
	}
	if calls != 0 {
		t.Fatalf("ctx 已取消不应发起调用，实际 %d 次", calls)
	}
	_ = time.Second
}
