package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// RewindResult 是撤回一条用户消息后的结果。
type RewindResult struct {
	Message     string         // 被撤回的用户消息正文（附件消息里是 {"text":...} 解出来的 text）
	Attachments []RewindAttach // 该消息带的附件（没有则为空）
	Deleted     int            // 实际删掉的活动条数（含那条用户消息）
	SeqFrom     int64          // 被删区间的最小 id（用于前端判定回溯点）
}

// RewindAttach 是附件在撤回结果里的最小表示，字段名与前端 chatAttachment 对齐。
type RewindAttach struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
	Type string `json:"type"`
}

// RewindLastUserTurn 把会话退回到「最后一条用户消息发送之前」。
//
// 语义：删掉最后一条 kind='user' 的活动，以及它之后的所有活动（模型回答、
// 工具调用、usage 等）。保留更早的历史。返回被删消息的正文，让前端填回输入框。
//
// 为什么删「那条用户消息本身」而不是保留它：撤回的意图是「这条我发错了，重来」，
// 保留一个孤立的用户气泡再让用户重发一遍会产生重复记录；删掉后前端把正文填进
// 输入框，用户改完再发，历史里就只有一份。
//
// 返回 (nil, nil) 表示没有可撤回的用户消息（空会话）。
func (d *DB) RewindLastUserTurn(convID int64) (*RewindResult, error) {
	// 1) 定位最后一条用户消息
	var (
		lastID  int64
		summary string
		detail  string
	)
	err := d.QueryRow(`
SELECT id, COALESCE(summary,''), COALESCE(detail,'')
FROM conversation_activities
WHERE conversation_id=$1 AND kind='user'
ORDER BY id DESC LIMIT 1`, convID).Scan(&lastID, &summary, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("定位最后一条用户消息: %w", err)
	}

	res := &RewindResult{SeqFrom: lastID}

	// 2) 解析正文与附件
	//    带附件时 Detail 是 {"text":...,"attachments":[...]}，否则 Detail 就是全文。
	//    Detail 为空才退回 Summary（Summary 被截到 200 字，只在异常数据上用到）。
	res.Message, res.Attachments = parseUserActivityBody(detail, summary)

	// 3) 删除该消息及之后的一切
	tag, err := d.Exec(`DELETE FROM conversation_activities WHERE conversation_id=$1 AND id>=$2`, convID, lastID)
	if err != nil {
		return nil, fmt.Errorf("删除活动: %w", err)
	}
	if n, e := tag.RowsAffected(); e == nil {
		res.Deleted = int(n)
	}

	// 4) 会话时间戳往前推，避免列表里显示成「刚刚」
	_ = d.TouchConversation(convID)

	return res, nil
}

// parseUserActivityBody 从 Detail（可能是 JSON 或纯文本）里取出正文与附件。
func parseUserActivityBody(detail, summary string) (string, []RewindAttach) {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return summary, nil
	}
	// 附件消息的 Detail 是 JSON 对象；纯文本消息以普通字符开头，解析必然失败，
	// 直接当正文返回即可 —— 不做「看起来像 JSON 才解析」的猜测，省一次分支。
	if strings.HasPrefix(detail, "{") {
		var blob struct {
			Text        string         `json:"text"`
			Attachments []RewindAttach `json:"attachments"`
		}
		if err := json.Unmarshal([]byte(detail), &blob); err == nil {
			return blob.Text, blob.Attachments
		}
	}
	return detail, nil
}

// CountActivities 返回会话的活动条数，撤回后用来判断会话是否已经空了。
func (d *DB) CountActivities(convID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM conversation_activities WHERE conversation_id=$1`, convID).Scan(&n)
	return n, err
}

// CountUserTurns 返回会话里还剩几条用户消息（撤回后用来决定 transcript 保留几轮）。
func (d *DB) CountUserTurns(convID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM conversation_activities WHERE conversation_id=$1 AND kind='user'`, convID).Scan(&n)
	return n, err
}
