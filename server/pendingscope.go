// pendingscope.go 期 4:未授权网段登记(pending_scope)的发现侧挂钩与审批 API。
//
// 发现侧:session_recon 被动侦察落库后,对出当前 task_scope 的新 IP 按 /24 聚合
// 登记(upsert 幂等,重复侦察只累 hits 不刷屏),首次登记往任务活动流写通知卡。
// 审批侧:GET 列表 + POST decide;approve 把网段写进 task_scope(source='manual',
// guard 每次工具调用现查 scope,批准即时生效),dismiss 只改状态。
package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/guard"
)

// settingScopeAutoApprove 是「自动批准扩 scope」的全局开关。
//
// 默认关：扩 scope 等于扩大授权边界，必须由人点头。打开后引擎在边界外发现的新网段
// 直接写入 task_scope(source='auto')并自动把 pending 行标成 approved，
// 任务总览的「待授权网段」卡片就不再需要手工点批准。
// 仍然只作用于「侦察发现」这一条路径：引擎不会自己挑目标，只是把已经探到的网段
// 从"待批"变成"已批"。
const settingScopeAutoApprove = "scope_auto_approve"

// scopeAutoApproveOn 读开关（每次调用现读，改完即时生效，不需要重启）。
func (s *Server) scopeAutoApproveOn() bool {
	if s == nil || s.m == nil || s.m.pg == nil {
		return false
	}
	return s.m.pg.GetBool(settingScopeAutoApprove, false)
}

// cSegment24 是 db calcCSegment 的 server 侧小副本(避免为这一个调用导出 db 内部
// 函数):IPv4 → /24,IPv6 → /48,非法 → ""。
func cSegment24(ipStr string) string {
	if ipStr == "" {
		return ""
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return ""
	}
	if ip.To4() != nil {
		parts := strings.Split(ipStr, ".")
		if len(parts) == 4 {
			return parts[0] + "." + parts[1] + "." + parts[2] + ".0/24"
		}
		return ""
	}
	_, ipnet, err := net.ParseCIDR(ipStr + "/48")
	if err != nil {
		return ""
	}
	return ipnet.String()
}

// reconRegisterPendingScope 对侦察新发现的 IP 逐个过当前任务 scope(guard 同款
// scopeRulesFromRows + ScopeMatcher):ScopeOut 的按段聚合 UpsertPendingScope;
// 首次登记(created)往任务活动流写一张待授权通知卡。ScopeUnknown(任务无任何
// scope 规则)时 Check 不会返回 ScopeOut,天然整批跳过。
func (s *Server) reconRegisterPendingScope(taskID int64, ips map[string]bool) {
	as := s.m.Assets()
	if as == nil || taskID <= 0 || len(ips) == 0 {
		return
	}
	rows, err := as.ListTaskScope(taskID)
	if err != nil {
		return
	}
	matcher := guard.NewScopeMatcher(scopeRulesFromRows(rows))
	segExample := map[string]string{} // 网段 → 示例 IP(每段取第一个)
	for ip := range ips {
		if matcher.Check(ip) != guard.ScopeOut {
			continue
		}
		if seg := cSegment24(ip); seg != "" {
			if _, ok := segExample[seg]; !ok {
				segExample[seg] = ip
			}
		}
	}
	for seg, exampleIP := range segExample {
		created, err := as.UpsertPendingScope(taskID, "cidr", seg)
		if err != nil {
			log.Printf("[pendingscope] 任务 %d 登记 %s 失败: %v", taskID, seg, err)
			continue
		}
		if created {
			if s.scopeAutoApproveOn() {
				// 自动批准：直接写进 task_scope 并把 pending 行标成 approved。
				// 失败就退回人工 —— 宁可留一条待批，也不要静默吞掉。
				if err := s.autoApproveScope(taskID, seg, exampleIP); err != nil {
					log.Printf("[pendingscope] 任务 %d 自动批准 %s 失败（转人工）: %v", taskID, seg, err)
					s.notifyPendingScope(taskID, seg, exampleIP)
				}
				continue
			}
			s.notifyPendingScope(taskID, seg, exampleIP)
		}
	}
}

