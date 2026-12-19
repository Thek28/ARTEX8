package agent

import (
	"context"

	"github.com/Autumn-27/artex/db"
)

// FindingRecorder is injected by the host; agents never synthesize or copy
// evidence bodies themselves. Its implementation owns the atomic write.
type FindingRecorder interface {
	Record(context.Context, db.RecordFindingInput, []db.TrafficRef) (*db.RecordedFinding, error)
}

// Tool-use guidance is appended without replacing the user's editable prompt.
// It does not require capture or claim that unavailable traffic tools exist.
const findingTrafficGuidance = "\n\n**漏洞流量证据（可选）**：调用 report_finding 上报漏洞时，如有已查看并确认支持漏洞结论的 HTTP 请求/响应，可用 traffic_refs 按复现顺序绑定真实 ID；域名和时间只作候选筛选，不推定关联。TCP 等非 HTTP 漏洞、未采集或无确切匹配时省略或传 []，在 evidence 保留命令输出、日志等其他可验证证据，建议说明未绑定原因。不要猜测 ID，也不要仅为补包重复探测。"

// findingReproductionGuidance 引导模型把「怎么复现」写进结构化字段。
//
// 背景：reproduction 在 report_finding 的 schema 里是可选的，而原来的提示词
// 只提了 traffic_refs、一个字都没提 reproduction。实测（任务 604）模型确实
// 从头到尾不填，详情页的「复现步骤」卡片因此永远是空的。
// 这里明确告诉它：能复现的漏洞要填，别只塞在 evidence 里。
const findingReproductionGuidance = "\n\n**漏洞复现步骤（能复现就填）**：上报漏洞时不要只把过程写进 evidence —— " +
	"用 reproduction 字段把「照着做就能重现」的步骤结构化出来，详情页和报告都读它：" +
	"entry_point（入口 URL/接口）、prerequisites（前置条件数组，如需要的账号或配置）、" +
	"steps（按执行顺序的数组，每步 request 必填：方法+路径+关键请求头+请求体；" +
	"response 填该步返回的关键状态/响应片段；proves 一句话说明这一步证明了什么）、" +
	"provenance（证据来源：哪台机器、什么时间、什么工具）。" +
	"HTTP 类漏洞几乎都应该填；纯理论推断、或目标已不可达确实无法重现时才省略，并在 evidence 说明原因。" +
	"若某步有对应的已采集流量，在 traffic_refs 里把那条的 step_index 指向它是第几步（0-based），这样详情页该步能直接点开原始报文。"

func (t *ToolSet) SetFindingRecorder(r FindingRecorder)   { t.findingRecorder = r }
func (w *Worker) SetFindingRecorder(r FindingRecorder)    { w.findingRecorder = r }
func (p *Planner) SetFindingRecorder(r FindingRecorder)   { p.findingRecorder = r }
func (m *MainAgent) SetFindingRecorder(r FindingRecorder) { m.findingRecorder = r }
