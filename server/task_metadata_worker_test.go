package server

import (
	"os"
	"testing"

	pgdb "github.com/Autumn-27/artex/db"
)

// 任务级并发数（worker_count）保存后必须立刻反映在内存任务对象上：
// DTO 与 engine.desiredWorkers 都读 t.WorkerCount，漏同步会让界面一直显示
// "跟随全局"，用户以为没保存成功（2026-12-10 现场：设 5，界面仍是 10）。
//
// 这里只测「DB 写入后内存对象同步」这一层，不碰 HTTP 与授权闸：
// 直接构造 Manager + 一条任务，调用 UpdateTaskMetadata，再读 lifecycle 快照。
func TestUpdateTaskMetadataSyncsWorkerCountAndRemark(t *testing.T) {
	dsn := os.Getenv("ARTEX_PG_DSN")
	if dsn == "" {
		t.Skip("ARTEX_PG_DSN 未设置")
	}
	d, err := pgdb.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	m := &Manager{pg: d, dir: t.TempDir()}
	task, err := d.CreateTask("meta-sync", "meta-sync", nil, 0, 0)
	if err != nil {
		t.Fatalf("建任务失败: %v", err)
	}
	t.Cleanup(func() {
		d.Exec(`DELETE FROM task_scope WHERE task_id = $1`, task.ID)
		d.Exec(`DELETE FROM tasks WHERE id = $1`, task.ID)
	})

	// 挂进 manager 的任务表（UpdateTaskMetadata 从这里取内存对象）
	mt := taskFromPG(task, nil, nil, d, nil, nil)
	m.tasks = map[string]*Task{mt.ID: mt}

	workers := 5
	remark := "并发改 5"
	updated, err := m.UpdateTaskMetadata(mt.ID, pgdb.TaskPatch{WorkerCount: &workers, Remark: &remark})
	if err != nil {
		t.Fatalf("UpdateTaskMetadata: %v", err)
	}
	if updated == nil {
		t.Fatal("更新后应返回任务对象")
	}
	snap := updated.lifecycleSnapshot()
	if snap.WorkerCount != 5 {
		t.Fatalf("内存 worker_count 应为 5，实际 %d（界面会显示跟随全局）", snap.WorkerCount)
	}
	if snap.Remark != remark {
		t.Fatalf("内存 remark 应为 %q，实际 %q", remark, snap.Remark)
	}
	if dto := taskDTO(updated, updated.Status); dto.WorkerCount != 5 {
		t.Fatalf("DTO worker_count 应为 5，实际 %d", dto.WorkerCount)
	}
}
