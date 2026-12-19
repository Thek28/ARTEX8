package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/traffic"
	actool "github.com/Autumn-27/norma/tool"
)

func (s *Server) seedFindingWorkflowTools() {
	const hostSearchDescriptionFlag = "finding_workflow_tools_v3_host_search_description"
	if value, _, _ := s.m.pg.GetSetting(hostSearchDescriptionFlag); value != "true" {
		// Only replace the original built-in text. A user-edited description is
		// authoritative and must survive upgrades.
		legacy := "查询记录代理已抓取的目标流量（必须指定 host，可再按 URL 子串或正文关键词过滤）。body_contains 会在已抓取的请求/响应头与正文中做全文搜索，支持任意子串和中文（至少 3 个字符），可用来找响应里的密码、密钥、报错、内网地址等。仅返回极轻量索引(id/method/url/status/resp_len)，不含任何响应内容。默认只返回 3 条、每页最多 10 条；结果多时用 page 翻页（page=0 起）；要看某条的请求/响应原文用 traffic_get(id)。回看已访问资源、找端点先用它，避免重复 curl 同一 URL。"
		if _, err := s.m.pg.Exec(`UPDATE tools SET description=$1,updated_at=now() WHERE key='traffic_search' AND system AND description=$2`, traffic.TrafficSearchDescription, legacy); err != nil {
			// Log and leave the flag unset so the next startup retries; do not
			// return, or a transient error here would also skip the reporter
			// migration below — the two are independent.
			log.Printf("[evidence] upgrade traffic_search description: %v", err)
		} else {
			_ = s.m.pg.SetSetting(hostSearchDescriptionFlag, "true")
		}
	}
	const flag = "finding_workflow_tools_v2_reporter"
	if value, _, _ := s.m.pg.GetSetting(flag); value == "true" {
		return
	}
	for _, key := range []string{"report_finding", "add_hint", "add_task_hint"} {
		row, err := s.m.pg.GetTool(key)
		if err != nil {
			log.Printf("[evidence] load %s: %v", key, err)
			continue // 一个工具读不到不该连累后面的绑定与 flag 置位
		}
		if row == nil || !row.System {
			continue
		}
		var schema map[string]any
		if err := json.Unmarshal(row.Schema, &schema); err != nil {
			log.Printf("[evidence] invalid schema for %s: %v", key, err)
			continue
		}
		if schema == nil {
			log.Printf("[evidence] missing object schema for %s", key)
			continue
		}
		props := objectProperty(schema, "properties")
		if key == "report_finding" {
			if _, exists := props["evidence_hint_id"]; !exists {
				props["evidence_hint_id"] = map[string]any{"type": "integer", "description": "可选：本任务中对应此漏洞的 hint ID；读取该提示保存的 traffic_refs 一并绑定，无提示时省略"}
			}
		} else {
			if _, exists := props["traffic_refs"]; !exists {
				props["traffic_refs"] = agent.HintTrafficSchema()
			}
			hints := objectProperty(props, "hints")
			if _, exists := hints["type"]; !exists {
				hints["type"] = "array"
			}
			items := objectProperty(hints, "items")
			if _, ok := items["type"]; !ok {
				items["type"] = "object"
			}
			itemProps := objectProperty(items, "properties")
			for name, value := range map[string]any{"text": strParam("提示内容"), "asset_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}, "traffic_refs": agent.HintTrafficSchema()} {
				if _, exists := itemProps[name]; !exists {
					itemProps[name] = value
				}
			}
		}
		raw, _ := json.Marshal(schema)
		result, err := s.m.pg.Exec(`UPDATE tools SET schema=$2::jsonb,updated_at=now() WHERE key=$1 AND system AND schema=$3::jsonb`, key, string(raw), string(row.Schema))
		if err != nil {
			log.Printf("[evidence] upgrade %s: %v", key, err)
			return
		}
		if n, _ := result.RowsAffected(); n != 1 {
			// 用户改过这个工具的 schema → UPDATE 命中 0 行（有意保留用户编辑）。
			// 但这里必须是 continue 而不是 return：一个工具的 schema 不匹配
			// 不该连累下面的 reporter 工具绑定 —— 否则"自定义过 report_finding schema"
			// 的用户，reporter 永远拿不到 bind_finding_traffic，
			// 报告前自动关联流量的 guidance 也就永远不注入。
			continue // preserve concurrent user edits
		}
	}
	// Upgrade only the original default binding. Customized lists and enabled
	// flags survive; the one-time flag also preserves future user unbinding.
	// 之前是 ["worker","reporter"]。reporter 下线后改成执行面：
	// worker 发现漏洞、verifier 验证漏洞，流量证据正是它们产生的。
	readers := `["worker","verifier"]`
	for _, key := range []string{"traffic_search", "traffic_get", "traffic_blob"} {
		if _, err := s.m.pg.Exec(`UPDATE tools SET agents=$2::jsonb WHERE key=$1 AND system AND (agents='["worker"]'::jsonb OR (agents @> '["worker","planner","mainagent","auto","pentest"]'::jsonb AND jsonb_array_length(agents)=5))`, key, readers); err != nil {
			continue
		}
	}
	if _, err := s.m.pg.Exec(`UPDATE tools SET agents=$1::jsonb WHERE key='get_finding_traffic' AND system AND agents @> '["auto","reporter"]'::jsonb AND jsonb_array_length(agents)=2`, `["auto","reporter","worker","planner","mainagent","pentest"]`); err != nil {
		// 记日志继续：这一步失败不该连累下面的 reporter 绑定（否则一次性 flag 也不会置位，
		// 下次启动又会整段重跑，陷入"迁移永远做不完"的循环）。
		log.Printf("[evidence] upgrade get_finding_traffic binding: %v", err)
	}

	// reporter 必须能查流量证据，否则「报告前自动关联流量」这条工作流无从执行。
	//
	// 上面那段 UPDATE 只改"原始默认绑定"（agents 恰好是 ["worker"] 或那 5 个的列表），
	// 一旦用户的库被后续迁移扩成 7 个 agent，UPDATE 就不匹配了，reporter 永远拿不到
	// traffic_search —— 测试 TestFindingWorkflowReporterBindsBeforeWritingReport 正是
	// 因为这个失败（tools 里没有 traffic_search）。
	// 这里用 AddAgentToToolBinding 无条件补绑（内部是 NOT (agents ? key)，幂等，
	// 不会重复也不会覆盖别人的解绑——只增不减）。
	if reporter, _ := s.m.pg.GetAgentByKey("reporter"); reporter != nil {
		// 只补 traffic_search：它是"查流量索引"，reporter 没有它就无法定位证据。
		// traffic_get（看原文）保持"只改默认绑定"的语义 —— 用户可以把它收窄成
		// 只给某个 agent，迁移不该强行扩回去（TestFindingWorkflowMigration… 断言这一点）。
		// traffic_search 查索引、get_finding_traffic 读已绑定的证据 —— reporter 两个都要，
		// 否则"报告前自动关联流量"这条链在 reporter 侧断掉（看不到已绑定内容就无法写报告）。
		for _, k := range []string{"traffic_search", "get_finding_traffic"} {
			if err := s.m.pg.AddAgentToToolBinding("reporter", []string{k}); err != nil {
				log.Printf("[evidence] bind %s to reporter: %v", k, err)
			}
		}
	}
	// Replace the previous code default only; preserve customized binding lists.
	//
	// reporter 已下线（见 orchestration.go 的 seedReporterAgent 调用点注释）：不再预置
	// 该 agent。但原代码把 bind_finding_traffic 硬绑到 ["reporter"]，在没有 reporter 的
	// 库里就等于把工具绑给了空气 —— 谁都用不了「把流量证据绑到漏洞」这个动作。
	// 改成绑执行面（worker 发现漏洞、verifier 验证漏洞，证据正是它们产生的）；
	// reporter 若被手工建回来，也一并绑上，保持向后兼容。
	readers2 := `["worker","verifier"]`
	if _, err := s.m.pg.Exec(`UPDATE tools SET agents=$1::jsonb WHERE key='bind_finding_traffic' AND system AND (agents='["reporter"]'::jsonb OR (agents @> '["worker","planner","mainagent","auto","pentest"]'::jsonb AND jsonb_array_length(agents)=5))`, readers2); err != nil {
		log.Printf("[evidence] upgrade bind_finding_traffic binding: %v", err)
	}
	for _, k := range []string{"worker", "verifier"} {
		if err := s.m.pg.AddAgentToToolBinding(k, []string{"bind_finding_traffic"}); err != nil {
			log.Printf("[evidence] bind bind_finding_traffic to %s: %v", k, err)
			continue
		}
	}

	// reporter 下线后，"验证漏洞 → 读已绑定证据 → 写报告"这条链落到 verifier 身上。
	// 它原本只有 bind_finding_traffic，缺读证据和写报告两件，补上才算完整。
	// traffic_search 也要补：上面那句 UPDATE 只认"原始默认绑定"（agents 恰好是 ["worker"]
	// 或那 5 个的列表），一旦库里被后续迁移扩成 7 个 agent 就不匹配了，verifier 拿不到。
	// 全套补齐：验证漏洞需要 查流量(traffic_search) / 看原文(traffic_get) / 看节点(get_task_node_detail)
	// + 绑证据(bind_finding_traffic) / 读已绑(get_finding_traffic) / 写报告(update_finding_report)。
	// 这些原本是 reporter 的职责，reporter 下线后整体交给 verifier。
	// 注意这里不含 traffic_get：它是"看原文"的收窄工具，用户可以只给某个 agent，
	// 迁移强行扩回去会破坏用户配置（TestFindingWorkflowMigration… 断言这一点）。
	for _, k := range []string{"traffic_search", "get_task_node_detail", "bind_finding_traffic", "get_finding_traffic", "update_finding_report"} {
		if err := s.m.pg.AddAgentToToolBinding("verifier", []string{k}); err != nil {
			log.Printf("[evidence] bind %s to verifier: %v", k, err)
		}
	}
	// reporter 已下线：bind_finding_traffic 只绑执行面（worker / verifier）与既有专家 agent。
	_ = s.m.pg.SetSetting(flag, "true")
}

