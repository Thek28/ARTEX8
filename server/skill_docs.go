package server

import (
	"bytes"
	"github.com/Autumn-27/artex/db"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/artex/agent"
)

// skillDocsMu serializes index refreshes (startup / mutation hooks / manual
// rebuild) so two walks never interleave their upserts.
var skillDocsMu sync.Mutex

// skillDocMaxFileBytes caps one indexed file (payloaders/dictionaries beyond
// this are skipped rather than blowing up the index).
const skillDocMaxFileBytes = 512 * 1024

// skillDocExtensions is the text-file whitelist; anything else (images, bins,
// archives) is not indexed.
var skillDocExtensions = map[string]bool{
	".md": true, ".markdown": true, ".txt": true, ".rst": true,
	".py": true, ".sh": true, ".bash": true, ".ps1": true, ".bat": true, ".cmd": true,
	".js": true, ".mjs": true, ".cjs": true, ".ts": true, ".tsx": true, ".jsx": true,
	".go": true, ".java": true, ".rb": true, ".pl": true, ".php": true, ".lua": true,
	".sql": true, ".yaml": true, ".yml": true, ".json": true, ".toml": true, ".ini": true,
	".cfg": true, ".conf": true, ".xml": true, ".html": true, ".htm": true, ".css": true,
	".http": true, ".nse": true, ".c": true, ".h": true, ".cpp": true, ".hpp": true,
	".rs": true, ".cs": true, ".swift": true, ".kt": true, ".m": true, ".mm": true,
	".jsp": true, ".asp": true, ".aspx": true, ".vue": true, ".svelte": true,
}

// refreshSkillDocs incrementally reindexes one skill directory: files whose
// (mtime,size) are unchanged are left alone, changed/new files are read and
// upserted, vanished files are deleted. Search never calls this — typing must
// not trigger disk scans.
func (s *Server) refreshSkillDocs(skill string) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	skillDocsMu.Lock()
	defer skillDocsMu.Unlock()

	root := filepath.Join(s.skillDir, skill)
	if _, err := os.Stat(root); err != nil {
		// 目录不存在（已删除）→ 清掉残留索引
		_ = s.m.pg.DeleteSkillDocsForSkill(skill)
		return
	}
	stamps, err := retryDB(func() (map[string]db.SkillDocStamp, error) { return s.m.pg.SkillDocStamps(skill) })
	if err != nil {
		log.Printf("[skills] 读取索引失败 %s: %v", skill, err)
		return
	}
	var keep []string
	// skippedNonText 统计本次被跳过的非 UTF-8 文件数，最后汇总成一条日志 ——
	// 逐个打日志会把 _domains 里上百个 .bin/.jar/.apk 刷满屏，真正的问题反而看不见。
	skippedNonText := 0
	changed := 0
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "__pycache__", ".venv", ".idea":
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if !skillDocExtensions[strings.ToLower(filepath.Ext(rel))] {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > skillDocMaxFileBytes {
			return nil
		}
		keep = append(keep, rel)
		if st, ok := stamps[rel]; ok && st.Mtime == info.ModTime().UnixNano() && st.Size == info.Size() {
			return nil // 未变化，跳过读盘
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		// 只索引「合法 UTF-8 且不含 NUL」的文本。
		//
		// 两个条件缺一不可：
		//   ① utf8.Valid —— 挡 GBK 等其它编码的文件（早期用「含 NUL」判二进制，
		//      但 gradle-wrapper.jar / .wasm / .ko 这类并不含 NUL，漏过去后 PG 拒收，
		//      每个文件刷一条 "invalid byte sequence" 且永久缺索引）
		//   ② 不含 NUL 字节 —— NUL 在 UTF-8 里是合法的 U+0000，utf8.Valid 会放行，
		//      但 PostgreSQL 的 text 类型存不了它，写库时同样报 invalid byte sequence。
		//      实测 _domains 里就有一批 .md 夹着 0x00（文件被截断/拼接留下的），
		//      光靠 utf8.Valid 挡不住。
		if len(b) == 0 || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			skippedNonText++
			return nil
		}
		content := string(b)
		if err := s.m.pg.UpsertSkillDoc(skill, rel, skillDocKind(rel), content, info.ModTime().UnixNano(), info.Size()); err != nil {
			log.Printf("[skills] 索引写入失败 %s/%s: %v", skill, rel, err)
			return nil
		}
		changed++
		return nil
	})
	if err := s.m.pg.DeleteStaleSkillDocs(skill, keep); err != nil {
		log.Printf("[skills] 清理失效索引失败 %s: %v", skill, err)
	}
	if changed > 0 {
		log.Printf("[skills] 索引刷新 %s: %d 个文件更新", skill, changed)
	}
	// 跳过数字只在真扫过盘时汇总一次，避免每次启动都重复播报。
	if skippedNonText > 0 && changed > 0 {
		log.Printf("[skills] 索引跳过 %s: %d 个非文本文件（.bin/.jar/.pdf/.wasm 等，不做全文索引）",
			skill, skippedNonText)
	}
}

// skillDocKind classifies one indexed file: SKILL.md → skill, scripts/ → script,
// everything else → reference.
func skillDocKind(rel string) string {
	if rel == "SKILL.md" {
		return "skill"
	}
	if strings.HasPrefix(rel, "scripts/") {
		return "script"
	}
	return "reference"
}

// refreshAllSkillDocs reindexes every skill directory (startup / manual rebuild).
func (s *Server) refreshAllSkillDocs() {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	entries, err := os.ReadDir(s.skillDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			s.refreshSkillDocs(e.Name())
		}
	}
}

