package agent

import (
	"fmt"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/Autumn-27/artex/db"
)

// TaskBinding 把一次会话挂到某个任务上。触发式专家（finding / 工具 / 目标 / 超时 /
// 任务创建触发）为某个任务而被唤醒，必须能把结论写回那个任务的探索图；纯人工对话
// 传 nil，落库工具保持不可用（工具表注入的空副本会明确报「需要任务上下文」）。
type TaskBinding struct {
	TaskID int64
	Assets *db.AssetStore       // 资产库（insert_assets / 覆盖度等）；可为 nil
	Store  *db.ExplorationStore // 该任务的探索图——落库工具的前提
	// FindingRecorder 是证据存储（与 worker/planner/主 Agent 同一个）：report_finding
	// 带 traffic_refs 时必须靠它落库并绑定流量证据。nil 时 report_finding 只接受不带
	// 流量引用的结论（会明确报「流量证据存储不可用」）。
	FindingRecorder FindingRecorder
	// Notify 在图上出现新结论（如 add_hint）时唤醒本任务的 planner（实现侧 debounce）。
	Notify func()
	// NotifyFinding 在 report_finding 落库后立即唤醒 planner（带意图/finding 信息）。
	NotifyFinding func(int64, string)
}

// chatTaskTools 返回这次会话要额外带上（放在基础工具最前）的领域工具。
//
// 没有绑定 → 返回 nil：纯对话只拿 SDK 默认工具，落库工具由工具表按 agent 绑定注入
// 空副本（调用时回「需要任务上下文」，这是有意为之——它不在任务里）。
//
// 有绑定 → 建一个 per-task 的 ToolSet（落库工具都绑在它上面：record_fact /
// insert_assets / report_finding / update_finding_report / add_task_scope …）。
// 放在最前是有契约的：ToolResolve 的注入分支注释写明「Per-task instances in the
// base always win」——同名的工具表注入副本不会盖掉这些实例，所以带上它们就等于
// 把落库能力打开了。
func chatTaskTools(agentKey string, tb *TaskBinding) []actool.CoreTool {
	if tb == nil || tb.Store == nil {
		return nil
	}
	tsx := NewToolSet(tb.Store, agentKey)
	tsx.SetFindingRecorder(tb.FindingRecorder)
	if tb.Assets != nil {
		tsx.SetAssetStore(tb.Assets, tb.Assets.Companies())
	}
	tsx.SetTaskID(tb.TaskID)
	tsx.SetCoverageEnabled(tb.Assets == nil || tb.Assets.CoverageEnabled(tb.TaskID))
	tsx.SetNotify(tb.Notify)
	tsx.SetNotifyFinding(tb.NotifyFinding)
	return tsx.WorkerTools()
}

// taskBindingNote 是任务绑定的会话在系统提示尾部追加的一段：明确这次运行属于哪个
// 任务、结论必须落库。模型有"这是聊天"的惯性，只给工具不点明，它仍会把结论写进
// 回复正文（实测过）。
func taskBindingNote(taskID int64) string {
	return fmt.Sprintf("\n\n本次运行由任务 #%d 触发，是该任务的执行环节而不是普通对话："+
		"探索得到的事实/结论用 record_fact、新资产用 insert_assets、漏洞用 report_finding "+
		"写回该任务的探索图（这些工具在本会话已可用），不要只在回复里做总结；"+
		"写回后再用一句话说明你登记了什么。", taskID)
}

// runInfoFor 拼这次的 RunInfo：绑定时带上任务/探索 id（工具与计量按任务归属），
// 不绑定时只有会话 id。
func runInfoFor(sessionID string, tb *TaskBinding) RunInfo {
	if tb == nil || tb.Store == nil {
		return RunInfo{SessionID: sessionID}
	}
	return RunInfo{SessionID: sessionID, TaskID: tb.TaskID, ExplorationID: explorationID(tb.Store)}
}
