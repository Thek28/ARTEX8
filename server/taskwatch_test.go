package server

import "testing"

// 卡死判定口径：任务创建后无 worker、或 open 意图过老且无 worker，才算卡死。
// 这里只测判定本身（不依赖 DB），保证"有人干活时绝不误报"。
func TestStuckDecision(t *testing.T) {
	cases := []struct {
		name    string
		status  string
		openOld int
		running int
		want    bool
	}{
		{"running 有 worker，意图很老", "running", 60, 2, false},
		{"running 无 worker，意图很老", "running", 12, 0, true},
		{"running 无 worker，意图还新", "running", 3, 0, false},
		{"created 无 worker，刚建", "created", 1, 0, false},
		{"created 无 worker，超宽限", "created", 5, 0, true},
		{"created 有 worker（罕见）", "created", 9, 1, false},
	}
	for _, c := range cases {
		got := isStuck(c.status, c.openOld, c.running)
		if got != c.want {
			t.Fatalf("%s: got=%v want=%v", c.name, got, c.want)
		}
	}
}
