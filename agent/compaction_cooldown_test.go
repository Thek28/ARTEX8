package agent

import (
	"testing"
	"time"
)

// 压缩失败冷却：连续失败达到阈值 → 进入冷却 → 冷却期内 minor/major 直接跳过。
func TestCompactionCooldownLifecycle(t *testing.T) {
	resetCompactionState()
	if compactionCooling() {
		t.Fatal("初始状态不该在冷却")
	}
	for i := 0; i < compactionFailThreshold-1; i++ {
		noteCompactionFailure()
	}
	if compactionCooling() {
		t.Fatalf("失败 %d 次（未达阈值）不该冷却", compactionFailThreshold-1)
	}
	noteCompactionFailure() // 达到阈值
	if !compactionCooling() {
		t.Fatal("达到阈值应进入冷却")
	}
	// 成功一次清空计数（冷却仍然生效，等时间过去）
	noteCompactionSuccess()
	if !compactionCooling() {
		t.Fatal("冷却期内成功也不该立刻解除冷却")
	}
	// 手动把冷却时间拨到过去 → 解除
	compactionFailMu.Lock()
	compactionCooldUntil = time.Now().Add(-time.Second)
	compactionFailMu.Unlock()
	if compactionCooling() {
		t.Fatal("冷却到期后应解除")
	}
	resetCompactionState()
}

func resetCompactionState() {
	compactionFailMu.Lock()
	compactionFails = 0
	compactionCooldUntil = time.Time{}
	compactionFailMu.Unlock()
}
