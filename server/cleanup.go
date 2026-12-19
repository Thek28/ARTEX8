package server

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 垃圾清理：任务/对话删除后残留的文件没有统一回收口，这里做一次“只删确定无主”
// 的扫描与清理。原则：
//   - 只碰 dataDir 下的 sessions / transcripts / tasks / archives / stage / tunnels；
//   - 每类都以数据库里的存活 id 为准，数据库查询失败时整体报错，绝不把“查不到”
//     当成“没有”去删；
//   - 清理时重新扫描一遍，而不是直接执行前端传来的路径。

const (
	junkOrphanSessions    = "orphan_sessions"
	junkOrphanTranscripts = "orphan_transcripts"
	junkOrphanTasks       = "orphan_task_dirs"
	junkOrphanArchives    = "orphan_archives"
	junkStaging           = "stale_staging"
	junkStage             = "stale_stage"
	junkTunnels           = "stale_tunnels"
	// junkTaskJunkPrefix 是「任务内部缓存」按任务分组的 key 前缀（task_junk:<id>）。
	// 与 junkOrphanTasks 不同：那个清的是「任务已删」的整目录，
	// 这个清的是活任务内部、worker 留下的浏览器 profile 与 Python 缓存。
	// junkTaskCleanupPrefix 是「按任务清理」的 key 前缀（task_cleanup:<id>）。
	// 一个任务一行，展开后按类别（浏览器缓存 / Python 缓存 / 流量抓包）勾选。
	junkTaskCleanupPrefix = "task_cleanup:"
	// 任务流量抓包（data/traffic-tasks/<taskID>）。
	// 之前完全不在清理清单里，2026-10-30 那次堆到 24 GB 把 50 GB 磁盘吃满，
	// PostgreSQL 写不进去，全站登录报「数据源暂时不可用」。
	// 分成两类：
	//   无主（任务已从 DB 删除）→ orphan_task_traffic，可整类清
	//   有主（任务还在）        → task_traffic:<id>，每任务一条，由用户自己挑
	junkOrphanTaskTraffic = "orphan_task_traffic"
	junkTaskTrafficPrefix = "task_traffic:"
)

// staleAfter 是临时目录允许留守的时长：正在跑的任务可能刚写进去，不能当场删。
const staleAfter = 24 * time.Hour

// cleanupChild 是一类垃圾里的单个可删项（一个会话目录 / 一个任务目录 / 一个文件）。
//
// 加它的原因：分类粒度太粗时用户没法「按需清理」—— 比如「孤儿任务流量 7 项 241 MB」
// 只能整类删，实际可能只想删其中 300 MB 的那个。现在每个子项带独立 Key，前端展开后
// 可以单独勾选，POST 时把这个 Key 传回来就只删它。
type cleanupChild struct {
	Key   string `json:"key"`   // 独立可删的 key，形如 "orphan_sessions:123"
	Name  string `json:"name"`  // 显示名（相对 dataDir 的路径，太长会截断）
	Bytes int64  `json:"bytes"` // 这一项占多少
	Kind  string `json:"kind"`  // "dir" | "file"，前端用来选图标
	// Note 说明「删了会影响什么」。判断依据是这类数据删掉之后能不能再生：
	// 浏览器缓存/markdown 重建即可；样本/输出/扫描结果删了就没了。
	// 空字符串 = 没有额外影响（孤儿残留这类）。
	Note string `json:"note,omitempty"`
}

type cleanupEntry struct {
	Key      string         `json:"key"`
	Label    string         `json:"label"`
	Hint     string         `json:"hint"`
	Count    int            `json:"count"`
	Bytes    int64          `json:"bytes"`
	Sample   []string       `json:"sample,omitempty"`
	Children []cleanupChild `json:"children,omitempty"`
}

type cleanupReport struct {
	Items      []cleanupEntry `json:"items"`
	TotalCount int            `json:"total_count"`
	TotalBytes int64          `json:"total_bytes"`
	DataDir    string         `json:"data_dir"`
}

type cleanupTarget struct {
	entry cleanupEntry
	paths []string
	sizes []int64 // 与 paths 一一对应，避免展开子项时重复 walk 一遍
	// hidden 的子项只用于「按 key 精确删除」，不在扫描报告里单独列一行。
	// 父项把它们的摘要塞进 entry.Children，前端展开后逐个勾选，
	// POST 时把子项的 key 传回来 —— postCleanup 按 key 匹配到这里的 paths。
	hidden bool
}

// GET /api/maintenance/cleanup
func (s *Server) getCleanup(w http.ResponseWriter, r *http.Request) {
	report, err := s.scanCleanup()
	if err != nil {
		writeErr(w, 500, "扫描失败: "+err.Error())
		return
	}
	writeJSON(w, 200, report)
}