func objectProperty(parent map[string]any, key string) map[string]any {
	value, ok := parent[key].(map[string]any)
	if !ok {
		value = map[string]any{}
		parent[key] = value
	}
	return value
}

func (s *Server) agentFindingTrafficAccess(ctx context.Context, id int64, write bool) error {
	if id <= 0 {
		return errors.New("finding_id 必须为独立漏洞记录 ID；不是探索节点 ID")
	}
	f, err := s.m.pg.GetFinding(id)
	if err != nil {
		return err
	}
	if f == nil {
		return fmt.Errorf("%w：finding_id=%d。证据工具使用独立漏洞记录 ID，请从 list_task_findings / get_task_node_detail 的 finding_id 字段读取；不要传 id / finding_node_id", db.ErrFindingNotFound, id)
	}
	if ri := agent.RunInfoFrom(ctx); ri.TaskID > 0 {
		task := s.m.ResolveTask(strconv.FormatInt(ri.TaskID, 10))
		if task == nil {
			return errors.New("任务不存在")
		}
		_, inherited, allowed := findingProvenanceInTask(task, f.TaskID)
		if !allowed {
			return errors.New("当前任务不可读取该漏洞")
		}
		if write && inherited {
			return errors.New("继承漏洞的流量证据只读，请到来源任务修改")
		}
	}
	return nil
}

