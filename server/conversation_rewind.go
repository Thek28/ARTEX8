package server

import (
	"log"
	"net/http"
)

// pgRewindConversation 把会话退回到「最后一条用户消息发送之前」。
//
// POST /api/conversations/{id}/rewind
//
// 返回被撤回的用户消息正文与附件，前端把正文填回输入框、附件挂回待发列表，
// 用户改完再发 —— 历史里不会留下半截对话。
//
// 会话正在回答时拒绝（409）：此时模型还在往 conversation_activities 里追加
// 步骤，先删后追加会让删掉的内容又长回来。前端可以先调 /stop 再撤回。
func (s *Server) pgRewindConversation(w http.ResponseWriter, r *http.Request) {
	pg, c, ok := s.convByID(w, r)
	if !ok {
		return
	}

	if s.chatBusy[s.convBusyKey(c.ID)] {
		writeErr(w, 409, "该会话正在回答，请先停止再撤回")
		return
	}

	res, err := pg.RewindLastUserTurn(c.ID)
	if err != nil {
		log.Printf("[conv %d] rewind failed: %v", c.ID, err)
		writeErr(w, 500, err.Error())
		return
	}
	if res == nil {
		writeErr(w, 400, "没有可撤回的消息")
		return
	}

	// 同步回退 SDK 的 transcript。不截的话下一次 Resume(sessionID) 会把被撤回的
	// 内容从 jsonl 里读回来，模型仍然"记得"—— 那是假撤回。
	//
	// 固定丢最后 1 轮（撤回一次就是退一轮），不按数据库的剩余条数算：活动表可能
	// 被清理过或跨段重建过，计数和 transcript 的轮数未必对得上，按计数"保留 N 轮"
	// 会把不该动的历史一起截掉（实际踩过：183 KB 被截到 1.4 KB）。
	if err := s.truncateConversationTranscript(c.ID, 1); err != nil {
		log.Printf("[conv %d] 回退 transcript 失败: %v", c.ID, err)
	}

	// 撤回后会话可能空了：把标题改回默认值，否则列表里还挂着一条并不存在的对话标题。
	if remaining, err := pg.CountUserTurns(c.ID); err == nil && remaining == 0 {
		_ = pg.RenameConversation(c.ID, "新对话")
	}

	writeJSON(w, 200, map[string]any{
		"message":     res.Message,
		"attachments": res.Attachments,
		"deleted":     res.Deleted,
		"seq_from":    res.SeqFrom,
	})
}