// POST /api/maintenance/cleanup  {"keys":["orphan_sessions", ...]}
func (s *Server) postCleanup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keys []string `json:"keys"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	if len(req.Keys) == 0 {
		writeErr(w, 400, "没有选择要清理的类别")
		return
	}
	targets, err := s.cleanupTargets()
	if err != nil {
		writeErr(w, 500, "扫描失败: "+err.Error())
		return
	}
	want := map[string]bool{}
	for _, k := range req.Keys {
		want[k] = true
	}
	var (
		deleted int
		freed   int64
		failed  []string
	)
	for _, t := range targets {
		if !want[t.entry.Key] {
			continue
		}
		for _, p := range t.paths {
			size := pathSize(p)
			if err := os.RemoveAll(p); err != nil {
				failed = append(failed, filepath.Base(p)+": "+err.Error())
				continue
			}
			deleted++
			freed += size
		}
	}
	log.Printf("[cleanup] 删除 %d 项，释放 %.1f MB，失败 %d 项", deleted, float64(freed)/1048576, len(failed))
	writeJSON(w, 200, map[string]any{
		"deleted":     deleted,
		"freed_bytes": freed,
		"failed":      failed,
	})
}

func (s *Server) scanCleanup() (*cleanupReport, error) {
	targets, err := s.cleanupTargets()
	if err != nil {
		return nil, err
	}
	rep := &cleanupReport{DataDir: s.m.dir}
	for _, t := range targets {
		if t.hidden {
			continue // 子项不单独列，它的信息在父项的 Children 里
		}
		rep.Items = append(rep.Items, t.entry)
		rep.TotalCount += t.entry.Count
		rep.TotalBytes += t.entry.Bytes
	}
	return rep, nil
}

// cleanupTargets 汇总所有“无主”路径。调用方负责决定删哪些。
func (s *Server) cleanupTargets() ([]cleanupTarget, error) {
	if s.m == nil || strings.TrimSpace(s.m.dir) == "" {
		return nil, fs.ErrInvalid
	}
	convs, err := s.aliveConversationIDs()
	if err != nil {
		return nil, err
	}
	tasks, err := s.aliveTaskIDs()
	if err != nil {
		return nil, err
	}
	dataDir := s.m.dir
	out := []cleanupTarget{
		scanConvFiles(filepath.Join(dataDir, "sessions"), convs, ""),
		scanConvFiles(filepath.Join(dataDir, "transcripts"), convs, ".jsonl"),
		scanTaskDirs(filepath.Join(dataDir, "tasks"), tasks),
		scanArchives(filepath.Join(dataDir, "archives", "tasks"), tasks),
		scanStale(filepath.Join(dataDir, "archives", "tasks", ".staging"), junkStaging, "归档暂存残留", "归档失败的中间文件，超过 24 小时未动"),
		scanStale(filepath.Join(dataDir, "stage"), junkStage, "文件投递暂存", "上传/投递暂存，超过 24 小时未动"),
		scanStale(filepath.Join(dataDir, "tunnels"), junkTunnels, "隧道临时文件", "隧道运行残留，超过 24 小时未动"),
	}

	// 任务流量：每个任务一个独立抓包库，常年不清会把磁盘吃满。
	// 无主的（任务已删）单独归一类，可整类清；有主的按任务拆开，让用户自己挑。
	metas, merr := s.aliveTaskMeta()
	if merr == nil {
		// 资产摘要：每个任务挂了哪些目标（域名/IP），让用户在清理页能认出
		// 「这条流量是打哪个站的」。查不到就退化成不显示，不影响清理本身。
		assets, _ := s.taskAssetSummary()
		// 孤儿流量（任务已删）单独一类；有主任务的缓存/流量按任务合并成一行
		orphan, _ := scanTaskTraffic(filepath.Join(dataDir, "traffic-tasks"), metas, assets)
		out = append(out, orphan)
		out = append(out, scanPerTaskCleanup(
			filepath.Join(dataDir, "tasks"),
			filepath.Join(dataDir, "traffic-tasks"), metas, assets)...)
	}
	return expandChildren(out), nil
}

// expandChildren 给每个父项展开出可单独删除的子项。
//
// 前端点开一个分类后，要能看到「里面具体有哪些目录/文件、各占多少」，并且能
// 只删其中几个 —— 比如「孤儿任务流量 7 项」，实际可能只想删 300 MB 那个。
//
// 做法：父项 entry.Children 里塞每个子项的摘要（前端渲染），同时为每个子项
// 生成一条 hidden 的 cleanupTarget（key = 父key#子名），postCleanup 按 key
// 匹配到它就能精确删单条。父项自己的 key 仍然保留，前端勾父项 = 整类删。
//
// 上限 60 个子项：再多列表就没法看了，让用户干脆整类删。超出的子项仍然
// 会被父项整类操作覆盖到（父项的 paths 是全的）。
func expandChildren(targets []cleanupTarget) []cleanupTarget {
	const maxChildren = 60
	out := make([]cleanupTarget, 0, len(targets)*2)
	for _, t := range targets {
		// hidden 子项直接原样带出去：它们是「按 key 精确删除」的载体，
		// 不该再被拆成孙项。
		// 已经有 Children 的项也不拆 —— 那是调用方自己按类别分好的组
		// （如「任务 #728」下的 浏览器缓存 / Python 缓存 / 流量抓包），
		// 这里按路径重排会把分类覆盖成 582 个 prof_* 逐条列。
		if len(t.paths) == 0 || t.hidden || len(t.entry.Children) > 0 {
			out = append(out, t)
			continue
		}
		// 按大小配对后排序，大的在前
		type pair struct {
			p string
			s int64
		}
		ps := make([]pair, 0, len(t.paths))
		for i, p := range t.paths {
			var sz int64
			if i < len(t.sizes) {
				sz = t.sizes[i]
			}
			ps = append(ps, pair{p, sz})
		}
		sort.SliceStable(ps, func(i, j int) bool { return ps[i].s > ps[j].s })

		children := make([]cleanupChild, 0, len(ps))
		limit := len(ps)
		if limit > maxChildren {
			limit = maxChildren
		}
		for _, one := range ps[:limit] {
			kind := "dir"
			if info, err := os.Stat(one.p); err == nil && !info.IsDir() {
				kind = "file"
			}
			name := filepath.Base(one.p)
			if len([]rune(name)) > 40 {
				name = string([]rune(name)[:40]) + "…"
			}
			ck := t.entry.Key + "#" + filepath.Base(one.p)
			children = append(children, cleanupChild{
				Key:   ck,
				Name:  name,
				Bytes: one.s,
				Kind:  kind,
			})
			out = append(out, cleanupTarget{
				entry:  cleanupEntry{Key: ck, Label: name, Bytes: one.s, Count: 1},
				paths:  []string{one.p},
				sizes:  []int64{one.s},
				hidden: true,
			})
		}
		t.entry.Children = children
		out = append(out, t)
	}
	return out
}

// taskMeta 是清理扫描需要的最小任务信息（状态 + 名字，用于给提示）。
type taskMeta struct {
	Status string
	Name   string
}

// taskAssetSummary 返回每个任务关联的目标摘要（域名/IP），形如
// "wejoyes.com +3"。只取前几个做主展示，避免 hint 太长撑破列表。
func (s *Server) taskAssetSummary() (map[int64]string, error) {
	rows, err := s.m.pg.Query(`
		SELECT l.task_id,
		       COALESCE(NULLIF(a.domain,''), NULLIF(a.root_domain,''), NULLIF(a.ip,''), NULLIF(a.url,''))
		FROM task_asset_links l
		JOIN assets a ON a.id = l.asset_id
		WHERE COALESCE(NULLIF(a.domain,''), NULLIF(a.root_domain,''), NULLIF(a.ip,''), NULLIF(a.url,'')) IS NOT NULL
		ORDER BY l.task_id, l.asset_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	seen := map[int64][]string{}
	for rows.Next() {
		var tid int64
		var host string
		if err := rows.Scan(&tid, &host); err != nil {
			continue
		}
		seen[tid] = append(seen[tid], host)
	}
	out := make(map[int64]string, len(seen))
	for tid, hosts := range seen {
		head := hosts[0]
		if len(head) > 28 {
			head = head[:28] + "…"
		}
		if n := len(hosts) - 1; n > 0 {
			out[tid] = head + " +" + strconv.Itoa(n)
		} else {
			out[tid] = head
		}
	}
	return out, rows.Err()
}

