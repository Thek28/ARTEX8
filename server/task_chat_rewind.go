package server

import (
	"log"
	"net/http"
	"strconv"
)

// taskChatRewind 把任务的主 Agent 会话退回到「最后一条用户消息之前」。
//
// POST /api/tasks/{id}/chat/rewind?seg=N
//
// 与独立对话的 /api/conversations/{id}/rewind 平行，但底层是两套存储：
//
//	独立对话 → conversation_activities + transcripts/conv-<id>.jsonl
//	任务会话 → activity(exploration_id, main_seg) + transcripts/exp<id>-main.jsonl
//
// 返回被撤回的消息正文与附件，前端填回输入框。正在回答时拒绝（409）：此时主 Agent
// 还在往 activity 里追加步骤，先删后追加会让删掉的内容长回来。
func (s *Server) taskChatRewind(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "no active task")
		return
	}
	if s.chatBusy[t.ID] {
		writeErr(w, 409, "主 Agent 正在回答，请先停止再撤回")
		return
	}

	// seg 缺省取最新段，与 chat 的缺省行为一致。
	mainSeg := 0
	if v := r.URL.Query().Get("seg"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			mainSeg = n
		}
	} else if n, err := s.m.pg.TaskMainSegment(t.ExpID); err == nil {
		mainSeg = n
	}

	taskID, err := strconv.ParseInt(t.ID, 10, 64)
	if err != nil {
		writeErr(w, 400, "任务 ID 非法")
		return
	}
	_ = taskID

	res, err := s.m.pg.RewindTaskMainTurn(t.ExpID, mainSeg)
	if err != nil {
		log.Printf("[task %s] rewind main chat failed: %v", t.ID, err)
		writeErr(w, 500, err.Error())
		return
	}
	if res == nil {
		writeErr(w, 400, "这一段里没有可撤回的消息")
		return
	}

	// 同步回退 transcript，否则下一次 Resume 会把被撤回的内容读回来。
	// 固定丢最后 1 轮 —— 理由见 conversation_transcript_rewind.go 的 dropLastTurns。
	if err := s.truncateTaskTranscript(t.ExpID, 1); err != nil {
		log.Printf("[task %s] 回退 transcript 失败: %v", t.ID, err)
	}

	writeJSON(w, 200, map[string]any{
		"message":     res.Message,
		"attachments": res.Attachments,
		"deleted":     res.Deleted,
		"seq_from":    res.SeqFrom,
		"seg":         mainSeg,
	})
}
