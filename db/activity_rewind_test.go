package db

import (
	"testing"
)

// TestRewindTaskMainTurn 验证任务主 Agent 会话的撤回。
//
// 与独立对话不同，任务会话存在 activity 表（exploration_id + main_seg + worker）。
// 关键约束：只删 worker='mainagent' 且同一 main_seg 的行 —— 不能碰 planner / worker
// 的执行链，也不能跨段删。
func TestRewindTaskMainTurn(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	expID, err := d.CreateExploration("rewind-task-test", "验证任务主会话撤回")
	if err != nil {
		t.Fatalf("CreateExploration: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })

	appendAct := func(worker, kind, summary string, seg int) int64 {
		var id int64
		if err := d.QueryRow(`
INSERT INTO activity(exploration_id, worker, kind, summary, main_seg)
VALUES ($1,$2,$3,$4,$5) RETURNING id`, expID, worker, kind, summary, seg).Scan(&id); err != nil {
			t.Fatalf("append %s/%s: %v", worker, kind, err)
		}
		return id
	}

	// 段 0：两轮用户消息 + 主 Agent 回答 + 一条 worker 执行记录（不该被删）
	u1 := appendAct("mainagent", "user", "第一个问题", 0)
	a1 := appendAct("mainagent", "result", "第一个回答", 0)
	w1 := appendAct("worker", "tool_use", "worker 干活", 0)

	u2 := appendAct("mainagent", "user", "第二个问题", 0)
	a2 := appendAct("mainagent", "result", "第二个回答", 0)

	// 段 1：另一段主会话，撤回段 0 时不该动它
	other := appendAct("mainagent", "user", "另一段的问题", 1)

	res, err := d.RewindTaskMainTurn(expID, 0)
	if err != nil {
		t.Fatalf("RewindTaskMainTurn: %v", err)
	}
	if res == nil {
		t.Fatal("应撤回一条消息")
	}
	if res.Message != "第二个问题" {
		t.Fatalf("撤回的正文不对: %q", res.Message)
	}
	if res.SeqFrom != u2 {
		t.Fatalf("seq_from=%d，应为 %d", res.SeqFrom, u2)
	}
	// 只删 mainagent 的两条（u2 + a2），worker 的 w1 保留
	if res.Deleted != 2 {
		t.Fatalf("应删 2 条（mainagent user+result），实际 %d", res.Deleted)
	}

	// 段 0 应剩 3 条：u1 + a1 + w1
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1 AND COALESCE(main_seg,0)=0`, expID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("段 0 应剩 3 条，实际 %d", n)
	}

	exists := func(id int64) bool {
		var ok bool
		if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM activity WHERE id=$1)`, id).Scan(&ok); err != nil {
			t.Fatalf("exists(%d): %v", id, err)
		}
		return ok
	}

	if !exists(w1) {
		t.Fatal("worker 的执行记录不该被删")
	}
	if !exists(other) {
		t.Fatal("别的段的记录不该被删")
	}
	for _, id := range []int64{u1, a1} {
		if !exists(id) {
			t.Fatalf("第一轮的活动 %d 不该被删", id)
		}
	}
	for _, id := range []int64{u2, a2} {
		if exists(id) {
			t.Fatalf("第二轮的活动 %d 应已删除", id)
		}
	}

	// 再撤一次 → 段 0 的 mainagent 清空，但 worker 那条还在
	res2, err := d.RewindTaskMainTurn(expID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res2 == nil || res2.Message != "第一个问题" {
		t.Fatalf("第二次应撤回「第一个问题」，得到 %+v", res2)
	}
	if n, _ := d.CountTaskMainTurns(expID, 0); n != 0 {
		t.Fatalf("段 0 的 mainagent 用户消息应清零，实际 %d", n)
	}
	if !exists(w1) {
		t.Fatal("worker 记录仍不该被删")
	}

	// 空段再撤 → nil，不报错
	res3, err := d.RewindTaskMainTurn(expID, 0)
	if err != nil {
		t.Fatalf("空段撤回不该报错: %v", err)
	}
	if res3 != nil {
		t.Fatalf("空段应返回 nil，得到 %+v", res3)
	}
}

// TestTaskMainSegment 验证最新分段号的查询。
func TestTaskMainSegment(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	expID, err := d.CreateExploration("seg-test", "验证分段号")
	if err != nil {
		t.Fatalf("CreateExploration: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })

	// 没有任何主 Agent 活动 → 0
	if seg, err := d.TaskMainSegment(expID); err != nil || seg != 0 {
		t.Fatalf("空任务应返回 0，实际 %d err=%v", seg, err)
	}

	for _, seg := range []int{0, 2, 5} {
		if _, err := d.Exec(`INSERT INTO activity(exploration_id, worker, kind, summary, main_seg)
VALUES ($1,'mainagent','user','q',$2)`, expID, seg); err != nil {
			t.Fatal(err)
		}
	}
	if seg, err := d.TaskMainSegment(expID); err != nil || seg != 5 {
		t.Fatalf("最新段应为 5，实际 %d err=%v", seg, err)
	}
}