// aliveTaskMeta 返回未删除任务的状态。查询失败时由调用方决定跳过（不删任何东西）。
func (s *Server) aliveTaskMeta() (map[int64]taskMeta, error) {
	rows, err := s.m.pg.Query(`SELECT id, status, coalesce(name,'') FROM tasks WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]taskMeta{}
	for rows.Next() {
		var id int64
		var m taskMeta
		if err := rows.Scan(&id, &m.Status, &m.Name); err != nil {
			continue
		}
		out[id] = m
	}
	return out, rows.Err()
}

// scanTaskTraffic 扫 data/traffic-tasks 下的每个任务抓包库。
//
// 返回两项：
//   - 无主的那一类（任务已从 DB 删除，目录还在）—— 可以整类清
//   - 有主的每任务一条（key=task_traffic:<id>）—— 由用户按大小和状态自己挑
//
// 正在跑（running/created）的任务也列出来，但 hint 里明确写「正在使用，删了会中断」，
// 让用户知道风险，不自作主张替他过滤 —— 磁盘满了的时候他可能就是要中断它。
func scanTaskTraffic(dir string, metas map[int64]taskMeta, assets map[int64]string) (cleanupTarget, []cleanupTarget) {
	orphan := cleanupTarget{entry: cleanupEntry{
		Key:   junkOrphanTaskTraffic,
		Label: "孤儿任务流量",
		Hint:  "任务已删除，但 data/traffic-tasks 下的抓包索引还在",
	}}
	var perTask []cleanupTarget

	entries, err := os.ReadDir(dir)
	if err != nil {
		return orphan, nil
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id, perr := strconv.ParseInt(e.Name(), 10, 64)
		if perr != nil {
			continue
		}
		p := filepath.Join(dir, e.Name())
		sz := pathSize(p)

		m, alive := metas[id]
		if !alive {
			orphan.paths = append(orphan.paths, p)
			orphan.sizes = append(orphan.sizes, sz)
			orphan.entry.Bytes += sz
			orphan.entry.Count++
			continue
		}

		statusNote := "任务进行中，删了会中断并丢失该任务的流量证据"
		switch m.Status {
		case "done", "stopped", "exhausted", "blocked":
			statusNote = "任务已结束，删除只影响该任务的流量回溯"
		}
		label := "任务流量 · #" + e.Name()
		if m.Name != "" {
			n := m.Name
			if len([]rune(n)) > 18 {
				n = string([]rune(n)[:18]) + "…"
			}
			label += " " + n
		}
		hint := "状态 " + m.Status
		if a := assets[id]; a != "" {
			hint += " · 目标 " + a
		}
		hint += " · " + statusNote
		perTask = append(perTask, cleanupTarget{
			entry: cleanupEntry{
				Key:   junkTaskTrafficPrefix + e.Name(),
				Label: label,
				Hint:  hint,
				Count: 1,
				Bytes: sz,
			},
			paths: []string{p},
			sizes: []int64{sz},
		})
	}
	sortSample(&orphan.entry, orphan.paths, 5)
	return orphan, perTask
}

func (s *Server) aliveConversationIDs() (map[int64]bool, error) {
	rows, err := s.m.pg.Query(`SELECT id FROM conversations`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

func (s *Server) aliveTaskIDs() (map[int64]bool, error) {
	rows, err := s.m.pg.Query(`SELECT id FROM tasks WHERE deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// collectConvFiles 找 sessions/conv-<id>/ 或 transcripts/conv-<id>.jsonl 里
// 对话已不存在的条目。marker 为空表示目录，".jsonl" 表示文件名后缀。
func scanConvFiles(dir string, alive map[int64]bool, marker string) cleanupTarget {
	t := cleanupTarget{entry: cleanupEntry{Key: junkOrphanSessions, Label: "孤儿会话目录", Hint: "对话已删除，但 data/sessions 下的工作目录还在"}}
	if marker == ".jsonl" {
		t.entry.Key = junkOrphanTranscripts
		t.entry.Label = "孤儿对话记录"
		t.entry.Hint = "对话已删除，但 data/transcripts 下的 jsonl 记录还在"
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return t
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "conv-") {
			continue
		}
		stripped := strings.TrimPrefix(name, "conv-")
		if marker == ".jsonl" {
			if !strings.HasSuffix(stripped, ".jsonl") {
				continue
			}
			stripped = strings.TrimSuffix(stripped, ".jsonl")
		}
		id, err := strconv.ParseInt(stripped, 10, 64)
		if err != nil || alive[id] {
			continue
		}
		t.paths = append(t.paths, filepath.Join(dir, name))
		t.entry.Bytes += pathSize(filepath.Join(dir, name))
		t.entry.Count++
	}
	sortSample(&t.entry, t.paths, 5)
	return t
}

// collectTaskDirs 找 data/tasks/<taskID> 里任务已不存在的目录。
func scanTaskDirs(dir string, alive map[int64]bool) cleanupTarget {
	t := cleanupTarget{entry: cleanupEntry{Key: junkOrphanTasks, Label: "孤儿任务目录", Hint: "任务已删除，但 data/tasks 下的工作区还在"}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return t
	}
	for _, e := range entries {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || alive[id] {
			continue
		}
		p := filepath.Join(dir, e.Name())
		sz := pathSize(p)
		t.paths = append(t.paths, p)
		t.sizes = append(t.sizes, sz)
		t.entry.Bytes += sz
		t.entry.Count++
	}
	sortSample(&t.entry, t.paths, 5)
	return t
}

// collectArchives 找 task-<taskID>-<archiveID>.tar.zst 里任务已删除的归档。
func scanArchives(dir string, alive map[int64]bool) cleanupTarget {
	t := cleanupTarget{entry: cleanupEntry{Key: junkOrphanArchives, Label: "孤儿任务归档", Hint: "任务已删除，但 data/archives/tasks 下的归档包还在"}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return t
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "task-") || !strings.HasSuffix(name, ".tar.zst") {
			continue
		}
		body := strings.TrimSuffix(strings.TrimPrefix(name, "task-"), ".tar.zst")
		idx := strings.LastIndex(body, "-")
		if idx <= 0 {
			continue
		}
		id, err := strconv.ParseInt(body[:idx], 10, 64)
		if err != nil || alive[id] {
			continue
		}
		p := filepath.Join(dir, name)
		sz := pathSize(p)
		t.paths = append(t.paths, p)
		t.sizes = append(t.sizes, sz)
		t.entry.Bytes += sz
		t.entry.Count++
	}
	sortSample(&t.entry, t.paths, 5)
	return t
}