// autoApprovePendingAll 把某任务下所有 pending 网段自动批准（source='auto'）。
//
// 逐条独立、逐条记账，与人工「一键批准」同一套落库路径；失败的那条留在 pending，
// 下次进来再试。用于「刚把开关打开」和「侦察登记新网段」两个时机。
func (s *Server) autoApprovePendingAll(taskID int64) int {
	as := s.m.Assets()
	if as == nil {
		return 0
	}
	rows, err := as.ListPendingScope(taskID, false)
	if err != nil {
		return 0
	}
	n := 0
	for _, row := range rows {
		if row.Status != "pending" {
			continue
		}
		if _, err := as.AddAgentScope(row.TaskID, row.Kind, row.Value,
			fmt.Sprintf("自动批准扩 scope（pending_scope #%d，scope_auto_approve 已开）", row.ID), "auto"); err != nil {
			log.Printf("[pendingscope] 任务 %d 自动批准 %s 写 scope 失败: %v", taskID, row.Value, err)
			continue
		}
		if _, err := as.DecidePendingScope(row.ID, true); err != nil {
			log.Printf("[pendingscope] 任务 %d 自动批准 %s 改状态失败: %v", taskID, row.Value, err)
			continue
		}
		n++
	}
	if n > 0 {
		if t, ok := s.m.Task(strconv.FormatInt(taskID, 10)); ok {
			s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "text",
				Summary: fmt.Sprintf("自动批准扩 scope：本次放行 %d 条网段（scope_auto_approve 已开启）", n)})
		}
	}
	return n
}

// autoApproveScope 把一条待授权网段自动转成已批准（source='auto'）。
//
// 流程与人工批准完全一致：先 AddAgentScope 写 task_scope，再把 pending 行迁移到
// approved —— 保持两条路径落库结果一致，之后无论是看列表还是看活动流都能对上。
func (s *Server) autoApproveScope(taskID int64, seg, exampleIP string) error {
	as := s.m.Assets()
	if as == nil {
		return fmt.Errorf("asset store 未启用")
	}
	if _, err := as.UpsertPendingScope(taskID, "cidr", seg); err != nil {
		return err
	}
	if _, err := as.AddAgentScope(taskID, "cidr", seg,
		"自动批准扩 scope（scope_auto_approve 已开）", "auto"); err != nil {
		return err
	}
	// 找到这一行（可能是刚 upsert 出来的，也可能是之前遗留的 pending）
	rows, err := as.ListPendingScope(taskID, false)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.Kind == "cidr" && row.Value == seg && row.Status == "pending" {
			if _, err := as.DecidePendingScope(row.ID, true); err != nil {
				return err
			}
			break
		}
	}
	t, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if ok {
		detail, _ := json.Marshal(map[string]any{"cidr": seg, "example_ip": exampleIP, "auto": true})
		s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "text",
			Summary: fmt.Sprintf("自动批准扩 scope：%s（示例 IP %s）；scope_auto_approve 已开启", seg, exampleIP),
			Detail:  string(detail)})
	}
	return nil
}

// notifyPendingScope 往任务活动流写一张「新网段待授权」通知卡(仅首次登记调用,
// upsert 幂等保证不刷屏)。
func (s *Server) notifyPendingScope(taskID int64, seg, exampleIP string) {
	t, ok := s.m.Task(strconv.FormatInt(taskID, 10))
	if !ok {
		return
	}
	detail, _ := json.Marshal(map[string]any{
		"cidr": seg, "example_ip": exampleIP,
		"list_api": fmt.Sprintf("/api/tasks/%d/pending-scope", taskID),
	})
	s.engine.emitActivity(t, db.Activity{Worker: "system", Kind: "text",
		Summary: fmt.Sprintf("发现未授权网段 %s(示例 IP %s),已登记待授权;人工批准后才扩 scope", seg, exampleIP),
		Detail:  string(detail)})
}

