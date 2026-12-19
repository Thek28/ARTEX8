package server

import (
	"context"
	"testing"
	"time"
)

// 兜底钉死的生命周期：钉上去之后 TTL 内不重复钉，超过 TTL 视为可解绑。
func TestPlannerPinLifecycle(t *testing.T) {
	const tid int64 = 424242
	clearPlannerPin(tid)
	if _, ok := plannerPinAge(tid); ok {
		t.Fatal("初始状态不该有 pin")
	}
	markPlannerPin(tid)
	age, ok := plannerPinAge(tid)
	if !ok {
		t.Fatal("mark 之后应该能读到 pin")
	}
	if time.Since(age) > time.Second {
		t.Fatalf("pin 时间戳异常: %v", age)
	}
	clearPlannerPin(tid)
	if _, ok := plannerPinAge(tid); ok {
		t.Fatal("clear 之后不该再有 pin")
	}
}

// 字符串任务号要能映射到 pin 记录（engine 侧 Task.ID 是字符串）。
func TestPlannerPinFromStringID(t *testing.T) {
	clearPlannerPin(7)
	markPlannerPinStr("7")
	if _, ok := plannerPinAgeStr("7"); !ok {
		t.Fatal("字符串任务号应能查到 pin")
	}
	// 非数字任务号不写 pin，也不该 panic
	markPlannerPinStr("t-acme-web")
	clearPlannerPin(7)
}

// runLLMRecoveryOnce 在没有数据库时应当安全返回。
func TestLLMRecoveryNoDBIsSafe(t *testing.T) {
	s := &Server{}
	s.runLLMRecoveryOnce() // 不应 panic
	_ = context.Background()
}
