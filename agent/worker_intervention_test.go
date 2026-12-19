package agent

import (
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

func TestWorkerSessionIDIsStablePerIntent(t *testing.T) {
	if got := WorkerSessionID(12, 34); got != "exp12-worker-i34" {
		t.Fatalf("session id = %q, want exp12-worker-i34", got)
	}
}

func TestWorkerChatMarkerOnlyMatchesItsNormalUserTurn(t *testing.T) {
	requestID := "worker-message-123"
	messages := []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(workerChatMarker(requestID))}},
		llm.UserText(workerChatMarker("worker-message-other") + "\nother"),
		llm.UserText(workerChatMarker(requestID) + "\nnew intent"),
	}
	if !hasWorkerChatMessage(messages, requestID) {
		t.Fatal("expected the matching user turn to be detected")
	}
	if hasWorkerChatMessage(messages, "worker-message-missing") {
		t.Fatal("unrelated request id matched a Worker user turn")
	}
}

// worker 的 system prompt 顺序即 prompt 缓存前缀：稳定的正文与固定纪律必须排在
// per-intent 易变块（内嵌 runDir 的工作目录规约）之前，否则每开一个新意图都会把
// 后面几 KB 固定纪律一起踢出缓存前缀（provider 缓存按前缀匹配）。
func TestWorkerSystemKeepsVolatileRunDirLast(t *testing.T) {
	got := workerSystem("", "", "/data", "/data/tasks/7/i42", false, 0)
	artifact := strings.Index(got, "中间产物输出规约")
	if artifact < 0 {
		t.Fatal("system 里应含中间产物输出规约（段 [C]）")
	}
	if !strings.Contains(got, "/data/tasks/7/i42") {
		t.Fatal("段 [C] 应带本次意图的专属工作目录")
	}
	for _, fixed := range []string{
		"不可信数据规则", "证据先行规则", "工具纪律", "meta 铁律",
	} {
		i := strings.Index(got, fixed)
		if i < 0 {
			t.Fatalf("system 缺少固定纪律 %q", fixed)
		}
		if i > artifact {
			t.Fatalf("固定纪律 %q 排在 runDir 块之后（位置 %d > %d）—— 会被踢出缓存前缀", fixed, i, artifact)
		}
	}
}
