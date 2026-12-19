package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// RewindTaskMainTurn 把任务的主 Agent 会话退回到「最后一条用户消息之前」。
//
// 与独立对话的 RewindLastUserTurn 是两套存储：
//
//	独立对话  → conversation_activities（conversation_id）
//	任务会话  → activity（exploration_id + main_seg + worker='mainagent'）
//
// mainSeg 是主会话的分段号。一个任务可以有多段主会话（换目标、重开话题时递增），
// 每段有自己的 transcript 文件 exp<expID>-main.jsonl 里的 seg 字段。撤回必须限定
// 在调用方所在的那一段内，否则会把别的段的对话一起删掉。
//
// 返回 (nil, nil) 表示这一段里没有可撤回的用户消息。
func (d *DB) RewindTaskMainTurn(expID int64, mainSeg int) (*RewindResult, error) {
	var (
		lastID  int64
		summary string
		detail  string
	)
	err := d.QueryRow(`
SELECT id, COALESCE(summary,''), COALESCE(detail,'')
FROM activity
WHERE exploration_id=$1
  AND worker='mainagent'
  AND kind='user'
  AND COALESCE(main_seg,0)=$2
ORDER BY id DESC LIMIT 1`, expID, mainSeg).Scan(&lastID, &summary, &detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("定位任务主会话的最后一条用户消息: %w", err)
	}

	res := &RewindResult{SeqFrom: lastID}
	res.Message, res.Attachments = parseUserActivityBody(detail, summary)

	// 只删这一段里、这条之后（含）的主 Agent 活动。
	// 不删 planner / worker 的行 —— 那些属于任务执行链，与主 Agent 对话无关，
	// 混着删会把任务的执行记录打出一个洞。
	tag, err := d.Exec(`
DELETE FROM activity
WHERE exploration_id=$1
  AND worker='mainagent'
  AND COALESCE(main_seg,0)=$2
  AND id>=$3`, expID, mainSeg, lastID)
	if err != nil {
		return nil, fmt.Errorf("删除任务主会话活动: %w", err)
	}
	if n, e := tag.RowsAffected(); e == nil {
		res.Deleted = int(n)
	}
	return res, nil
}

// CountTaskMainTurns 返回任务某一段主会话里还剩几条用户消息（撤回后用来决定
// transcript 保留几轮）。
func (d *DB) CountTaskMainTurns(expID int64, mainSeg int) (int, error) {
	var n int
	err := d.QueryRow(`
SELECT count(*) FROM activity
WHERE exploration_id=$1 AND worker='mainagent' AND kind='user' AND COALESCE(main_seg,0)=$2`,
		expID, mainSeg).Scan(&n)
	return n, err
}

// TaskMainSegment 返回任务最新一段主会话的分段号，供不带 seg 的调用方兜底。
func (d *DB) TaskMainSegment(expID int64) (int, error) {
	var seg int
	err := d.QueryRow(`
SELECT COALESCE(MAX(main_seg),0) FROM activity WHERE exploration_id=$1 AND worker='mainagent'`, expID).Scan(&seg)
	return seg, err
}

// 保证 strings / json 被用到（parseUserActivityBody 在同文件另一处定义时可能需要）。
var (
	_ = strings.TrimSpace
	_ = json.Unmarshal
)
