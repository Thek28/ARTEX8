package server

import (
	"database/sql"
	"log"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestMain acquires a PostgreSQL advisory lock (7337741002) for the entire
// server test suite so cross-package DELETE cleanup races with db/agent
// packages are avoided when running `go test ./...`.
func TestMain(m *testing.M) {
	// Init3 现在是空实现。
	//
	// 0.3.63 起授权机制整个移除：原来 Handler() 最外层挂的 _g3 拦截器会读进程级
	// 标志 _s3，未授权时对所有路径返回伪装成 "404 page not found" 的纯文本，
	// 测试进程没有 license.dat，必须在这里 Init3(true) 才能跑通 HTTP 测试。
	// 拦截器没了，这行留着只是为了减少 diff —— 它什么都不做。
	Init3(true)

	// 子进程模式：本进程被当成一个 stdio MCP server 拉起来（见
	// mcpdiscover_test.go 的 runFakeMCPChild）。必须最先处理——子进程不碰数据库、
	// 不进 m.Run()，只按模式扮演 server。
	if mode := os.Getenv("ARTEX_TEST_MCP_MODE"); mode != "" {
		runFakeMCPChild(mode)
		os.Exit(0)
	}
	dsn, _, err := db.DSN()
	if err != nil {
		os.Exit(m.Run())
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil || conn.Ping() != nil {
		os.Exit(m.Run())
	}
	defer conn.Close()
	if _, err := conn.Exec(`SELECT pg_advisory_lock(7337741002)`); err != nil {
		os.Exit(m.Run())
	}
	defer conn.Exec(`SELECT pg_advisory_unlock(7337741002)`) //nolint:errcheck
	sweepAbandonedTasks(dsn, conn)
	os.Exit(m.Run())
}

// sweepAbandonedTasks 把测试库里的**非终态遗留任务**收尾成 done。
//
// 每次 NewManager 都会 ListTasks() 并给非终态任务拉起 planner/worker 循环 ——
// 于是历史上任何一次被中断的测试（t.Fatal / 超时 / Ctrl-C 之后 cleanup 没跑完）
// 留下的 created 任务，都会在**之后每一次**构造 Manager 的测试里复活成后台写手：
// 它们往数据目录和库里写，等到 t.TempDir() 清理时就撞成
// "TempDir RemoveAll cleanup: ... The directory is not empty"（POSIX 容忍删除非空
// 目录，Windows 不容忍），或者刷出 "sql: database is closed" 噪声。
//
// 只在测试库上跑（库名必须以 _test 结尾，与 db 包的 guardTestDsn 同一口径）；
// 生产库永远不碰。测试自己创建的任务由各自的 t.Cleanup 负责删除，这里只负责
// 清历史欠账。
func sweepAbandonedTasks(dsn string, conn *sql.DB) {
	u, err := url.Parse(dsn)
	if err != nil {
		return
	}
	name := strings.TrimPrefix(u.Path, "/")
	if !(strings.HasSuffix(name, "_test") || strings.Contains(name, "_test_")) {
		log.Printf("[testmain] 目标库 %q 不像测试库，跳过遗留任务收尾", name)
		return
	}
	res, err := conn.Exec(`UPDATE tasks SET status='done', paused=true
		WHERE status NOT IN ('done','failed','timeout')`)
	if err != nil {
		log.Printf("[testmain] 遗留任务收尾失败（不影响测试）: %v", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("[testmain] 已把 %d 个非终态遗留任务收尾为 done，避免 NewManager 复活它们", n)
	}
}
