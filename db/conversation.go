package db

import (
	"database/sql"
	"errors"
	"time"
)

// ConvTokenSummary is one conversation's token total (sum of its kind='result'
// rows) with its profile + created_at, used to merge conversation usage into the
// dashboard's per-profile / daily token stats (which otherwise cover only tasks).
type ConvTokenSummary struct {
	LLMProfileID     *int64 `json:"llm_profile_id"`
	CreatedAt        string `json:"created_at"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
}

// ConversationTokenSummaries returns one row per conversation with its summed
// result-row token usage (0 for conversations with no completed run yet).
func (d *DB) ConversationTokenSummaries() ([]ConvTokenSummary, error) {
	rows, err := d.Query(`
SELECT c.llm_profile_id, c.created_at::text,
       COALESCE(sum(ca.input_tokens),0), COALESCE(sum(ca.output_tokens),0),
       COALESCE(sum(ca.cache_read_tokens),0), COALESCE(sum(ca.cache_write_tokens),0)
FROM conversations c
LEFT JOIN conversation_activities ca ON ca.conversation_id = c.id AND ca.kind = 'result'
GROUP BY c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConvTokenSummary{}
	for rows.Next() {
		var s ConvTokenSummary
		var pid sql.NullInt64
		if err := rows.Scan(&pid, &s.CreatedAt, &s.InputTokens, &s.OutputTokens, &s.CacheReadTokens, &s.CacheWriteTokens); err != nil {
			return nil, err
		}
		if pid.Valid {
			v := pid.Int64
			s.LLMProfileID = &v
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// Conversation is one ChatGPT-style chat thread bound to an agent key. It lives
// independent of the pentest exploration graph — see schema.sql §I.
//
// TaskID（可空）把会话绑到触发它的任务：只有触发式专家运行（finding / 工具 / 目标 /
// 超时 / 任务创建触发）会带上它，人工开的对话为空。任务页的「专家」分组按它反查，
// 运行侧也靠它判断要不要给这次会话挂任务上下文（探索图 + 落库工具）。
type Conversation struct {
	ID           int64      `json:"id"`
	AgentKey     string     `json:"agent_key"`
	Title        string     `json:"title"`
	TaskID       *int64     `json:"task_id,omitempty"`
	// WebShellSessionID（可空）把会话绑到一个立足点会话（sessions.id）：该会话的 agent
	// 才能操作这条马（webshell 工具按它做门控），WebShell 页的「用 AI 对话操作」建的会话带它。
	WebShellSessionID *int64 `json:"webshell_session_id,omitempty"`
	// C2SessionID（可空）把对话绑到一条内置 C2 会话（c2_sessions.id）：该对话的
	// agent 才能对这条会话下发任务（c2_exec 的会话级门控）。
	C2SessionID *int64 `json:"c2_session_id,omitempty"`
	LLMProfileID      *int64 `json:"llm_profile_id,omitempty"`
	Pinned       bool       `json:"pinned"`
	PinnedAt     *time.Time `json:"pinned_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// ConversationPatch updates only the fields whose pointers are non-nil.
type ConversationPatch struct {
	Title  *string
	Pinned *bool
}

const convCols = `id, agent_key, title, task_id, webshell_session_id, c2_session_id, llm_profile_id, pinned_at, created_at, updated_at`

func scanConv(row interface{ Scan(...any) error }) (Conversation, error) {
	var c Conversation
	var pinnedAt sql.NullTime
	var taskID sql.NullInt64
	var wsID, c2ID sql.NullInt64
	err := row.Scan(&c.ID, &c.AgentKey, &c.Title, &taskID, &wsID, &c2ID, &c.LLMProfileID, &pinnedAt, &c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return c, err
	}
	if taskID.Valid {
		v := taskID.Int64
		c.TaskID = &v
	}
	if wsID.Valid {
		v := wsID.Int64
		c.WebShellSessionID = &v
	}
	if c2ID.Valid {
		v := c2ID.Int64
		c.C2SessionID = &v
	}
	if pinnedAt.Valid {
		c.Pinned = true
		c.PinnedAt = &pinnedAt.Time
	}
	return c, nil
}

// CreateConversation opens a new chat thread for agentKey with an initial title.
// llmProfileID may be nil to use the globally active profile.
func (d *DB) CreateConversation(agentKey, title string, llmProfileID *int64) (*Conversation, error) {
	return d.createConversation(agentKey, title, llmProfileID, 0, 0, 0)
}

// CreateTaskConversation 与 CreateConversation 相同，额外把会话绑定到触发它的任务
// （触发式专家运行：finding / 工具 / 目标 / 超时 / 任务创建触发）。任务页的「专家」
// 分组按 conversations.task_id 反查该任务下所有专家的运行。taskID<=0 → 不绑定。
func (d *DB) CreateTaskConversation(agentKey, title string, taskID int64) (*Conversation, error) {
	return d.createConversation(agentKey, title, nil, taskID, 0, 0)
}

// CreateWebShellConversation 与 CreateConversation 相同，额外把会话绑到一条立足点会话
// （WebShell 页的「用 AI 对话操作」）。sessionID<=0 → 不绑定。
// CreateWebShellConversation 把会话绑到一条内置 WebShell。
// sessionID<=0 → 不绑定。
//
// 注意：这个版本**不带 task_id**，主 agent 在里面拿不到任务目标与探索图，
// 也就无法把人的诉求转成意图下发。WebShell 页的「用 AI 对话操作」应该用
// CreateWebShellConversationInTask，把马所属的任务一并带上。
func (d *DB) CreateWebShellConversation(agentKey, title string, sessionID int64) (*Conversation, error) {
	return d.createConversation(agentKey, title, nil, 0, sessionID, 0)
}

// CreateWebShellConversationInTask 建一个同时绑定「任务」和「WebShell」的会话。
// 这样主 agent 既有任务上下文（目标、图、意图调度），又知道当前操作的是哪条马。
func (d *DB) CreateWebShellConversationInTask(agentKey, title string, sessionID, taskID int64) (*Conversation, error) {
	return d.createConversation(agentKey, title, nil, taskID, sessionID, 0)
}

// FindWebShellTaskConversation 找「某任务 + 某 WebShell」已有的会话（同 agent）。
// 找到就复用，避免用户每点一次「用 AI 对话操作」就多出一条会话。
func (d *DB) FindWebShellTaskConversation(agentKey string, sessionID, taskID int64) (*Conversation, error) {
	if sessionID <= 0 || taskID <= 0 {
		return nil, nil
	}
	row := d.QueryRow(`
SELECT `+convCols+`
FROM conversations
WHERE agent_key = $1 AND webshell_session_id = $2 AND task_id = $3
ORDER BY id DESC
LIMIT 1`, agentKey, sessionID, taskID)
	c, err := scanConv(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// CreateC2Conversation 把会话绑到一条内置 C2 会话（C2 页的「用 AI 对话操作」）。
// sessionID<=0 → 不绑定。
func (d *DB) CreateC2Conversation(agentKey, title string, sessionID int64) (*Conversation, error) {
	return d.createConversation(agentKey, title, nil, 0, 0, sessionID)
}

func (d *DB) createConversation(agentKey, title string, llmProfileID *int64, taskID, webShellSessionID, c2SessionID int64) (*Conversation, error) {
	tx, err := d.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Insert the child without a profile first. The new row is exclusively owned
	// by this transaction before it takes a profile lock, matching DeleteProfile's
	// child-row -> profile-row protocol. NULLIF(taskID,0) keeps unbound chats NULL.
	c, err := scanConv(tx.QueryRow(`
INSERT INTO conversations(agent_key, title, llm_profile_id, task_id, webshell_session_id, c2_session_id)
VALUES ($1, $2, NULL, NULLIF($3,0)::bigint, NULLIF($4,0)::bigint, NULLIF($5,0)::bigint)
RETURNING `+convCols, agentKey, title, taskID, webShellSessionID, c2SessionID))
	if err != nil {
		return nil, err
	}
	if err := lockLLMProfileForReference(tx, llmProfileID); err != nil {
		return nil, err
	}
	if llmProfileID != nil {
		c, err = scanConv(tx.QueryRow(`UPDATE conversations SET llm_profile_id=$2
WHERE id=$1 RETURNING `+convCols, c.ID, llmProfileID))
		if err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &c, nil
}

// TaskExpertRun 是某个任务下一次触发式专家运行（一个会话）的列表项。busy 不在
// 这里判定——运行忙闲是进程内状态（Server.chatBusy），由调用方合成最终 status。
type TaskExpertRun struct {
	ID        int64      `json:"id"`
	AgentKey  string     `json:"agent_key"`
	AgentName string     `json:"agent_name"`
	Title     string     `json:"title"`
	CreatedAt time.Time  `json:"created_at"`
	LastAt    *time.Time `json:"last_at,omitempty"`
	LastKind  string     `json:"last_kind,omitempty"`
	LastError bool       `json:"last_error,omitempty"`
}

// ListTaskExpertRuns 返回绑定到该任务的专家会话（新→旧），带最后一条活动，
// 供任务页「专家」分组渲染。agent_name 取 agents.name，取不到退回 key（agent
// 被删或改名时不至于显示空行）。
func (d *DB) ListTaskExpertRuns(taskID int64) ([]TaskExpertRun, error) {
	rows, err := d.Query(`
SELECT c.id, c.agent_key, COALESCE(NULLIF(a.name,''), c.agent_key), c.title, c.created_at,
       la.created_at, COALESCE(la.kind,''), COALESCE(la.is_error,false)
FROM conversations c
LEFT JOIN agents a ON a.key = c.agent_key
LEFT JOIN LATERAL (
    SELECT ca.created_at, ca.kind, ca.is_error
    FROM conversation_activities ca
    WHERE ca.conversation_id = c.id
    ORDER BY ca.id DESC LIMIT 1
) la ON TRUE
WHERE c.task_id = $1
ORDER BY c.id DESC`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskExpertRun{}
	for rows.Next() {
		var r TaskExpertRun
		var lastAt sql.NullTime
		if err := rows.Scan(&r.ID, &r.AgentKey, &r.AgentName, &r.Title, &r.CreatedAt,
			&lastAt, &r.LastKind, &r.LastError); err != nil {
			return nil, err
		}
		if lastAt.Valid {
			t := lastAt.Time
			r.LastAt = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// UpdateConversationProfile sets (or clears) the LLM profile override for a conversation.
func (d *DB) UpdateConversationProfile(id int64, llmProfileID *int64) error {
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var lockedID int64
	if err := tx.QueryRow(`SELECT id FROM conversations WHERE id=$1 FOR UPDATE`, id).Scan(&lockedID); err != nil {
		if err == sql.ErrNoRows {
			// Preserve the previous UPDATE semantics: an unknown id is a no-op.
			return tx.Commit()
		}
		return err
	}
	if err := lockLLMProfileForReference(tx, llmProfileID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE conversations SET llm_profile_id=$2 WHERE id=$1`, id, llmProfileID); err != nil {
		return err
	}
	return tx.Commit()
}

// ListConversations returns all threads, most-recently-updated first.
func (d *DB) ListConversations() ([]*Conversation, error) {
	rows, err := d.Query(`SELECT ` + convCols + ` FROM conversations
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC NULLS LAST, updated_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Conversation{}
	for rows.Next() {
		c, err := scanConv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// GetConversation returns one thread (nil, nil if absent).
func (d *DB) GetConversation(id int64) (*Conversation, error) {
	c, err := scanConv(d.QueryRow(`SELECT `+convCols+` FROM conversations WHERE id=$1`, id))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// UpdateConversation applies a partial title/pin mutation and returns the updated
// row. Pinning an already-pinned conversation preserves its original pin order.
func (d *DB) UpdateConversation(id int64, patch ConversationPatch) (*Conversation, error) {
	c, err := scanConv(d.QueryRow(`UPDATE conversations SET
	title = CASE WHEN $2::boolean THEN $3 ELSE title END,
	pinned_at = CASE
		WHEN $4::boolean IS NULL THEN pinned_at
		WHEN $4::boolean THEN COALESCE(pinned_at, now())
		ELSE NULL
	END
WHERE id=$1
RETURNING `+convCols, id, patch.Title != nil, patch.Title, patch.Pinned))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// RenameConversation sets a thread's title. Kept for automatic first-message
// titles and compatibility with existing callers.
func (d *DB) RenameConversation(id int64, title string) error {
	_, err := d.UpdateConversation(id, ConversationPatch{Title: &title})
	return err
}

// RenameConversationIfTitle 只在标题还是「空 / 新对话 / 当初的截断值」时才改名。
//
// 用途：自动标题是异步生成的，期间用户可能已经手动改名。带条件更新可以避免
// 把用户自己起的名字覆盖掉。
func (d *DB) RenameConversationIfTitle(id int64, title, initial string) error {
	_, err := d.Exec(`UPDATE conversations SET title=$2
WHERE id=$1 AND title IN ('', '新对话', $3)`, id, title, initial)
	return err
}

// TouchConversation bumps updated_at so the thread floats to the top of the list.
func (d *DB) TouchConversation(id int64) error {
	_, err := d.Exec(`UPDATE conversations SET updated_at=now() WHERE id=$1`, id)
	return err
}

// DeleteConversation removes a thread; its activities cascade via FK.
func (d *DB) DeleteConversation(id int64) error {
	_, err := d.Exec(`DELETE FROM conversations WHERE id=$1`, id)
	return err
}

// DeleteConversations removes existing threads in one statement and returns the
// ids that were actually present. Child activities and trigger runs cascade.
// ConversationIDsByTask 返回绑定到该任务的全部会话 id（触发式专家 / 验证 / 复测）。
// 任务删除前先取，删任务后 conversations.task_id 会被 FK 置 NULL，就查不到了。
func (d *DB) ConversationIDsByTask(taskID int64) ([]int64, error) {
	rows, err := d.Query(`SELECT id FROM conversations WHERE task_id=$1`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (d *DB) DeleteConversations(ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return []int64{}, nil
	}
	rows, err := d.Query(`DELETE FROM conversations WHERE id=ANY($1::bigint[]) RETURNING id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deleted := make([]int64, 0, len(ids))
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		deleted = append(deleted, id)
	}
	return deleted, rows.Err()
}

// AppendConvActivity records one step of a conversation (human message or an agent
// execution step) and returns its id. Mirrors ExplorationStore.AppendActivity but
// keyed by conversation_id. Reuses the Activity struct (NodeID is ignored here).
func (d *DB) AppendConvActivity(convID int64, a Activity) (int64, error) {
	var id int64
	err := d.QueryRow(`
INSERT INTO conversation_activities(conversation_id, worker, kind, tool, tool_use_id, is_error, summary, detail, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens)
VALUES ($1,NULLIF($2,''),NULLIF($3,''),NULLIF($4,''),NULLIF($5,''),$6,NULLIF($7,''),NULLIF($8,''),$9,$10,$11,$12)
RETURNING id`, convID, utf8Clean(a.Worker), utf8Clean(a.Kind), utf8Clean(a.Tool), utf8Clean(a.ToolUseID), a.IsError,
		utf8Clean(a.Summary), utf8Clean(a.Detail), a.InputTokens, a.OutputTokens, a.CacheReadTokens, a.CacheWriteTokens).Scan(&id)
	return id, err
}

// ConvActivityList returns a conversation's steps after sinceID (exclusive) with
// the summary-only column set (detail is lazy-loaded via ConvActivityDetail).
func (d *DB) ConvActivityList(convID, sinceID int64, limit int) ([]Activity, int64, error) {
	if limit <= 0 {
		limit = 500
	}
	const cols = `id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens`
	rows, err := d.Query(`SELECT `+cols+`
FROM conversation_activities WHERE conversation_id=$1 AND id>$2 ORDER BY id LIMIT $3`, convID, sinceID, limit)
	if err != nil {
		return nil, sinceID, err
	}
	defer rows.Close()
	out := []Activity{}
	cursor := sinceID
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return nil, sinceID, err
		}
		if a.ID > cursor {
			cursor = a.ID
		}
		out = append(out, a)
	}
	return out, cursor, rows.Err()
}

