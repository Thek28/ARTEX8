package agent

import (
	"testing"

	"github.com/Autumn-27/norma/harness"
)

// emptyRun 是「空手而归」的唯一判据，误判会白重跑一条意图，所以把边界都钉住。
func TestEmptyRunRule(t *testing.T) {
	cases := []struct {
		name   string
		reason harness.TerminalReason
		w      WriteCounts
		text   string
		want   bool
	}{
		{"正常收尾+无写入+无文字", harness.ReasonCompleted, WriteCounts{}, "", true},
		{"只有空白字符", harness.ReasonCompleted, WriteCounts{}, "  \n\t ", true},
		{"有文字就算有结论", harness.ReasonCompleted, WriteCounts{}, "端口全关。", false},
		{"写了事实", harness.ReasonCompleted, WriteCounts{Facts: 1}, "", false},
		{"写了资产", harness.ReasonCompleted, WriteCounts{Assets: 3}, "", false},
		{"撞步数上限不是空转", harness.ReasonMaxTurns, WriteCounts{}, "", false},
		{"超时不是空转", harness.ReasonTimeout, WriteCounts{}, "", false},
		{"模型错误另算", harness.ReasonModelError, WriteCounts{}, "", false},
	}
	for _, c := range cases {
		if got := emptyRun(c.reason, c.w, c.text); got != c.want {
			t.Errorf("%s: emptyRun=%v want %v", c.name, got, c.want)
		}
	}
}
