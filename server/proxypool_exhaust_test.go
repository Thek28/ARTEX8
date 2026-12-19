package server

import (
	"testing"
	"time"
)

// 节点池耗尽判定：轮完一圈（= 节点数）才告警，且同一轮只告一次。
func TestNoteBanRotate(t *testing.T) {
	resetBanRotate()

	const nodes = 3
	// 前两次不告警
	for i := 1; i < nodes; i++ {
		ex, cnt := noteBanRotate(nodes)
		if ex {
			t.Fatalf("第 %d 次不该判定耗尽（节点数 %d）", i, nodes)
		}
		if cnt != i {
			t.Errorf("第 %d 次计数 = %d", i, cnt)
		}
	}
	// 第 nodes 次告警
	ex, cnt := noteBanRotate(nodes)
	if !ex || cnt != nodes {
		t.Errorf("第 %d 次应判定耗尽，got exhausted=%v count=%d", nodes, ex, cnt)
	}
	// 同一轮不重复告警
	ex2, _ := noteBanRotate(nodes)
	if ex2 {
		t.Error("同一轮不该重复告警")
	}
}

// 窗口过期后重新计时。
func TestNoteBanRotate_WindowReset(t *testing.T) {
	resetBanRotate()

	// 人为把 since 挪到窗口之外
	noteBanRotate(3)
	banRotate.mu.Lock()
	banRotate.since = time.Now().Add(-banRotateWindow - time.Minute)
	banRotate.mu.Unlock()

	ex, cnt := noteBanRotate(3)
	if ex {
		t.Error("窗口过期后不该立刻判定耗尽")
	}
	if cnt != 1 {
		t.Errorf("窗口过期后计数应重置为 1，got %d", cnt)
	}
}

// 主动操作（启用/切节点等）会清零。
func TestResetBanRotate(t *testing.T) {
	resetBanRotate()
	noteBanRotate(2)
	noteBanRotate(2)

	resetBanRotate()

	ex, cnt := noteBanRotate(2)
	if ex || cnt != 1 {
		t.Errorf("重置后应从头计数，got exhausted=%v count=%d", ex, cnt)
	}
}

// 节点数为 0 时不该判定耗尽（避免除零/误报）。
func TestNoteBanRotate_NoNodes(t *testing.T) {
	resetBanRotate()
	for i := 0; i < 10; i++ {
		if ex, _ := noteBanRotate(0); ex {
			t.Fatal("节点数为 0 时不该判定耗尽")
		}
	}
}
