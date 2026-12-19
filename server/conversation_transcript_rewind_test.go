package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeTurns 造一个 n 轮的 transcript（每轮 user + assistant）。
func writeTurns(t *testing.T, dir, key string, n int) string {
	t.Helper()
	tdir := filepath.Join(dir, "transcripts")
	if err := os.MkdirAll(tdir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tdir, key+".jsonl")
	line := func(role, text string) string {
		b, _ := json.Marshal(map[string]any{
			"type": "message",
			"message": map[string]any{
				"role":    role,
				"content": []map[string]any{{"type": "text", "text": text}},
			},
		})
		return string(b)
	}
	var lines []string
	for i := 1; i <= n; i++ {
		lines = append(lines, line("user", "问题"+strconv.Itoa(i)))
		lines = append(lines, line("assistant", "回答"+strconv.Itoa(i)))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestDropLastTurns 验证「只丢最后 N 轮」的语义。
//
// 这是撤回正确性的关键：按"丢几轮"而不是"留几轮"，才不会因为数据库计数与
// transcript 轮数对不上而误删历史（曾经 183 KB 被截到 1.4 KB）。
func TestDropLastTurns(t *testing.T) {
	cases := []struct {
		name     string
		turns    int
		drop     int
		wantTurn int      // 应保留几轮
		wantHas  []string // 应保留
		wantGone []string // 应消失
	}{
		{"三轮丢一轮", 3, 1, 2, []string{"问题1", "回答1", "问题2", "回答2"}, []string{"问题3", "回答3"}},
		{"两轮丢一轮", 2, 1, 1, []string{"问题1", "回答1"}, []string{"问题2", "回答2"}},
		{"一轮丢一轮", 1, 1, 0, nil, []string{"问题1", "回答1"}},
		{"十轮丢一轮", 10, 1, 9, []string{"问题1", "问题9", "回答9"}, []string{"问题10", "回答10"}},
		{"丢两轮", 5, 2, 3, []string{"问题1", "问题3"}, []string{"问题4", "问题5"}},
		{"drop 大于总轮数则不动", 2, 5, 2, []string{"问题1", "问题2"}, nil},
		{"drop 0 不动", 2, 0, 2, []string{"问题1", "问题2"}, nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := writeTurns(t, dir, "conv-7", c.turns)
			if _, err := dropLastTurns(path, c.drop); err != nil {
				t.Fatalf("dropLastTurns: %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			body := strings.TrimRight(string(raw), "\n")
			gotTurns := strings.Count(body, `"role":"user"`)
			if gotTurns != c.wantTurn {
				t.Fatalf("保留轮数 = %d，应为 %d。内容:\n%s", gotTurns, c.wantTurn, body)
			}
			for _, s := range c.wantHas {
				if !strings.Contains(body, s) {
					t.Fatalf("应保留 %q，实际:\n%s", s, body)
				}
			}
			for _, s := range c.wantGone {
				if body != "" && strings.Contains(body, s) {
					t.Fatalf("不应残留 %q，实际:\n%s", s, body)
				}
			}
			if _, err := os.Stat(path + ".rewind.tmp"); !os.IsNotExist(err) {
				t.Fatal("残留了临时文件")
			}
		})
	}
}

// TestDropLastTurnsMissingFile 新会话还没有 transcript 时不该报错。
func TestDropLastTurnsMissingFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := dropLastTurns(filepath.Join(dir, "nope.jsonl"), 1); err != nil {
		t.Fatalf("不存在的文件不该报错: %v", err)
	}
}

// TestDropLastTurnsKeepsUnknownLines 未识别的行（不是 message 类型）夹在中间时，
// 应该跟着它所属的那一轮一起被保留/丢弃，不会被误判成轮次边界。
func TestDropLastTurnsKeepsUnknownLines(t *testing.T) {
	dir := t.TempDir()
	tdir := filepath.Join(dir, "transcripts")
	os.MkdirAll(tdir, 0o755)
	path := filepath.Join(tdir, "conv-9.jsonl")

	lines := []string{
		`{"type":"message","message":{"role":"user","content":"q1"}}`,
		`{"type":"summary","summary":"中间夹一条非 message"}`,
		`{"type":"message","message":{"role":"assistant","content":"a1"}}`,
		`{"type":"message","message":{"role":"user","content":"q2"}}`,
		`{"type":"message","message":{"role":"assistant","content":"a2"}}`,
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600)

	if _, err := dropLastTurns(path, 1); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	body := string(raw)
	if !strings.Contains(body, "q1") || !strings.Contains(body, "summary") || !strings.Contains(body, "a1") {
		t.Fatalf("第一轮应完整保留（含中间的 summary 行）:\n%s", body)
	}
	if strings.Contains(body, "q2") || strings.Contains(body, "a2") {
		t.Fatalf("第二轮应被删掉:\n%s", body)
	}
}