// collectStale 找超过 staleAfter 没动过的临时文件。
// taskJunkNotes 是每类任务垃圾「删了会影响什么」的说明。
//
// 判定原则只有一条：这份数据删掉之后能不能再生。
//   能重建（缓存/模型/字节码）→ 写明"无影响"和重建方式
//   不能重建（样本/命令回显/扫描明细/流量）→ 写明会丢什么
//
// 为什么这件事值得单独写：这些项都是"可清"的，但代价差别很大——
// 清 10 GB 浏览器缓存零代价，清 3 GB 下载样本则可能让报告里的证据引用失效。
// 用户在勾选前需要知道自己在放弃什么。
var taskJunkNotes = map[string]string{
	"profiles": "无影响。下次开浏览器会重建（只是首次启动慢几秒）",
	"browser":  "无影响。Chrome 会自动重新拉这些模型和组件",
	"pycache":  "无影响。Python 下次执行会自动重建字节码",
	"samples":  "删了无法复现这次分析：从目标下载的 zip/jar/apk 都没了，报告里引用的附件会失效",
	"outputs":  "删了看不到当时的命令回显（cmd-output）；报告里贴的输出片段会失效",
	"scans":    "删了无法回溯扫描明细，要重新扫一遍才能得到；已入库的资产/漏洞不受影响",
	"traffic":  "删了无法回溯该任务的 HTTP 请求响应；已上报的漏洞和资产不受影响",
	"other":    "视文件而定：截图、笔记、日志删了不可恢复；建议先看一眼再决定",
}

