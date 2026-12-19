package agent

import (
	"context"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/sidequestion"
	"github.com/Autumn-27/norma/agentcore"
)

// attachSideCapture 给这次运行挂上旁路问题（/btw）的捕获器。父作用域必须【二选一】——
// 数据库约束 side_question_sessions_check 就是这么定的：
//
//	· 会话（chat/专家会话，RunInfo.SessionID = "conv-<id>"）→ 只带 ConversationID；
//	· 任务（任务内主对话、worker 意图）→ 只带 TaskID + ExplorationID (+IntentID)。
//
// 两套字段同时写会被约束拒掉；更糟的是失败的快照会留在 pending 里被反复重试，实测刷了
// 几小时日志（任务绑定的专家会话既有 conv-<id> 又带任务上下文，就撞上了这条）。
// 任务字段对会话运行仍有用（工具计量的归属），但那是 RunInfo 的事，不进 parent。
func attachSideCapture(ctx context.Context, opts *agentcore.Options) context.Context {
	ri := RunInfoFrom(ctx)
	p := sidequestion.Parent{}
	if strings.HasPrefix(ri.SessionID, "conv-") {
		p.ConversationID, _ = strconv.ParseInt(strings.TrimPrefix(ri.SessionID, "conv-"), 10, 64)
	} else {
		p.TaskID, p.ExplorationID, p.IntentID = ri.TaskID, ri.ExplorationID, ri.IntentID
	}
	if p.ConversationID == 0 && (p.TaskID == 0 || p.ExplorationID == 0) {
		return ctx
	}
	ctx, opts.Deps = sidequestion.Attach(ctx, p, opts.Deps, opts.Provider)
	return ctx
}
