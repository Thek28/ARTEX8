package db

import (
	"testing"
)

// TestRewindLastUserTurn 验证「撤回最后一条用户消息」的语义。
//
// 场景：用户发了两条消息，每条后面都有模型回答与工具调用。撤回一次应该
// 只退掉第二条及其之后的全部内容，第一条完整保留。
func TestRewindLastUserTurn(t *testing.T) {
	pg, err := Open(testDSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	conv, err := pg.CreateConversation("worker", "rewind test", nil)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	t.Cleanup(func() { _ = pg.DeleteConversation(conv.ID) })

	appendAct := func(kind, summary, detail string) int64 {
		var id int64
		if err := pg.QueryRow(`
INSERT INTO conversation_activities(conversation_id, worker, kind, summary, detail)
VALUES ($1,'worker',$2,$3,$4) RETURNING id`, conv.ID, kind, summary, detail).Scan(&id); err != nil {
			t.Fatalf("append %s: %v", kind, err)
		}
		return id
	}

	// 第一轮
	firstUser := appendAct("user", "第一条消息", "第一条消息")
	firstReply := appendAct("result", "第一条回答", "第一条回答正文")
	// 第二轮
	secondUser := appendAct("user", "第二条消息", "第二条消息")
	secondTool := appendAct("tool_use", "调了个工具", "{}")
	secondReply := appendAct("result", "第二条回答", "第二条回答正文")

	res, err := pg.RewindLastUserTurn(conv.ID)
	if err != nil {
		t.Fatalf("RewindLastUserTurn: %v", err)
	}
	if res == nil {
		t.Fatal("应当撤回一条消息，返回 nil")
	}
	if res.Message != "第二条消息" {
		t.Fatalf("撤回的正文不对: %q", res.Message)
	}
	if res.SeqFrom != secondUser {
		t.Fatalf("seq_from=%d，应为 %d", res.SeqFrom, secondUser)
	}
	if res.Deleted != 3 {
		t.Fatalf("应删 3 条（user+tool_use+result），实际 %d", res.Deleted)
	}

	// 第一条必须还在
	var n int
	if err := pg.QueryRow(`SELECT count(*) FROM conversation_activities WHERE conversation_id=$1`, conv.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("剩余活动应为 2 条，实际 %d", n)
	}
	for _, id := range []int64{firstUser, firstReply} {
		var exist bool
		if err := pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM conversation_activities WHERE id=$1)`, id).Scan(&exist); err != nil {
			t.Fatal(err)
		}
		if !exist {
			t.Fatalf("第一轮的活动 %d 不该被删", id)
		}
	}
	for _, id := range []int64{secondUser, secondTool, secondReply} {
		var exist bool
		if err := pg.QueryRow(`SELECT EXISTS(SELECT 1 FROM conversation_activities WHERE id=$1)`, id).Scan(&exist); err != nil {
			t.Fatal(err)
		}
		if exist {
			t.Fatalf("第二轮的活动 %d 应已删除", id)
		}
	}

	// 再撤一次：退掉第一条
	res2, err := pg.RewindLastUserTurn(conv.ID)
	if err != nil {
		t.Fatalf("第二次撤回: %v", err)
	}
	if res2 == nil || res2.Message != "第一条消息" {
		t.Fatalf("第二次应撤回「第一条消息」，得到 %+v", res2)
	}
	if n2, _ := pg.CountActivities(conv.ID); n2 != 0 {
		t.Fatalf("两次撤回后应为空，实际 %d 条", n2)
	}

	// 空会话再撤：应返回 nil 而不是报错
	res3, err := pg.RewindLastUserTurn(conv.ID)
	if err != nil {
		t.Fatalf("空会话撤回不该报错: %v", err)
	}
	if res3 != nil {
		t.Fatalf("空会话应返回 nil，得到 %+v", res3)
	}
}

// TestRewindParsesAttachmentMessage 验证带附件的消息：Detail 是 JSON，
// 撤回时应解出 text 与 attachments 两组数据。
func TestRewindParsesAttachmentMessage(t *testing.T) {
	pg, err := Open(testDSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	conv, err := pg.CreateConversation("worker", "rewind attach", nil)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	t.Cleanup(func() { _ = pg.DeleteConversation(conv.ID) })

	detail := `{"text":"看这个文件","attachments":[{"path":"a.png","name":"a.png","size":123,"type":"image/png"}]}`
	if _, err := pg.AppendConvActivity(conv.ID, Activity{
		Worker: "worker", Kind: "user", Summary: "看这个文件", Detail: detail,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := pg.RewindLastUserTurn(conv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res == nil {
		t.Fatal("应撤回一条")
	}
	if res.Message != "看这个文件" {
		t.Fatalf("正文应为「看这个文件」，实际 %q", res.Message)
	}
	if len(res.Attachments) != 1 {
		t.Fatalf("应解析出 1 个附件，实际 %d", len(res.Attachments))
	}
	if res.Attachments[0].Path != "a.png" || res.Attachments[0].Size != 123 {
		t.Fatalf("附件字段不对: %+v", res.Attachments[0])
	}
}
