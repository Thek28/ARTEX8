package notify

// Snapshot 是 notification_events.snapshot 这一 JSONB 列的契约。写方是 db 层的
// 漏洞落库事务，读方是 server 层的投递引擎与过滤匹配。定义放在本包是因为它是
// 「通知领域」的载荷：db 只负责序列化，不理解字段含义。
//
// 为什么冗余存漏洞字段而不在渲染时回查：漏洞事后会被改名、改级别、改状态，
// 而推送内容应当反映**事发当时**的结论——回查会得到「事后被改成 low」的
// 危险误导。另外 fan-out 与渲染因此不必 JOIN findings/tasks/assets 三张表。
type Snapshot struct {
	// 事件类型：finding_created / finding_status_changed
	Kind      string  `json:"kind"`
	FindingID int64   `json:"finding_id"`
	TaskID    int64   `json:"task_id"`
	VulnClass string  `json:"vulnclass"`
	Name      string  `json:"name"`
	Severity  string  `json:"severity"`
	Summary   string  `json:"summary"`
	AssetIDs  []int64 `json:"asset_ids"`
	// 仅 kind=finding_status_changed 时非空。
	FromStatus string `json:"from_status,omitempty"`
	ToStatus   string `json:"to_status,omitempty"`

	// ── 以下仅 kind=task_completed 时填充 ──
	// 同样冗余存：任务事后会被改名、被归档，推送内容应当反映"结束那一刻"的事实。
	TaskName        string `json:"task_name,omitempty"`
	GoalsMet        int    `json:"goals_met,omitempty"`
	GoalsTotal      int    `json:"goals_total,omitempty"`
	FindingsTotal   int    `json:"findings_total,omitempty"`
	FindingsSummary string `json:"findings_summary,omitempty"` // "严重 2 · 高 4 · 中 5 · 低 1"
	AssetCount      int    `json:"asset_count,omitempty"`
	DurationSec     int64  `json:"duration_sec,omitempty"`

	// ── 以下仅 kind=goal_achieved 时填充 ──
	GoalName  string `json:"goal_name,omitempty"`
	GoalIndex int    `json:"goal_index,omitempty"` // 这是第几个达成的
	GoalTotal int    `json:"goal_total,omitempty"` // 任务共有几个目标
}

// Item 是一条待推送的漏洞，供渠道渲染。
type Item struct {
	FindingID int64
	Name      string
	VulnClass string
	Severity  string
	Summary   string
	// Assets 是解析后的资产展示名（如域名/IP）。由 server 层填充——
	// 本包不碰数据库，拿不到名字。
	Assets []string
	// DetailURL 是漏洞详情回链；为空表示未配 public_base_url，渲染时省略。
	DetailURL string
	// 状态变更事件专用；两项均非空时渲染成「待处理 → 已修复」。
	FromStatus string
	ToStatus   string

	// IsTask 标记这是一条「任务完成」事件，渲染时走独立分支。
	IsTask          bool
	TaskName        string
	GoalsMet        int
	GoalsTotal      int
	FindingsTotal   int
	FindingsSummary string
	AssetCount      int
	DurationSec     int64

	// IsGoal 标记这是一条「单个目标达成」事件。
	IsGoal    bool
	GoalName  string
	GoalIndex int
	GoalTotal int
}

// IsStatusChange 报告该条目是否为状态变更事件。
func (i Item) IsStatusChange() bool { return i.FromStatus != "" || i.ToStatus != "" }

// Title 返回条目的展示标题：优先人工命名的 name，回退漏洞类型 vulnclass，
// 两者都空时用一个占位符——绝不输出空标题。
// IsTaskEvent 报告该条目是否为任务完成事件。
func (i Item) IsTaskEvent() bool { return i.IsTask }

// IsGoalEvent 报告该条目是否为「单个目标达成」事件。
func (i Item) IsGoalEvent() bool { return i.IsGoal }

func (i Item) Title() string {
	if i.Name != "" {
		return i.Name
	}
	if i.VulnClass != "" {
		return i.VulnClass
	}
	return "(未命名漏洞)"
}

// Message 是一次渠道发送的完整内容。
type Message struct {
	// 单条推送时长度为 1；汇总推送（digest）时为一整批。
	// 空切片是非法的，调用方须保证至少一条。
	Items []Item
	// Batch=true 时按汇总消息渲染（换标题、带上时间窗与条数）。
	Batch bool
	// WindowMinutes 是汇总周期（分钟），仅 Batch=true 时用于文案「近 N 分钟」。
	// 刻意由配置显式传入而不是渲染时算 time.Since：渲染保持确定性，才好测。
	WindowMinutes int
	// HomeURL 是平台面板地址（全局 public_base_url）；空则不带面板入口。
	HomeURL string
}