// GET /api/tasks/{id}/pending-scope — 待授权网段列表(默认只 pending,?all=1 含已决)。
func (s *Server) pendingScopeList(w http.ResponseWriter, r *http.Request) {
	t, ok := s.m.Task(r.PathValue("id"))
	if !ok {
		writeErr(w, 404, "task not found")
		return
	}
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	taskID, _ := strconv.ParseInt(t.ID, 10, 64)
	// 开关打开时先把这条任务上遗留的 pending 自动批掉：
	// 用户刚打开开关的那一刻，之前攒着的网段应该立刻放行，而不是等下一次侦察。
	if s.scopeAutoApproveOn() {
		s.autoApprovePendingAll(taskID)
	}
	items, err := as.ListPendingScope(taskID, r.URL.Query().Get("all") == "1")
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}

// POST /api/pending-scope/{id}/decide {action:"approve"|"dismiss"} — 审批一条登记。
// approve 先把网段写进 task_scope(kind=cidr,source='manual')再迁移状态;dismiss 只
// 迁移状态。幂等:重复同一决定返回现状(200);冲突决定(已 approved 又 dismiss 或
// 反之)返回 409。
func (s *Server) pendingScopeDecide(w http.ResponseWriter, r *http.Request) {
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	id, err := pathID(r, "id")
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	var body struct {
		Action string `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, 400, "invalid JSON")
		return
	}
	approve := body.Action == "approve"
	if body.Action != "approve" && body.Action != "dismiss" {
		writeErr(w, 400, "action 必须是 approve 或 dismiss")
		return
	}
	row, err := as.GetPendingScope(id)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, 404, "pending_scope 条目不存在")
		return
	}
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	desired := "dismissed"
	if approve {
		desired = "approved"
	}
	if row.Status != "pending" {
		if row.Status == desired {
			writeJSON(w, 200, row) // 重复同一决定:幂等返回现状
			return
		}
		writeErr(w, 409, "条目已处置(status="+row.Status+"),冲突决定不予受理")
		return
	}
	if approve {
		if _, err := as.AddAgentScope(row.TaskID, row.Kind, row.Value,
			fmt.Sprintf("人工批准扩 scope(pending_scope #%d)", row.ID), "manual"); err != nil {
			writeErr(w, 400, "写入 task_scope 失败: "+err.Error())
			return
		}
	}
	row, err = as.DecidePendingScope(id, approve)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, row)
}

// pendingScopeApproveAll 一次性批准某个任务下全部 pending 网段。
//
// 为什么要有这个接口而不是让前端循环调单条：
//   ① 48 条 = 48 次 HTTP 往返，浏览器连接池会被占满；
//   ② 每次往返都是独立事务，中途失败留下"批了一半"的状态，前端还得自己收拾；
//   ③ 服务端串行做，前端只发一个请求，拿回汇总。
//
// 不做单一事务原子提交：AddAgentScope 内部要解析域名/查企业/写多张表，
// 把它拆成能在同一事务里跑的成本远大于收益。这里改成"逐条独立、逐条记账"，
// 失败的那几条原样留在 pending 里（status 不变），用户可以重试或单独忽略。
func (s *Server) pendingScopeApproveAll(w http.ResponseWriter, r *http.Request) {
	as := s.m.Assets()
	if as == nil {
		writeErr(w, 503, "asset store 未启用")
		return
	}
	taskID, err := pathID(r, "id")
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	// includeDecided=false：只取还处于 pending 的，已处置过的直接跳过
	rows, err := as.ListPendingScope(taskID, false)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	type failItem struct {
		ID    int64  `json:"id"`
		Value string `json:"value"`
		Error string `json:"error"`
	}
	approved := 0
	fails := []failItem{}
	for _, row := range rows {
		if _, err := as.AddAgentScope(row.TaskID, row.Kind, row.Value,
			fmt.Sprintf("人工批量批准扩 scope(pending_scope #%d)", row.ID), "manual"); err != nil {
			fails = append(fails, failItem{row.ID, row.Value, err.Error()})
			continue
		}
		if _, err := as.DecidePendingScope(row.ID, true); err != nil {
			fails = append(fails, failItem{row.ID, row.Value, err.Error()})
			continue
		}
		approved++
	}
	writeJSON(w, 200, map[string]any{
		"total":    len(rows),
		"approved": approved,
		"failed":   len(fails),
		"errors":   fails,
	})
}