// isBrowserProfileDir 判断一个目录是不是浏览器用户数据目录。
//
// 为什么不能只认 prof_ 前缀：worker 建 profile 时目录名五花八门 ——
// prof_edge / prof_headful / chrome-profile / chrome-prof / chrome801 /
// prof / prof_https___xxx。只认前缀会把 chrome-profile 这类整目录漏掉，
// 里面的 tflite/wasm 被按扩展名单独捞走，其余缓存（GPU cache、Code Cache、
// Default/Cache…）留在原地没人管。
//
// 判定依据是"浏览器 profile 必然存在的结构"：Local State / Preferences /
// Default 子目录，或 optimization_guide_model_store / WasmTtsEngine
// 这类特征目录。
func isBrowserProfileDir(path string) bool {
	lower := strings.ToLower(filepath.Base(path))
	switch lower {
	case "cmd-output", "samples", "jars", "node_modules", "profiles":
		return false
	}
	if !strings.HasPrefix(lower, "prof") &&
		!strings.Contains(lower, "chrome") && !strings.Contains(lower, "edge") {
		return false
	}
	for _, marker := range []string{
		"Local State", "Preferences", "optimization_guide_model_store",
		"WasmTtsEngine", "Crashpad", "Default",
	} {
		if _, err := os.Stat(filepath.Join(path, marker)); err == nil {
			return true
		}
	}
	return false
}

// junkCategory 是一个任务下某类可清垃圾的聚合。
type junkCategory struct {
	Key   string // profiles / pycache / traffic
	Name  string // 浏览器缓存 / Python 缓存 / 流量抓包
	Note  string // 删了会影响什么
	Paths []string
	Sizes []int64
	Bytes int64
}