// scheduleSkillDocsRefresh refreshes one skill in the background (mutation hook;
// upload/create/write/delete must not wait for the walk). It also drops the
// pre-flight skill catalog cache so the next intent sees the edited SKILL.md.
func (s *Server) scheduleSkillDocsRefresh(skill string) {
	agent.InvalidateSkillCatalog()
	// 技能列表也有 20 秒缓存：刚上传/改名/删除的技能要立刻能看见，
	// 不能等缓存自然过期。
	invalidateSkillListCache()
	go s.refreshSkillDocs(skill)
}

// skillSearchHit is one match presented to the UI.
type skillSearchHit struct {
	Skill   string `json:"skill"`
	Path    string `json:"path"`
	Kind    string `json:"kind"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"` // HTML-escaped; matched text wrapped in <mark>
}

// searchSkillDocs serves GET /api/skills/search — a pure PostgreSQL read (the
// index is refreshed by mutations/startup/manual rebuild, never by typing).
func (s *Server) searchSkillDocs(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeErr(w, 400, "q 不能为空")
		return
	}
	limit := atoiDefault(r.URL.Query().Get("limit"), 40)
	if limit <= 0 || limit > 100 {
		limit = 40
	}
	// pg_trgm 存在时用 similarity 排序；不存在时降级（仍是正确结果，只是顺序朴素）。
	trgm := false
	_ = pg.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname='pg_trgm')`).Scan(&trgm)
	docs, err := pg.SearchSkillDocs("%"+escapeLikePG(q)+"%", q, 60, trgm)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	hits := []skillSearchHit{}
	for _, d := range docs {
		for _, m := range snippetMatches(d.Content, q, 3) {
			hits = append(hits, skillSearchHit{Skill: d.Skill, Path: d.Path, Kind: d.Kind, Line: m.line, Snippet: m.snippet})
			if len(hits) >= limit {
				break
			}
		}
		if len(hits) >= limit {
			break
		}
	}
	writeJSON(w, 200, map[string]any{"hits": hits, "q": q})
}

// reindexSkillDocs serves POST /api/skills/reindex — manual full rebuild.
func (s *Server) reindexSkillDocs(w http.ResponseWriter, r *http.Request) {
	invalidateSkillListCache()
	pg := s.pg(w)
	if pg == nil {
		return
	}
	start := time.Now()
	s.refreshAllSkillDocs()
	var docs, skills int
	_ = pg.QueryRow(`SELECT count(*), count(DISTINCT skill) FROM skill_docs`).Scan(&docs, &skills)
	writeJSON(w, 200, map[string]any{"ok": true, "docs": docs, "skills": skills, "took_ms": time.Since(start).Milliseconds()})
}

// escapeLikePG escapes LIKE wildcards for `ILIKE ? ESCAPE '\'`.
func escapeLikePG(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

type snippetHit struct {
	line    int
	snippet string
}

// snippetMatches finds up to max case-insensitive occurrences and returns
// 1-based line numbers plus escaped snippets (escape first, wrap <mark> after —
// the content is attacker-influenced, so nothing unescaped may reach innerHTML).
func snippetMatches(content, q string, max int) []snippetHit {
	lq := strings.ToLower(q)
	if lq == "" {
		return nil
	}
	lower := strings.ToLower(content)
	var out []snippetHit
	pos := 0
	for len(out) < max {
		idx := strings.Index(lower[pos:], lq)
		if idx < 0 {
			break
		}
		start := pos + idx
		pos = start + len(lq)
		line := 1 + strings.Count(content[:start], "\n")
		out = append(out, snippetHit{line: line, snippet: makeSnippet(content, start, len(lq), q)})
	}
	return out
}

// makeSnippet extracts a window around one match (clamped to its line) and
// renders it as HTML: every segment is escaped, then the matched text is
// wrapped in <mark>. Snippet is trimmed to the line so结果 lists 不串行.
func makeSnippet(content string, start, matchLen int, q string) string {
	lineStart := strings.LastIndexByte(content[:start], '\n') + 1
	lineEnd := len(content)
	if i := strings.IndexByte(content[start+matchLen:], '\n'); i >= 0 {
		lineEnd = start + matchLen + i
	}
	const window = 80
	ws, we := start-window, start+matchLen+window
	if ws < lineStart {
		ws = lineStart
	}
	if we > lineEnd {
		we = lineEnd
	}
	// 对齐到 rune 边界，避免窗口切裂多字节字符
	for ws < start && ws < len(content) && !utf8.RuneStart(content[ws]) {
		ws++
	}
	for we < lineEnd && we < len(content) && !utf8.RuneStart(content[we]) {
		we++
	}
	seg := content[ws:we]
	seg = strings.TrimLeft(seg, " \t")
	prefix, suffix := "", ""
	if ws > lineStart {
		prefix = "…"
	}
	if we < lineEnd {
		suffix = "…"
	}
	lower := strings.ToLower(seg)
	lq := strings.ToLower(q)
	var b strings.Builder
	b.WriteString(prefix)
	pos := 0
	for {
		idx := strings.Index(lower[pos:], lq)
		if idx < 0 {
			b.WriteString(html.EscapeString(seg[pos:]))
			break
		}
		idx += pos
		b.WriteString(html.EscapeString(seg[pos:idx]))
		b.WriteString("<mark>")
		b.WriteString(html.EscapeString(seg[idx : idx+len(lq)]))
		b.WriteString("</mark>")
		pos = idx + len(lq)
	}
	b.WriteString(suffix)
	return b.String()
}
