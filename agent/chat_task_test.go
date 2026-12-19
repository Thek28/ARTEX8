package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	actool "github.com/Autumn-27/norma/tool"
)

func toolNamed(tools []actool.CoreTool, name string) actool.CoreTool {
	for _, t := range tools {
		if t.Name() == name {
			return t
		}
	}
	return nil
}

// 任务绑定（触发式专家）必须能落库：per-task ToolSet 上的 record_fact 绑着探索图，
// 写进去要真出一条 fact 节点。
//
// 回归背景：专家运行走的是会话链路，普通 Chat 只拿 SDK 默认工具 + 工具表注入的
// 「服务器级空副本」，所有落库工具一律回「需要任务上下文」——实测漏洞利用专家只能把
// 结论写在对话里（"I can't record_fact because I'm not in task context"）。
func TestChatTaskBindingEnablesGraphWrites(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	expID, err := d.CreateExploration("chat-task-binding-test", "验证绑定会话能落库")
	if err != nil {
		t.Fatal(err)
	}
	defer d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) //nolint:errcheck
	store := d.Exploration(expID)

	// 1) 未绑定（人工对话）：基础工具里没有 per-task 的落库工具。
	if toolNamed(chatTaskTools("exploit", nil), "record_fact") != nil {
		t.Fatal("未绑定的会话不该带 per-task 的 record_fact")
	}

	// 2) 已绑定：record_fact 在，且能把事实写进这个任务的探索图。
	bound := chatTaskTools("exploit", &TaskBinding{Store: store, Assets: d.Assets()})
	tool := toolNamed(bound, "record_fact")
	if tool == nil {
		t.Fatal("绑定的会话必须带 record_fact（否则专家写不回任务）")
	}
	res, err := tool.Call(context.Background(), json.RawMessage(
		`{"summary":"chat-binding-fact","detail":"bound-task-write","evidence":"unit test","confidence":"observed"}`), nil)
	if err != nil {
		t.Fatalf("record_fact Call: %v", err)
	}
	if res.IsError {
		t.Fatalf("绑定后的 record_fact 不该报错: %s", res.Flatten())
	}
	facts, err := store.ListByKind("fact", 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range facts {
		if strings.Contains(string(n.Payload), "chat-binding-fact") {
			found = true
		}
	}
	if !found {
		t.Fatalf("事实没有写进探索图（%d 条 fact 里找不到 chat-binding-fact）", len(facts))
	}
}

// 未绑定时落库工具必须【明确拒绝】而不是悄悄写坏数据——工具表给不在任务里的 agent
// 注入的就是这种空副本。
func TestChatTaskToolsRefuseWithoutStore(t *testing.T) {
	refuse := NewToolSet(nil, "exploit").recordFact()
	res, err := refuse.Call(context.Background(), json.RawMessage(`{"summary":"x"}`), nil)
	if err != nil {
		t.Fatalf("unexpected transport error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "任务上下文") {
		t.Fatalf("want the explanatory refusal, got IsError=%v %q", res.IsError, res.Flatten())
	}
}

// 任务绑定的会话还要在系统提示里被【明确告知】结论要落库：只把工具放出来不够——模型
// 有"这是聊天"的惯性，实测会把结论全写进回复正文（"I can't record_fact because I'm
// not in task context…"就是那次的现象）。
func TestTaskBindingSystemNote(t *testing.T) {
	note := taskBindingNote(581)
	if !strings.Contains(note, "#581") || !strings.Contains(note, "record_fact") {
		t.Fatalf("绑定提示必须点明任务号与落库工具: %q", note)
	}
}