// scanPerTaskCleanup 按任务汇总「可清但不影响任务结论」的东西。
//
// 一个任务一行（而不是按类别各列一行）—— 用户想看的是「这个任务能回收多少」，
// 展开后再按类别挑。三类：
//
//	profiles   worker 开浏览器留下的 prof_*（Edge 缓存 / 组件 / .tflite 模型）
//	pycache    Python 字节码缓存
//	traffic    traffic-tasks/<id> 的抓包库
//
// 「不影响任务进行」的保证：只处理**状态已结束**的任务（done / stopped /
// exhausted / blocked）。进行中、排队中的整条跳过。
//
// 孤儿（任务已删）不在这里处理，各自归原来的孤儿类。
func scanPerTaskCleanup(tasksDir, trafficDir string, metas map[int64]taskMeta,
	assets map[int64]string) []cleanupTarget {

	per := map[int64]map[string]*junkCategory{}
	// 已扫过的 profile 目录 → 体积。Walk 跳过它们时要把这部分补进目录总大小，
	// 否则 hint 会出现「目录共 14 GB，可清 16 GB」这种矛盾数字。
	profileSizes := map[string]int64{}
	var addOneFile func(id int64, cat, name, path string, sz int64)
	addOne := func(id int64, cat, name, path string) {
		addOneFile(id, cat, name, path, pathSize(path))
	}
	addOneFile = func(id int64, cat, name, path string, sz int64) {
		if per[id] == nil {
			per[id] = map[string]*junkCategory{}
		}
		c := per[id][cat]
		if c == nil {
			c = &junkCategory{Key: cat, Name: name}
			per[id][cat] = c
		}
		c.Paths = append(c.Paths, path)
		c.Sizes = append(c.Sizes, sz)
		c.Bytes += sz
	}

	// ── 1. 任务目录里的 prof_* / __pycache__ ──
	if entries, err := os.ReadDir(tasksDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			id, perr := strconv.ParseInt(e.Name(), 10, 64)
			if perr != nil || !endedTask(metas, id) {
				continue
			}
			taskDir := filepath.Join(tasksDir, e.Name())
			intents, err := os.ReadDir(taskDir)
			if err != nil {
				continue
			}
			for _, it := range intents {
				if !it.IsDir() || !strings.HasPrefix(it.Name(), "i") {
					continue
				}
				intentDir := filepath.Join(taskDir, it.Name())
				subs, err := os.ReadDir(intentDir)
				if err != nil {
					continue
				}
				for _, sub := range subs {
					if !sub.IsDir() {
						continue
					}
					switch {
					case isBrowserProfileDir(filepath.Join(intentDir, sub.Name())):
						pp := filepath.Join(intentDir, sub.Name())
						psz := pathSize(pp)
						profileSizes[pp] = psz
						addOneFile(id, "profiles", "浏览器缓存", pp, psz)
					case sub.Name() == "__pycache__":
						addOne(id, "pycache", "Python 缓存", filepath.Join(intentDir, sub.Name()))
					}
				}
			}
		}
	}

	// ── 1.5 任务产物：下载的样本 / 命令输出 / 扫描结果 / 浏览器组件 ──
	//
	// 这三类占的空间远大于 profile，但性质不同：
	//   browser   Edge 的 .tflite / .wasm —— 浏览器自带的模型与组件，纯垃圾
	//   samples   下载的样本（zip/jar/apk/so/exe）—— 是证据，删了没法复现
	//   outputs   cmd-output 下的 .txt —— 命令回显，报告里会被引用
	//   scans     *.jsonl —— 扫描结果明细
	// 只收 >10 MB 的：小文件不占空间，数量却可能是几万个，遍历会把清理页拖垮。
	const taskJunkMinBytes = 10 << 20
	// 任务目录总大小：在 Walk 时顺便累加，避免事后 pathSize 再遍历一遍
	// （26 GB 走两遍要 40 秒，走一遍 20 秒）
	dirTotals := map[int64]int64{}
	if entries, err := os.ReadDir(tasksDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			id, perr := strconv.ParseInt(e.Name(), 10, 64)
			if perr != nil || !endedTask(metas, id) {
				continue
			}
			taskDir := filepath.Join(tasksDir, e.Name())
			var dirTotal int64
			_ = filepath.WalkDir(taskDir, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if !d.IsDir() {
					if info, e2 := d.Info(); e2 == nil {
						dirTotal += info.Size()
					}
				}
				if d.IsDir() {
					// 不深入 prof_*（上面已按整体收），也不进 tools 目录
					if path != taskDir && isBrowserProfileDir(path) {
						dirTotal += profileSizes[path]
						return filepath.SkipDir
					}
					return nil
				}
				info, ierr := d.Info()
				if ierr != nil || info.Size() < taskJunkMinBytes {
					return nil
				}
				cat, name := "", ""
				switch strings.ToLower(filepath.Ext(path)) {
				case ".tflite", ".wasm":
					cat, name = "browser", "浏览器组件"
				case ".zip", ".jar", ".apk", ".so", ".exe", ".dll", ".bin", ".serializable":
					cat, name = "samples", "下载的样本"
				case ".jsonl":
					cat, name = "scans", "扫描结果"
				case ".txt":
					// cmd-output 下的才算命令输出；其他 txt 多半是笔记，
					// 归到「其他文件」里让用户自己判断
					if strings.Contains(path, string(os.PathSeparator)+"cmd-output"+string(os.PathSeparator)) {
						cat, name = "outputs", "命令输出"
					} else {
						cat, name = "other", "其他文件"
					}
				default:
					// 兜底：截图 / 笔记 / 数据文件 / 日志 / 未知格式 ——
					// 全归「其他文件」，用户想清就清，不想清就留着。
					// 只收 >10MB 的，小文件攒起来也没多少空间。
					cat, name = "other", "其他文件"
				}
				if cat != "" {
					addOneFile(id, cat, name, path, info.Size())
				}
				return nil
			})
			if dirTotal > 0 {
				if dirTotals == nil {
					dirTotals = map[int64]int64{}
				}
				dirTotals[id] = dirTotal
			}
		}
	}

	// ── 2. 任务抓包库 ──
	if entries, err := os.ReadDir(trafficDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			id, perr := strconv.ParseInt(e.Name(), 10, 64)
			if perr != nil || !endedTask(metas, id) {
				continue
			}
			addOne(id, "traffic", "流量抓包", filepath.Join(trafficDir, e.Name()))
		}
	}

	// ── 3. 组装：一个任务一条，children 按类别 ──
	var out []cleanupTarget
	for id, cats := range per {
		m := metas[id]
		// 类别顺序固定，免得每次刷新顺序乱跳
		order := []string{"profiles", "browser", "samples", "outputs", "scans", "pycache", "traffic", "other"}
		var (
			paths []string
			sizes []int64
			kids  []cleanupChild
			total int64
			count int
		)
		for _, key := range order {
			c := cats[key]
			if c == nil || len(c.Paths) == 0 {
				continue
			}
			ck := junkTaskCleanupPrefix + strconv.FormatInt(id, 10) + "#" + key
			kids = append(kids, cleanupChild{
				Key:   ck,
				Name:  c.Name,
				Bytes: c.Bytes,
				Kind:  "dir",
				Note:  taskJunkNotes[key],
			})
			// 每个类别一条 hidden target，供「只清这一类」
			out = append(out, cleanupTarget{
				entry: cleanupEntry{
					Key: ck, Label: c.Name, Bytes: c.Bytes, Count: len(c.Paths),
				},
				paths: c.Paths, sizes: c.Sizes, hidden: true,
			})
			paths = append(paths, c.Paths...)
			sizes = append(sizes, c.Sizes...)
			total += c.Bytes
			count += len(c.Paths)
		}
		if len(paths) == 0 {
			continue
		}

		label := "任务 #" + strconv.FormatInt(id, 10)
		if m.Name != "" {
			n := m.Name
			if len([]rune(n)) > 18 {
				n = string([]rune(n)[:18]) + "…"
			}
			label += " " + n
		}
		hint := "状态 " + m.Status
		if a := assets[id]; a != "" {
			hint += " · 目标 " + a
		}
		// 任务目录总大小 vs 可清项：差值是「小于 10 MB 的零碎文件」，
		// 那些清了对空间没意义，所以不列。
		if totalAll := dirTotals[id]; totalAll > 0 {
			hint += " · 目录共 " + fmtSizeMB(totalAll) + "，其中大于 10 MB 的 " + fmtSizeMB(total) + " 可清"
		} else {
			hint += " · 展开后每类都标注了删除影响"
		}
		out = append(out, cleanupTarget{
			entry: cleanupEntry{
				Key:      junkTaskCleanupPrefix + strconv.FormatInt(id, 10),
				Label:    label,
				Hint:     hint,
				Count:    count,
				Bytes:    total,
				Children: kids,
			},
			paths: paths,
			sizes: sizes,
		})
	}
	return out
}

