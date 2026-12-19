package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Autumn-27/artex/db"
)

// 「专家」分组的数据源（GET /api/tasks/{id}/experts）：按 conversations.task_id
// 反查该任务下的触发式专家运行，并合成状态。覆盖三件事：
//  1. 只返回绑定到本任务的会话（别的任务、以及人工开的对话都不出现）；
//  2. 状态映射：busy→running、只有用户消息→pending、最后一条出错→blocked、正常收尾→done；
//  3. 展示名取 agents.name，取不到退回 agent_key（agent 被删也能显示）。
func TestTaskExpertsEndpoint(t *testing.T) {
	s, _ := newRetestServer(t)
	const taskID = int64(990001)
	const otherTask = int64(990002)

	var ids []int64
	t.Cleanup(func() {
		s.chatMu.Lock()
		clear(s.chatBusy)
		s.chatMu.Unlock()
		for _, id := range ids {
			_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id=$1`, id)
		}
	})
	mk := func(title string, task int64) int64 {
		c, err := s.m.pg.CreateTaskConversation("cloud", title, task)
		if err != nil {
			t.Fatal(err)
		}
		// 绑定要能读回来：运行侧靠 c.TaskID 决定要不要挂任务上下文（落库工具的前提）。
		if task > 0 {
			got, err := s.m.pg.GetConversation(c.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.TaskID == nil || *got.TaskID != task {
				t.Fatalf("会话 %d 的 task_id 没有落库/读回：%+v", c.ID, got.TaskID)
			}
		}
		ids = append(ids, c.ID)
		return c.ID
	}
	done := mk("finding 触发 · task#990001", taskID)
	busy := mk("工具触发 · add_credential · task#990001", taskID)
	pending := mk("目标触发 · task#990001", taskID)
	failed := mk("超时触发 · task#990001", taskID)
	other := mk("finding 触发 · task#990002", otherTask)
	unbound, err := s.m.pg.CreateConversation("cloud", "人工对话（不绑定任务）", nil)
	if err != nil {
		t.Fatal(err)
	}
	ids = append(ids, unbound.ID)

	app := func(conv int64, kind string, isErr bool) {
		if _, err := s.m.pg.AppendConvActivity(conv, db.Activity{Worker: "cloud", Kind: kind, IsError: isErr}); err != nil {
			t.Fatal(err)
		}
	}
	app(done, "user", false)
	app(done, "result", false)
	app(busy, "user", false) // 正在跑：只落了一条用户消息
	app(pending, "user", false)
	app(failed, "user", false)
	app(failed, "result", true)
	app(other, "result", false)

	s.chatMu.Lock()
	s.chatBusy[s.convBusyKey(busy)] = true
	s.chatMu.Unlock()

	w := retestRequest(s.pgTaskExperts, http.MethodGet, taskID, "")
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	var body struct {
		Experts []struct {
			ID        int64  `json:"id"`
			AgentKey  string `json:"agent_key"`
			AgentName string `json:"agent_name"`
			Status    string `json:"status"`
		} `json:"experts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, e := range body.Experts {
		if e.AgentName == "" {
			t.Fatalf("expert %d 展示名为空（agents.name 缺失时应退回 agent_key）", e.ID)
		}
		got[e.ID] = e.Status
	}
	want := map[int64]string{done: "done", busy: "running", pending: "pending", failed: "blocked"}
	if len(got) != len(want) {
		t.Fatalf("本任务专家数=%d 期望=%d（got=%v）", len(got), len(want), got)
	}
	for id, status := range want {
		if got[id] != status {
			t.Fatalf("会话 %d 状态=%q 期望 %q", id, got[id], status)
		}
	}
	for _, absent := range []int64{other, unbound.ID} {
		if _, ok := got[absent]; ok {
			t.Fatalf("会话 %d 不属于该任务，不该出现在结果里", absent)
		}
	}
}
