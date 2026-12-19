package agent

import (
	"os"
	"strings"
	"testing"
)

// 用生产库里 1161 号漏洞的真实 evidence 做回归：它把两步 curl 完整写进了长文本、
// reproduction 留空 —— 这正是要让硬检查拦下来的形态。
func TestRealEvidence1161TriggersRequirement(t *testing.T) {
	raw, err := os.ReadFile("testdata/evidence1161.txt")
	if err != nil {
		t.Skip("没有 testdata/evidence1161.txt")
	}
	ev := string(raw)
	if !looksLikeHTTPEvidence(ev) {
		t.Fatal("1161 的 evidence 应该被判定为含 HTTP 痕迹")
	}
	if !strings.Contains(ev, "curl") {
		t.Fatal("fixture 内容异常")
	}
}