// scanTaskCleanup 只扫一个任务的可清项，供任务详情页的「清理」用。
//
// 与全局清理页共用 scanPerTaskCleanup 的分类逻辑，把结果过滤到指定任务。
// 进行中的任务拿不到东西（scanPerTaskCleanup 只处理已结束任务）。
func (s *Server) scanTaskCleanup(taskID int64) ([]cleanupEntry, int64, error) {
	dataDir := s.m.dir
	metas, err := s.aliveTaskMeta()
	if err != nil {
		return nil, 0, err
	}
	assets, _ := s.taskAssetSummary()
	targets := scanPerTaskCleanup(filepath.Join(dataDir, "tasks"),
		filepath.Join(dataDir, "traffic-tasks"), metas, assets)

	prefix := junkTaskCleanupPrefix + strconv.FormatInt(taskID, 10)
	var (
		out   []cleanupEntry
		total int64
	)
	for _, t := range targets {
		if t.hidden || t.entry.Key != prefix {
			continue
		}
		out = append(out, t.entry)
		total += t.entry.Bytes
	}
	return out, total, nil
}

// GET /api/tasks/{id}/cleanup —— 单个任务的可清项。
func (s *Server) taskCleanupScan(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	id, _ := strconv.ParseInt(t.ID, 10, 64)
	items, total, err := s.scanTaskCleanup(id)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"items":       items,
		"total_bytes": total,
		"prefix":      junkTaskCleanupPrefix + t.ID,
	})
}

