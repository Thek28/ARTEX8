package db

import (
	"testing"
)

// step_index 必须是 0 或正数（0 = 第 1 步）。
func TestNormalizeTrafficRefsStepIndex(t *testing.T) {
	// 负数拒绝
	_, err := NormalizeTrafficRefs([]TrafficRef{{TrafficID: "t1", StepIndex: -1}})
	if err == nil {
		t.Error("负数 step_index 应该被拒绝")
	}

	// 0 和正数接受
	for _, n := range []int{0, 1, 5} {
		refs, err := NormalizeTrafficRefs([]TrafficRef{{TrafficID: "t1", StepIndex: n}})
		if err != nil {
			t.Errorf("step_index=%d 应该合法: %v", n, err)
		}
		if len(refs) != 1 || refs[0].StepIndex != n {
			t.Errorf("step_index=%d 没保留: %+v", n, refs)
		}
	}

	// 默认 role 填充仍然生效
	refs, err := NormalizeTrafficRefs([]TrafficRef{{TrafficID: "t2"}})
	if err != nil {
		t.Fatalf("无 role 应默认 supporting: %v", err)
	}
	if refs[0].Role != "supporting" {
		t.Errorf("role 默认值不对: %q", refs[0].Role)
	}
}

// stepIndexArg 把 int 转成可空列值。
func TestStepIndexArg(t *testing.T) {
	if got := stepIndexArg(-1); got != nil {
		t.Errorf("负数应转 nil，实际 %v", got)
	}
	for _, n := range []int{0, 3, 9} {
		if got := stepIndexArg(n); got != n {
			t.Errorf("stepIndexArg(%d) = %v", n, got)
		}
	}
}
