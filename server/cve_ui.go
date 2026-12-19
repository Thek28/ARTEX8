package server

// CVE 语料前台（/function/cve，侧边栏「资产情报 → 资产拦截」下方）与 API。
//
//   GET  /api/cve/status      语料是否可用、总量、各年份条数、最近同步时间、是否正在同步
//   GET  /api/cve/search      q / vendor / product / year / limit，返回 {items,total,limit,mode}
//   GET  /api/cve/sync        后台同步任务状态 {running,message,last:{fetched,written,errors},last_at}
//   POST /api/cve/sync        启动一次 NVD 增量（默认从 meta.last_sync_utc 回看 2 天到当前）
//   POST /api/cve/sync/stop   停止正在进行的同步（SIGKILL 子进程；SQLite 事务自动回滚）
//
// 同步直接调用同一容器内的 redteam/cve_tools/cve_sync.py；另有宿主 cron 每日 04:20 兜底。
// 语料只读打开，独立于 knowledge.db。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

func openCVEDBReadOnly(path string) (*sql.DB, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro&_pragma=busy_timeout(8000)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func (s *Server) apiCVEStatus(w http.ResponseWriter, r *http.Request) {
	path := cveDBPath(s)
	db, err := openCVEDBReadOnly(path)
	if err != nil {
		writeJSON(w, 200, map[string]any{
			"enabled": false,
			"hint":    "CVE 语料库未找到（" + path + "）。请把 cve.db 放到 redteam/ 目录，或用 cve_sync.py 回填语料。",
		})
		return
	}
	defer db.Close()

	var total int
	_ = db.QueryRowContext(r.Context(), "SELECT count(*) FROM cve").Scan(&total)
	years := make([]string, 0, 6)
	if rs, qerr := db.QueryContext(r.Context(), "SELECT year, count(*) FROM cve GROUP BY year ORDER BY year DESC LIMIT 6"); qerr == nil {
		for rs.Next() {
			var y, c int
			if rs.Scan(&y, &c) == nil {
				years = append(years, fmt.Sprintf("%d:%d", y, c))
			}
		}
		_ = rs.Close()
	}
	meta := map[string]string{}
	if mr, merr := db.QueryContext(r.Context(), "SELECT key, value FROM meta"); merr == nil {
		for mr.Next() {
			var k, v sql.NullString
			if mr.Scan(&k, &v) == nil && k.Valid {
				meta[k.String] = v.String
			}
		}
		_ = mr.Close()
	}
	snap := cveSyncMgr.snapshot()
	writeJSON(w, 200, map[string]any{
		"enabled":   true,
		"total":     total,
		"years":     years,
		"syncing":   snap["running"],
		"last_sync": meta["last_sync_utc"],
		"source":    "NVD API 2.0 / JSON 2.0 feeds",
	})
}

type cveItemJSON struct {
	ID        string   `json:"id"`
	Year      int      `json:"year"`
	Vendor    string   `json:"vendor"`
	Products  string   `json:"products"`
	Published string   `json:"published"`
	Desc      string   `json:"desc"`
	Refs      []string `json:"refs"`
}

func (s *Server) apiCVESearch(w http.ResponseWriter, r *http.Request) {
	path := cveDBPath(s)
	db, err := openCVEDBReadOnly(path)
	if err != nil {
		writeErr(w, 503, "CVE 语料库不可用："+err.Error())
		return
	}
	defer db.Close()

	q := r.URL.Query()
	kw := strings.TrimSpace(q.Get("q"))
	vendor := strings.TrimSpace(q.Get("vendor"))
	product := strings.TrimSpace(q.Get("product"))
	limit := 100
	if ls := strings.TrimSpace(q.Get("limit")); ls != "" {
		if n, perr := strconv.Atoi(ls); perr == nil {
			limit = n
		}
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 200 {
		limit = 200
	}
	var yearPtr *int
	if ys := strings.TrimSpace(q.Get("year")); ys != "" {
		n, perr := strconv.Atoi(ys)
		if perr != nil || n < 1999 || n > 2100 {
			writeErr(w, 400, "年份格式不正确，应为 1999-2100 的整数，如 2024")
			return
		}
		yearPtr = &n
	}

	rows, total, mode, qerr := cveQuery(r.Context(), db, kw, yearPtr, vendor, product, limit)
	if qerr != nil {
		writeErr(w, 500, "检索失败："+qerr.Error())
		return
	}
	items := make([]cveItemJSON, 0, len(rows))
	for _, row := range rows {
		it := cveItemJSON{ID: row.id, Vendor: row.vendor.String, Products: row.products.String, Published: row.published.String, Desc: row.desc.String}
		if row.year.Valid {
			it.Year = int(row.year.Int64)
		}
		refs := []string{}
		if raw := strings.TrimSpace(row.refs.String); raw != "" {
			_ = jsonUnmarshalStringSlice(raw, &refs)
		}
		it.Refs = refs
		items = append(items, it)
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": total, "limit": limit, "mode": mode})
}

// jsonUnmarshalStringSlice 独立出来便于测试（不引入额外依赖）。
func jsonUnmarshalStringSlice(raw string, out *[]string) error {
	return jsonUnmarshal([]byte(raw), out)
}

// ---------- 后台同步任务（单实例） ----------

type cveSyncManager struct {
	mu       sync.Mutex
	running  bool
	cancel   context.CancelFunc
	message  string
	fetched  int
	written  int
	errors   []string
	started  string
	finished string
	lastAt   string
}

var cveSyncMgr = &cveSyncManager{errors: []string{}}

var cveSyncSummaryRe = regexp.MustCompile(`records=(\d+) added=(\d+) updated=(\d+)`)

func (m *cveSyncManager) snapshot() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	errs := append([]string{}, m.errors...)
	return map[string]any{
		"running":     m.running,
		"message":     m.message,
		"started_at":  m.started,
		"finished_at": m.finished,
		"last_at":     m.lastAt,
		"last": map[string]any{
			"fetched": m.fetched,
			"written": m.written,
			"errors":  errs,
		},
	}
}

func (s *Server) apiCVESyncStatus(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, cveSyncMgr.snapshot())
}

func (s *Server) apiCVESyncStart(w http.ResponseWriter, r *http.Request) {
	cveSyncMgr.mu.Lock()
	if cveSyncMgr.running {
		cveSyncMgr.mu.Unlock()
		writeJSON(w, 409, map[string]any{"error": "已有同步任务在运行，请等待完成或先停止", "running": true})
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	cveSyncMgr.running = true
	cveSyncMgr.cancel = cancel
	cveSyncMgr.message = "正在从 NVD 拉取增量（无 API key 时限速约 6 秒/页）…"
	cveSyncMgr.fetched, cveSyncMgr.written = 0, 0
	cveSyncMgr.errors = []string{}
	cveSyncMgr.started = time.Now().Format("2006-01-02 15:04:05")
	cveSyncMgr.finished = ""
	cveSyncMgr.mu.Unlock()

	script := filepath.Join(filepath.Dir(cveDBPath(s)), "cve_tools", "cve_sync.py")
	dbPath := cveDBPath(s)
	go func() {
		out, err := runCVESyncScript(ctx, script, dbPath)
		cveSyncMgr.mu.Lock()
		defer cveSyncMgr.mu.Unlock()
		cveSyncMgr.running = false
		cveSyncMgr.cancel = nil
		cveSyncMgr.finished = time.Now().Format("2006-01-02 15:04:05")
		if ctx.Err() == context.Canceled {
			cveSyncMgr.message = "已停止同步（未完成的批次已回滚，下次会从上次成功位置继续）"
			return
		}
		if err != nil {
			tail := strings.TrimSpace(out)
			if len(tail) > 400 {
				tail = tail[len(tail)-400:]
			}
			if tail != "" {
				cveSyncMgr.message = "同步失败：" + err.Error() + "；输出尾部：" + tail
				cveSyncMgr.errors = []string{tail}
			} else {
				cveSyncMgr.message = "同步失败：" + err.Error()
				cveSyncMgr.errors = []string{err.Error()}
			}
			return
		}
		// 解析最后一次 "=== incremental done: records=N added=A updated=U ...""
		matches := cveSyncSummaryRe.FindAllStringSubmatch(out, -1)
		if len(matches) > 0 {
			last := matches[len(matches)-1]
			fetched, _ := strconv.Atoi(last[1])
			added, _ := strconv.Atoi(last[2])
			updated, _ := strconv.Atoi(last[3])
			cveSyncMgr.fetched = fetched
			cveSyncMgr.written = added + updated
			cveSyncMgr.message = fmt.Sprintf("同步完成：拉到 %d 条，写入 %d 条（新增 %d / 更新 %d）", fetched, added+updated, added, updated)
		} else {
			cveSyncMgr.message = "同步完成"
		}
		cveSyncMgr.lastAt = cveSyncMgr.finished
	}()

	writeJSON(w, 200, map[string]any{"ok": true, "running": true})
}

func (s *Server) apiCVESyncStop(w http.ResponseWriter, _ *http.Request) {
	cveSyncMgr.mu.Lock()
	if !cveSyncMgr.running || cveSyncMgr.cancel == nil {
		cveSyncMgr.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": false, "message": "当前没有正在进行的同步"})
		return
	}
	cancel := cveSyncMgr.cancel
	cveSyncMgr.message = "正在停止…"
	cveSyncMgr.mu.Unlock()
	cancel()
	writeJSON(w, 200, map[string]any{"ok": true, "message": "已请求停止"})
}

// runCVESyncScript 运行容器内的 cve_sync.py（默认增量：从 meta.last_sync_utc 回看 2 天到当前）。
func runCVESyncScript(ctx context.Context, script, dbPath string) (string, error) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if p, e2 := exec.LookPath("python"); e2 == nil {
			py = p
		} else {
			return "", fmt.Errorf("找不到 python3 解释器: %v", err)
		}
	}
	if _, serr := os.Stat(script); serr != nil {
		return "", fmt.Errorf("同步脚本不存在: %s", script)
	}
	cmd := exec.CommandContext(ctx, py, script)
	cmd.Env = append(os.Environ(), "ARTEX_CVE_DB="+dbPath, "PYTHONUNBUFFERED=1")
	out, runErr := cmd.CombinedOutput()
	return string(out), runErr
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }
