package server

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

// openTestPG 复用 intranet_probe_test.go 的 skip 语义：没有 ARTEX_PG_DSN
// 或连不上库就跳过，不把环境问题算成测试失败。
func openTestPG(t *testing.T) *db.DB {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v) — skipping", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	t.Cleanup(func() { pg.Close() })
	return pg
}

// TestPurgeExpiredTaskTraffic 验证保留期清理的三条安全边界：
//   - 只删「已结束」任务的流量（done/stopped/exhausted）
//   - 只删超过保留天数的（updated_at < cutoff）
//   - running / created 的任务一个都不碰
//
// 这是 2026-10-30 磁盘打满事故的补充回归：那次之后加了手动清理入口，
// 这个测试守住自动清理不会误删正在跑的任务证据。
func TestPurgeExpiredTaskTraffic(t *testing.T) {
	d := openTestPG(t)
	m := &Manager{pg: d, dir: t.TempDir()}

	// tasks 的 exploration_id 是 NOT NULL 且无默认值，而且带唯一约束
	// （tasks_exploration_id_key）—— 一条 exploration 只能挂一个 task，
	// 所以每个任务都要自带一条。
	mkTask := func(name, status string, ageHours int) int64 {
		t.Helper()
		var expID int64
		if err := d.QueryRow(`INSERT INTO explorations (goal) VALUES ($1) RETURNING id`,
			"cleanup retention test: "+name).Scan(&expID); err != nil {
			t.Fatalf("建 exploration: %v", err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID) })

		var id int64
		err := d.QueryRow(`
			INSERT INTO tasks (name, description, goal, status, exploration_id, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5, now(), now() - make_interval(hours => $6))
			RETURNING id`, name, "cleanup retention test", "test", status, expID, ageHours).Scan(&id)
		if err != nil {
			t.Fatalf("插入任务 %s: %v", name, err)
		}
		t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, id) })
		return id
	}

	oldDone := mkTask("老任务已结束", "done", 24*40) // 40 天前
	newDone := mkTask("新任务已结束", "done", 24*2)  // 2 天前
	running := mkTask("还在跑", "running", 24*40) // 40 天前但仍在跑

	// 每个任务造一个流量目录，塞 1 KB
	mkTraffic := func(id int64) string {
		p := filepath.Join(m.dir, "traffic-tasks", itoa(id), "_index")
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "index.sqlite"), make([]byte, 1024), 0o644); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(m.dir, "traffic-tasks", itoa(id))
	}
	pOld := mkTraffic(oldDone)
	pNew := mkTraffic(newDone)
	pRun := mkTraffic(running)

	// 保留 30 天：只有 40 天前的已结束任务该被清
	n, freed, err := m.purgeExpiredTaskTraffic(30)
	if err != nil {
		t.Fatalf("清理失败: %v", err)
	}
	if n != 1 {
		t.Errorf("删了 %d 个目录，want 1", n)
	}
	if freed < 1024 {
		t.Errorf("释放 %d 字节，want >= 1024", freed)
	}

	// ① 40 天前的已结束 → 删了
	if _, e := os.Stat(pOld); !os.IsNotExist(e) {
		t.Errorf("过期已结束任务的流量应被删，但还在: %s", pOld)
	}
	// ② 2 天前的已结束 → 留着
	if _, e := os.Stat(pNew); e != nil {
		t.Errorf("未过期任务的流量不该删: %v", e)
	}
	// ③ 40 天前但仍在跑 → 绝不能删
	if _, e := os.Stat(pRun); e != nil {
		t.Errorf("running 任务的流量绝不能被删: %v", e)
	}
}

// TestPurgeExpiredTaskTrafficDisabled 保留期 <= 0 时什么都不做。
func TestPurgeExpiredTaskTrafficDisabled(t *testing.T) {
	m := &Manager{dir: t.TempDir()}
	for _, days := range []int{0, -1} {
		n, freed, err := m.purgeExpiredTaskTraffic(days)
		if err != nil {
			t.Errorf("days=%d 应静默返回，得到 err %v", days, err)
		}
		if n != 0 || freed != 0 {
			t.Errorf("days=%d 不该删任何东西，得到 n=%d freed=%d", days, n, freed)
		}
	}
}

// TestTrafficRetentionDaysParse 设置值的解析与回落。
func TestTrafficRetentionDaysParse(t *testing.T) {
	d := openTestPG(t)
	m := &Manager{pg: d, dir: t.TempDir()}

	// 无设置 → 默认（关闭）
	if got := m.trafficRetentionDays(); got != defaultTrafficRetentionDays {
		t.Errorf("未设置时 = %d, want %d", got, defaultTrafficRetentionDays)
	}

	// 正常值
	if err := m.SetTrafficRetentionDays(7); err != nil {
		t.Fatal(err)
	}
	if got := m.trafficRetentionDays(); got != 7 {
		t.Errorf("设 7 后 = %d, want 7", got)
	}

	// 非法值 → 回落默认
	_ = d.SetSetting(settingTrafficRetentionDays, "abc")
	if got := m.trafficRetentionDays(); got != defaultTrafficRetentionDays {
		t.Errorf("非法值应回落 %d，得到 %d", defaultTrafficRetentionDays, got)
	}

	// 负数写入会被夹到 0
	_ = m.SetTrafficRetentionDays(-5)
	if got := m.trafficRetentionDays(); got != 0 {
		t.Errorf("负数应夹到 0，得到 %d", got)
	}

	_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, settingTrafficRetentionDays)
}

var _ = time.Now // 保留 time 引用，避免将来删改时编译失败
