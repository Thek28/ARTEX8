package agent

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 配置 2 次/秒时，连续 6 次等待至少要花 ~2 秒（第 1、2 次立刻，第 3 次等 0.5s，依此类推）。
func TestRequestLimiter_PerSecond(t *testing.T) {
	l := &RequestLimiter{}
	if err := l.configure(2, 0); err != nil {
		t.Fatalf("configure: %v", err)
	}
	start := time.Now()
	for i := 0; i < 6; i++ {
		if err := l.wait(context.Background()); err != nil {
			t.Fatalf("wait: %v", err)
		}
	}
	elapsed := time.Since(start)
	// 6 次请求、2/s 上限 → 至少需要 2 秒（第 5、6 次分别在 2.0s / 2.5s 之后）
	if elapsed < 1900*time.Millisecond {
		t.Fatalf("限速没生效，6 次只用了 %v", elapsed)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("限速过严，用了 %v", elapsed)
	}
	t.Logf("6 次用了 %v（预期 ≥2s）", elapsed)
}

// 并发下不能超发：4 个 goroutine 共 4 次，1/s 上限 → 至少 3 秒。
func TestRequestLimiter_ConcurrentNoOverbook(t *testing.T) {
	l := &RequestLimiter{}
	_ = l.configure(1, 0)
	var wg sync.WaitGroup
	var maxSeen int64
	start := time.Now()
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = l.wait(context.Background())
			atomic.AddInt64(&maxSeen, 1)
		}()
	}
	wg.Wait()
	elapsed := time.Since(start)
	if elapsed < 2900*time.Millisecond {
		t.Fatalf("并发超发，4 次只用了 %v", elapsed)
	}
	t.Logf("4 次并发用了 %v（预期 ≥3s）", elapsed)
}

// 未配置限速时不该有任何延迟。
func TestRequestLimiter_Disabled(t *testing.T) {
	l := &RequestLimiter{}
	_ = l.configure(0, 0)
	start := time.Now()
	for i := 0; i < 100; i++ {
		_ = l.wait(context.Background())
	}
	if d := time.Since(start); d > 200*time.Millisecond {
		t.Fatalf("未配置限速却有延迟: %v", d)
	}
}

// ctx 取消时立刻返回。
func TestRequestLimiter_Cancel(t *testing.T) {
	l := &RequestLimiter{}
	_ = l.configure(0.5, 0) // 0.5/s → 每 2 秒一次
	_ = l.wait(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := l.wait(ctx)
	if err == nil {
		t.Fatal("应该返回 ctx 错误")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Fatalf("取消不够快: %v", d)
	}
}
