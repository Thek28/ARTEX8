package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestScanTaskTraffic 验证任务流量的扫描分类：
//   - 任务已从 DB 删除 → 进 orphan（可整类清）
//   - 任务还在        → 每任务一条 perTask（用户自己挑）
//   - 状态决定 hint 措辞（进行中要警告，已结束只提回溯）
//
// 这是 2026-10-30 那次磁盘打满事故的回归测试：traffic-tasks 当时完全不在
// 清理清单里，堆到 24 GB 把 50 GB 磁盘吃光，PostgreSQL 写不进去，登录报
// 「数据源暂时不可用」。
func TestScanTaskTraffic(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "traffic-tasks")

	// 造三个任务目录，每个塞点文件撑大小
	mk := func(id string, files ...string) {
		d := filepath.Join(dir, id)
		if err := os.MkdirAll(filepath.Join(d, "_index"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			p := filepath.Join(d, "_index", f)
			if err := os.WriteFile(p, []byte(strings.Repeat("x", 100)), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	mk("1", "index.sqlite")                     // 无主
	mk("2", "index.sqlite", "index.sqlite-wal") // 进行中
	mk("3", "index.sqlite")                     // 已结束
	// 非数字目录应被忽略
	if err := os.MkdirAll(filepath.Join(dir, "_ca"), 0o755); err != nil {
		t.Fatal(err)
	}

	metas := map[int64]taskMeta{
		2: {Status: "running", Name: "测试进行中任务"},
		3: {Status: "done", Name: "已完成的"},
	}

	orphan, perTask := scanTaskTraffic(dir, metas, nil)

	// ① 无主的归 orphan
	if orphan.entry.Key != junkOrphanTaskTraffic {
		t.Errorf("orphan key = %q, want %q", orphan.entry.Key, junkOrphanTaskTraffic)
	}
	if orphan.entry.Count != 1 {
		t.Errorf("orphan count = %d, want 1", orphan.entry.Count)
	}
	if len(orphan.paths) != 1 || !strings.HasSuffix(orphan.paths[0], string(os.PathSeparator)+"1") {
		t.Errorf("orphan paths = %v, 应只含任务 1", orphan.paths)
	}
	if orphan.entry.Bytes <= 0 {
		t.Errorf("orphan bytes = %d, 应大于 0", orphan.entry.Bytes)
	}

	// ② 有主的每任务一条
	if len(perTask) != 2 {
		t.Fatalf("perTask 数量 = %d, want 2", len(perTask))
	}

	byKey := map[string]cleanupTarget{}
	for _, pt := range perTask {
		byKey[pt.entry.Key] = pt
	}

	t2, ok := byKey[junkTaskTrafficPrefix+"2"]
	if !ok {
		t.Fatalf("缺 task_traffic:2；实际 keys: %v", keysOf(perTask))
	}
	if !strings.Contains(t2.entry.Hint, "running") {
		t.Errorf("进行中任务的 hint 应含状态 running，实际 %q", t2.entry.Hint)
	}
	if !strings.Contains(t2.entry.Hint, "中断") {
		t.Errorf("进行中任务的 hint 应警告会中断，实际 %q", t2.entry.Hint)
	}
	if !strings.Contains(t2.entry.Label, "测试进行中任务") {
		t.Errorf("label 应带任务名，实际 %q", t2.entry.Label)
	}
	// 任务 2 有两个文件 → 比任务 3 大
	if t2.entry.Bytes <= 100 {
		t.Errorf("task 2 bytes = %d, 应 > 100（两个文件）", t2.entry.Bytes)
	}

	t3, ok := byKey[junkTaskTrafficPrefix+"3"]
	if !ok {
		t.Fatalf("缺 task_traffic:3；实际 keys: %v", keysOf(perTask))
	}
	if !strings.Contains(t3.entry.Hint, "done") {
		t.Errorf("已结束任务的 hint 应含 done，实际 %q", t3.entry.Hint)
	}
	if strings.Contains(t3.entry.Hint, "中断") {
		t.Errorf("已结束任务不该警告中断，实际 %q", t3.entry.Hint)
	}

	// ③ 非数字目录（_ca）不进任何一类
	for _, pt := range perTask {
		if strings.Contains(pt.entry.Key, "_ca") {
			t.Errorf("_ca 不该出现在 perTask: %q", pt.entry.Key)
		}
	}
	if strings.Contains(orphan.entry.Key, "_ca") {
		t.Errorf("_ca 不该出现在 orphan")
	}
}

// TestScanTaskTrafficMissingDir 目录不存在时应返回空结果而不是 panic。
func TestScanTaskTrafficMissingDir(t *testing.T) {
	orphan, perTask := scanTaskTraffic(filepath.Join(t.TempDir(), "nope"), nil, nil)
	if orphan.entry.Count != 0 {
		t.Errorf("目录不存在时 orphan count = %d, want 0", orphan.entry.Count)
	}
	if len(perTask) != 0 {
		t.Errorf("目录不存在时 perTask = %d 条, want 0", len(perTask))
	}
}

// TestScanTaskTrafficNameTruncate 超长任务名要截断，否则列表排版会崩。
func TestScanTaskTrafficNameTruncate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "traffic-tasks")
	if err := os.MkdirAll(filepath.Join(dir, "7"), 0o755); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("很长的任务名字", 10)
	_, perTask := scanTaskTraffic(dir, map[int64]taskMeta{7: {Status: "done", Name: long}}, nil)
	if len(perTask) != 1 {
		t.Fatalf("want 1, got %d", len(perTask))
	}
	// 截断后应含省略号，且明显短于原文
	if !strings.Contains(perTask[0].entry.Label, "…") {
		t.Errorf("超长名字应带省略号，实际 %q", perTask[0].entry.Label)
	}
	if len([]rune(perTask[0].entry.Label)) > 40 {
		t.Errorf("label 太长（%d rune），应截断", len([]rune(perTask[0].entry.Label)))
	}
}

func keysOf(ts []cleanupTarget) []string {
	out := make([]string, 0, len(ts))
	for _, t := range ts {
		out = append(out, t.entry.Key)
	}
	return out
}
