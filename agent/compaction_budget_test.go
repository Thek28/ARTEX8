package agent

import (
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestEstTokensOrderOfMagnitude(t *testing.T) {
	cjk := strings.Repeat("中", 1000)
	if got := estTokens(cjk); got < 900 || got > 1200 {
		t.Fatalf("CJK 估算偏差过大: %d", got)
	}
	ascii := strings.Repeat("a", 4000)
	if got := estTokens(ascii); got < 1200 || got > 1600 {
		t.Fatalf("ASCII 估算偏差过大: %d", got)
	}
}

func TestChunkInt64(t *testing.T) {
	var xs []int64
	for i := 0; i < 250; i++ {
		xs = append(xs, int64(i))
	}
	got := chunkInt64(xs, 120)
	if len(got) != 3 {
		t.Fatalf("应切成 3 块，实际 %d", len(got))
	}
	if len(got[0]) != 120 || len(got[2]) != 10 {
		t.Fatalf("切块大小不对: %d/%d", len(got[0]), len(got[2]))
	}
	if got[0][0] != 0 || got[2][9] != 249 {
		t.Fatal("切块顺序被破坏")
	}
}

func TestIsContextOverflowLocal(t *testing.T) {
	err := llm.IsContextOverflow(errLocalOverflow())
	if !err {
		t.Fatal("本地预算闸错误应被识别为上下文超限")
	}
}

func errLocalOverflow() error {
	return llm.ErrContextOverflowLocal
}
