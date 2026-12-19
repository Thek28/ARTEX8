package agent

// abandon_dead_end:整条任务判死(例如全部方向都是孤立蜜罐,没有真实业务面可打)。
//
// 与 goal_met 的区别:
//   goal_met         = 目标【真的达成】了,任务正常收官;
//   abandon_dead_end = 目标【不可能达成】——目标本身就是假目标(孤立蜜罐/诱饵),
//                      继续跑只会烧预算、给对面送样本。这里明确收口并把原因写清。
//
// 动作:
//   1. 作废 frontier 里所有 open 意图(不再被 worker 领取);
//   2. 写一条结论事实(证据链留痕,复盘能看到"为什么放弃");
//   3. 置 GoalMet 让引擎结束本轮任务(Reason 明确写成 dead_end,避免被误读成"已完成")。

import (
	"context"
	"encoding/json"
	"fmt"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/Autumn-27/artex/db"
)

func (t *ToolSet) abandonDeadEnd() actool.CoreTool {
	return writeTool("abandon_dead_end",
		"【整条任务判死】当确认【所有可行方向都不存在真实业务面】时使用:典型情形是 honeypot_neighbors 返回 isolated=true(孤立蜜罐),"+
			"或 list_untested_assets 已空且剩余资产全部被确认为蜜罐/诱饵。\n"+
			"它会:作废所有 open 意图 → 写一条「为什么放弃」的结论事实 → 结束本任务。\n"+
			"与 goal_met 的区别:goal_met 表示目标真的达成;本工具表示目标不可能达成(假目标),用于止损。"+
			"不要在还有真实方向可打、或只是本轮无新意图时调用。",
		obj(map[string]any{
			"reason": str("放弃理由(必填,会作为结论留痕):例如「全部资产确认为孤立蜜罐,无真实业务面」"),
		}, "reason"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(in, &a)
			if a.Reason == "" {
				return actool.Errorf("reason 必填:说明为什么判死(孤立蜜罐/全部诱饵/无真实业务面)"), nil
			}
			if t.ts == nil {
				return actool.Errorf("abandon_dead_end 需要任务上下文"), nil
			}
			// 1) 作废所有 open 意图
			open, err := t.ts.Frontier(200)
			if err != nil {
				return actool.Errorf("读取 frontier 失败: " + err.Error()), nil
			}
			cancelled := 0
			for _, n := range open {
				if n.Kind != db.KindIntent {
					continue
				}
				if _, err := t.ts.CancelOpenIntent(n.ID, "dead_end: "+a.Reason, t.origin()); err == nil {
					cancelled++
				}
			}
			// 2) 结论事实
			payload := map[string]any{
				"summary":    "任务判死:目标不存在真实业务面(" + a.Reason + ")",
				"detail":     fmt.Sprintf("放弃理由:%s。已作废 %d 条 open 意图。判据应基于蜜罐证据(honeypot_state=confirmed、isolated=true)或真实性评估,不要凭感觉放弃。", a.Reason, cancelled),
				"confidence": FactConfidenceObserved,
				"dead_end":   true,
			}
			_, _ = t.ts.AddNode(db.KindFact, payload, 8, "confirmed", t.origin(), nil)
			// 3) 结束任务(Reason 明确写成 dead_end)
			t.GoalMet = true
			t.Reason = "dead_end: " + a.Reason
			return actool.Text(fmt.Sprintf("已收口:作废 %d 条 open 意图,结论已留痕,任务结束", cancelled)), nil
		})
}

// origin 返回本次调用的写入者(worker / planner / mainagent)。
func (t *ToolSet) origin() string {
	if t.worker != "" {
		return t.worker
	}
	return "planner"
}