// ConvActivityPage returns one page for reverse (newest-first) pagination: up to
// `limit` steps ending before id `before` (exclusive; before<=0 = the latest
// page), returned in ASCENDING id order. hasMore reports whether still-older steps
// exist before the returned window, so the client can stop loading earlier history
// on scroll-up. Summary-only columns (detail is lazy-loaded via ConvActivityDetail).
func (d *DB) ConvActivityPage(convID, before int64, limit int) ([]Activity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	const cols = `id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), COALESCE(tool_use_id,''), is_error, COALESCE(summary,''), created_at, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens`
	// fetch one extra row to detect whether older history remains before this window.
	rows, err := d.Query(`SELECT `+cols+`
FROM conversation_activities
WHERE conversation_id=$1 AND ($2 <= 0 OR id < $2)
ORDER BY id DESC LIMIT $3`, convID, before, limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	desc := []Activity{}
	for rows.Next() {
		var a Activity
		if err := rows.Scan(&a.ID, &a.Worker, &a.Kind, &a.Tool, &a.ToolUseID, &a.IsError, &a.Summary, &a.CreatedAt,
			&a.InputTokens, &a.OutputTokens, &a.CacheReadTokens, &a.CacheWriteTokens); err != nil {
			return nil, false, err
		}
		desc = append(desc, a)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(desc) > limit
	if hasMore {
		desc = desc[:limit]
	}
	// reverse the newest-first window into ascending id order for display.
	out := make([]Activity, len(desc))
	for i, a := range desc {
		out[len(desc)-1-i] = a
	}
	return out, hasMore, nil
}

// ConvActivityDetail lazily returns the full detail blob for one step.
func (d *DB) ConvActivityDetail(convID, id int64) (string, error) {
	var s sql.NullString
	err := d.QueryRow(`SELECT detail FROM conversation_activities WHERE id=$1 AND conversation_id=$2`, id, convID).Scan(&s)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return s.String, err
}