func (s *Server) toolBindFindingTraffic() actool.CoreTool {
	return wrTool("bind_finding_traffic", "为已登记漏洞补绑经核实的真实 HTTP 流量。finding_id 使用独立漏洞记录 ID；不要传探索节点 ID。同批引用全部成功或全部失败，重复引用不覆盖已有说明。补绑会使已有报告标记待更新；不要为补包重新探测或重复创建漏洞。",
		objSchema(map[string]any{"finding_id": strParam("独立漏洞记录 ID，从 list_task_findings / get_task_node_detail 的 finding_id 字段读取"), "traffic_refs": agent.HintTrafficSchema()}, "finding_id", "traffic_refs"),
		func(ctx context.Context, raw json.RawMessage) (actool.Result, error) {
			if !s.m.pg.GetBool(settingAgentTrafficBinding, false) {
				return actool.Errorf("Agent 自动绑定流量已关闭；请在系统设置开启，或使用页面人工绑定。"), nil
			}
			var args struct {
				FindingID json.RawMessage `json:"finding_id"`
				Refs      []db.TrafficRef `json:"traffic_refs"`
			}
			if err := json.Unmarshal(raw, &args); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			id := parseProfileID(args.FindingID)
			if err := s.agentFindingTrafficAccess(ctx, id, true); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if len(args.Refs) == 0 {
				return actool.Errorf("补绑需要至少一条已核实的 traffic_refs；无流量无需调用此工具"), nil
			}
			list, err := s.evidenceStore().Bind(ctx, id, args.Refs)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			return jsonResult(trafficSummary(list))
		})
}