// POST /api/tasks/{id}/cleanup —— 清指定任务的可清项。
//
// body: {"keys": ["task_cleanup:728#profiles"]} 只清这几类；
// 不传 keys = 清该任务全部可清项。
//
// 安全边界：只接受以 junkTaskCleanupPrefix+<本任务id> 开头的 key，
// 防止用别的任务的 key 越过任务隔离删到别人头上。
func (s *Server) taskCleanupRun(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.PathValue("id"))
	if t == nil {
		writeErr(w, 404, "task not found")
		return
	}
	var req struct {
		Keys []string `json:"keys"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req)

	prefix := junkTaskCleanupPrefix + t.ID
	want := map[string]bool{}
	if len(req.Keys) == 0 {
		want[prefix] = true // 不传 = 整个任务
	}
	for _, k := range req.Keys {
		if k == prefix || strings.HasPrefix(k, prefix+"#") {
			want[k] = true
		}
	}
	if len(want) == 0 {
		writeErr(w, 400, "keys 与任务不匹配")
		return
	}

	targets, err := s.cleanupTargets()
	if err != nil {
		writeErr(w, 500, "扫描失败: "+err.Error())
		return
	}
	var (
		deleted int
		freed   int64
		failed  []string
	)
	// 只扫一遍却可能同时命中父项与子项 —— 用已删集合去重，
	// 否则同一个目录会被 RemoveAll 两次（第二次报 not exist 记成失败）。
	done := map[string]bool{}
	for _, tg := range targets {
		if !want[tg.entry.Key] {
			continue
		}
		for _, p := range tg.paths {
			if done[p] {
				continue
			}
			done[p] = true
			size := pathSize(p)
			if err := os.RemoveAll(p); err != nil {
				failed = append(failed, filepath.Base(p)+": "+err.Error())
				continue
			}
			deleted++
			freed += size
		}
	}
	log.Printf("[cleanup] task %s 删除 %d 项，释放 %.1f MB，失败 %d 项",
		t.ID, deleted, float64(freed)/1048576, len(failed))
	writeJSON(w, 200, map[string]any{
		"deleted":     deleted,
		"failed":      failed,
		"freed_bytes": freed,
	})
}

// endedTask 报告该任务是否已经结束（结束时它的缓存才允许清）。
func endedTask(metas map[int64]taskMeta, id int64) bool {
	m, ok := metas[id]
	if !ok {
		return false
	}
	switch m.Status {
	case "done", "stopped", "exhausted", "blocked":
		return true
	}
	return false
}

func scanStale(dir, key, label, hint string) cleanupTarget {
	t := cleanupTarget{entry: cleanupEntry{Key: key, Label: label, Hint: hint}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return t
	}
	cutoff := time.Now().Add(-staleAfter)
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		sz := pathSize(p)
		t.paths = append(t.paths, p)
		t.sizes = append(t.sizes, sz)
		t.entry.Bytes += sz
		t.entry.Count++
	}
	sortSample(&t.entry, t.paths, 5)
	return t
}

func sortSample(e *cleanupEntry, paths []string, n int) {
	for _, p := range paths {
		if len(e.Sample) >= n {
			break
		}
		e.Sample = append(e.Sample, filepath.Base(p))
	}
}

// pathSize 递归统计大小；读不到的按 0 算（删除照样进行）。
func pathSize(p string) int64 {
	var total int64
	err := filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		return 0
	}
	return total
}

// fmtSizeMB 把字节数渲染成 "15.97 GB" / "934 MB" 这种。
func fmtSizeMB(n int64) string {
	const gb = 1 << 30
	const mb = 1 << 20
	switch {
	case n >= gb:
		return fmt.Sprintf("%.2f GB", float64(n)/gb)
	case n >= mb:
		return fmt.Sprintf("%.0f MB", float64(n)/mb)
	default:
		return fmt.Sprintf("%.0f KB", float64(n)/1024)
	}
}
