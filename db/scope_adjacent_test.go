package db

import "testing"

// 自动批准只放行「与基线相邻」的扩展：
//
//	· 同根域（含基线子域的兄弟子域）→ 相邻
//	· 基线网段内的 IP → 相邻
//	· 跨根域 / 网段外 → 不相邻（仍走人工审批）
func TestScopeAdjacentToBase(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()
	as := d.Assets()

	// task_scope 对 tasks 有外键，先建一条真任务
	task, err := d.CreateTask("adjacency test", "adjacency test", nil, 0, 0)
	if err != nil {
		t.Fatalf("建测试任务失败: %v", err)
	}
	taskID := task.ID
	t.Cleanup(func() {
		d.Exec(`DELETE FROM task_scope WHERE task_id = $1`, taskID)
		d.Exec(`DELETE FROM tasks WHERE id = $1`, taskID)
	})
	if _, err := as.AddAgentScope(taskID, "root_domain", "adjacency-example.com", "test base", "manual"); err != nil {
		t.Fatalf("写域名基线失败: %v", err)
	}
	if _, err := as.AddAgentScope(taskID, "cidr", "203.0.113.0/24", "test base", "manual"); err != nil {
		t.Fatalf("写网段基线失败: %v", err)
	}

	cases := []struct {
		kind, value string
		want        bool
		why         string
	}{
		{"subdomain", "api.adjacency-example.com", true, "同根域子域"},
		{"root_domain", "adjacency-example.com", true, "基线本身"},
		{"subdomain", "evil.adjacency-other.net", false, "跨根域"},
		{"subdomain", "bucket.s3.amazonaws.com", false, "云存储跨根域"},
		{"ip", "203.0.113.9", true, "基线网段内"},
		{"ip", "198.51.100.7", false, "网段外"},
		{"cidr", "203.0.113.0/28", true, "/28 落在基线 /24 内"},
	}
	for _, c := range cases {
		got := as.ScopeAdjacentToBase(taskID, c.kind, c.value)
		if got != c.want {
			t.Errorf("%s %s: got %v want %v (%s)", c.kind, c.value, got, c.want, c.why)
		}
	}
}

// 没有基线时不放行（首次建基线走另一条分支）。
func TestScopeAdjacentNoBase(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()
	if d.Assets().ScopeAdjacentToBase(2147483000, "subdomain", "api.example.com") {
		t.Fatal("无基线时不该判为相邻")
	}
}
