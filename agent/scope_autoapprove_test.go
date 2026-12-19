package agent

// add_task_scope 与「自动批准扩 scope」开关的联动（2026-12-09 修）。
//
// 客户现场：开关打开时 agent 申请的 api.xxx.com 仍躺在待授权里。这批测试锁住行为：
//   · 开关关：相邻扩展也走 pending（保持旧行为）
//   · 开关开 + 相邻（同根域）：直接落 task_scope，不产生 pending
//   · 开关开 + 跨根域：仍旧 pending（不能给自己发通行证）

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/Autumn-27/artex/db"
	actool "github.com/Autumn-27/norma/tool"
)

// 在这个仓库里 actool 的真实包路径以 go.mod 为准，编译期由导入解析。
func findTool(t *testing.T, tools []actool.CoreTool, name string) actool.CoreTool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("工具 %s 未注册", name)
	return nil
}

func newScopeTestToolSet(t *testing.T, autoApprove bool) (*ToolSet, *db.DB, int64) {
	t.Helper()
	dsn := os.Getenv("ARTEX_PG_DSN")
	if dsn == "" {
		t.Skip("ARTEX_PG_DSN 未设置")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { d.Close() })

	task, err := d.CreateTask("scope auto approve", "scope auto approve", nil, 0, 0)
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	t.Cleanup(func() {
		d.Exec(`DELETE FROM task_scope WHERE task_id = $1`, task.ID)
		d.Exec(`DELETE FROM pending_scope WHERE task_id = $1`, task.ID)
		d.Exec(`DELETE FROM tasks WHERE id = $1`, task.ID)
	})
	// 基线：example.com + 一个网段
	if _, err := d.Assets().AddAgentScope(task.ID, "root_domain", "corp-example.com", "base", "manual"); err != nil {
		t.Fatalf("写基线失败: %v", err)
	}
	if _, err := d.Assets().AddAgentScope(task.ID, "cidr", "203.0.113.0/24", "base", "manual"); err != nil {
		t.Fatalf("写网段基线失败: %v", err)
	}

	tsx := NewToolSet(nil, "planner")
	tsx.as = d.Assets()
	tsx.taskID = task.ID
	if autoApprove {
		tsx.SetScopeAutoApprove(func() bool { return true })
	} else {
		tsx.SetScopeAutoApprove(func() bool { return false })
	}
	return tsx, d, task.ID
}

func callAddScope(t *testing.T, tsx *ToolSet, kind, value string) map[string]any {
	t.Helper()
	tool := findTool(t, tsx.PlannerTools(), "add_task_scope")
	raw, _ := json.Marshal(map[string]any{"kind": kind, "value": value, "reason": "test"})
	if _, err := tool.Call(context.Background(), raw, &actool.ToolContext{}); err != nil {
		t.Fatalf("执行 add_task_scope 失败: %v", err)
	}
	return nil
}

// 开关打开：同根域子域直接落库（这是客户被卡住的那条路径）。
func TestAddTaskScopeAutoApproveAdjacentDomain(t *testing.T) {
	tsx, d, taskID := newScopeTestToolSet(t, true)
	callAddScope(t, tsx, "subdomain", "api.corp-example.com")

	rows, err := d.Assets().ListTaskScope(taskID)
	if err != nil {
		t.Fatalf("读 scope 失败: %v", err)
	}
	found := false
	for _, r := range rows {
		if r.Kind == "subdomain" && r.Domain == "api.corp-example.com" {
			found = true
		}
	}
	if !found {
		t.Fatal("同根域子域应被自动批准写入 task_scope")
	}
	pend, err := d.Assets().ListPendingScope(taskID, false)
	if err != nil {
		t.Fatalf("读 pending 失败: %v", err)
	}
	if len(pend) != 0 {
		t.Fatalf("自动批准后不该有 pending，实际 %d 条", len(pend))
	}
}

// 开关打开：跨根域仍要人工审批（防 planner 给自己发通行证）。
func TestAddTaskScopeAutoApproveCrossDomainStillPending(t *testing.T) {
	tsx, d, taskID := newScopeTestToolSet(t, true)
	callAddScope(t, tsx, "subdomain", "bucket.s3.amazonaws.com")

	pend, err := d.Assets().ListPendingScope(taskID, false)
	if err != nil {
		t.Fatalf("读 pending 失败: %v", err)
	}
	if len(pend) == 0 {
		t.Fatal("跨根域必须留 pending 等人工批准")
	}
}

// 开关关闭时：同根域仍按「归属基线」直接写入（这是老行为，与开关无关）
func TestAddTaskScopeSwitchOffSameDomainStillDirect(t *testing.T) {
	tsx, d, taskID := newScopeTestToolSet(t, false)
	callAddScope(t, tsx, "subdomain", "api.corp-example.com")

	pend, err := d.Assets().ListPendingScope(taskID, false)
	if err != nil {
		t.Fatalf("读 pending 失败: %v", err)
	}
	if len(pend) != 0 {
		t.Fatalf("同根域属于基线，开关关闭也不该进待授权（实际 %d 条）", len(pend))
	}
}

// 开关关闭时：跨根域照旧走待授权。
func TestAddTaskScopeSwitchOffCrossDomainPending(t *testing.T) {
	tsx, d, taskID := newScopeTestToolSet(t, false)
	callAddScope(t, tsx, "subdomain", "bucket.s3.amazonaws.com")

	pend, err := d.Assets().ListPendingScope(taskID, false)
	if err != nil {
		t.Fatalf("读 pending 失败: %v", err)
	}
	if len(pend) == 0 {
		t.Fatal("开关关闭时跨根域必须进待授权")
	}
}
