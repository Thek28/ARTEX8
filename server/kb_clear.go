package server

// kb_clear.go — 清空知识库。
//
// 为什么要做成功能而不是让人手工删 knowledge.db：
//   ① 删文件后 kb.Open 会失败（它要求 db 存在），知识库功能直接变禁用，
//      得再手工放一个空 schema 库回去 —— 两步都能出错。
//   ② 光删数据还不够：每个知识源都记着 last_sync_at（上次拉到哪），
//      本地清空后那个游标还停在旧时间，下次同步会因为「对端没更新」而拉 0 条。
//      （那个坑在 syncOneKBSource 里打了补丁，但清空动作本身就该重置游标，
//      两层保险。）
//   ③ 手工删库没有二次确认，一个 rm 就把 650 条验证过的 POC 干掉了。

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// kbClear POST /api/kb/clear —— 清空全部条目与正文文件，并重置同步游标。
//
// 请求体必须带 {"confirm":"清空知识库"} —— 不是防机器，是防手滑：
// 这个操作不可撤销，值得让人多打四个字。
func (s *Server) kbClear(w http.ResponseWriter, r *http.Request) {
	if s.kb == nil {
		writeErr(w, 503, "知识库未启用")
		return
	}
	var req struct {
		Confirm string `json:"confirm"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if strings.TrimSpace(req.Confirm) != "清空知识库" {
		writeErr(w, 400, "请把确认文字原样输入：清空知识库")
		return
	}

	before, _ := s.kb.Stats()

	// 1) 清空表（poc_fts 是外部内容表，删 poc 行后要显式重建索引）
	cleared, err := s.kb.ClearAll()
	if err != nil {
		writeErr(w, 500, "清空失败: "+err.Error())
		return
	}

	// 2) 删正文文件（pocs/ 整个目录重建，避免孤儿文件）
	pocsRemoved := 0
	pocsDir := filepath.Join(s.kb.Dir(), "pocs")
	if entries, err := os.ReadDir(pocsDir); err == nil {
		for _, e := range entries {
			if rerr := os.RemoveAll(filepath.Join(pocsDir, e.Name())); rerr == nil {
				pocsRemoved++
			}
		}
	}
	_ = os.MkdirAll(pocsDir, 0o755)

	// 3) 重置所有知识源的同步游标。
	//    不重置的话，清空后点同步会因为 last_sync_at 还是旧值而拉 0 条
	//    （虽然 syncOneKBSource 里加了「空库强制全量」的兜底，但清空动作
	//    自己就该把状态摆正，两层保险）。
	sources := s.loadKBSources()
	for i := range sources {
		sources[i].LastSyncAt = ""
		sources[i].LastResult = "（本地已清空，下次同步会全量拉取）"
	}
	_ = s.saveKBSources(sources)

	writeJSON(w, 200, map[string]any{
		"ok":            true,
		"cleared":       cleared,      // 删掉的条目数
		"before_total":  before.Total, // 清空前总数（给界面回显）
		"pocs_removed":  pocsRemoved,  // 删掉的顶层目录数
		"sources_reset": len(sources),
	})
}
