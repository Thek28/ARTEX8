package server

// kb_backup.go — 知识库冷备份与「从备份导入」。
//
// 备份产物是一个 zip：里面放 knowledge.db（VACUUM INTO 出来的一致性快照）
// 加上 pocs/ 目录（正文文件，agent 用 path 直接 cat 的那份）。
// 只备份 db 会漏掉 pocs —— 正文虽然也在 content 字段里有副本，但恢复后
// path 会指向不存在的文件，agent 读正文就失败。
//
// 导入（restore）的语义跟手工导入一致：按 code 合并，**只补本地没有的**，
// 已存在的一律跳过。这样把备份给同事用时，不会覆盖掉他自己验证过的条目。
// 正文文件同样只补缺的（本地已有同名文件不动）。

import (
	"archive/zip"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/kb"
)

const (
	// kbBackupDirName 是备份目录名，位于知识库根目录下（跟 knowledge.db 同级）。
	kbBackupDirName = "kb-backups"

	// kbBackupKeep 是自动保留的备份份数，超出删最旧的。
	// 一份完整备份（db + pocs）约 18 MB，留 20 份约 360 MB。
	kbBackupKeep = 20

	// kbRestoreMaxBytes 是上传备份包的大小上限。
	// 完整备份（db + pocs + 正文）现在约 18 MB，留 512 MB 给知识库长到很大的情况。
	kbRestoreMaxBytes = 512 << 20
)

// kbBackupInfo 是备份列表里的一项。
type kbBackupInfo struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"created_at"`
}

// kbBackupDir 返回备份目录（并确保存在）。
func (s *Server) kbBackupDir() (string, error) {
	if s.kb == nil {
		return "", fmt.Errorf("知识库未启用")
	}
	root := s.kb.Dir()
	if root == "" {
		return "", fmt.Errorf("找不到知识库目录")
	}
	dir := filepath.Join(root, kbBackupDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("创建备份目录失败: %w", err)
	}
	return dir, nil
}

// kbBackupList GET /api/kb/backups —— 列已有备份（按时间倒序）。
func (s *Server) kbBackupList(w http.ResponseWriter, r *http.Request) {
	dir, err := s.kbBackupDir()
	if err != nil {
		writeErr(w, 503, err.Error())
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]kbBackupInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".zip") {
			continue
		}
		fi, ferr := e.Info()
		if ferr != nil {
			continue
		}
		out = append(out, kbBackupInfo{
			Name:      e.Name(),
			Size:      fi.Size(),
			CreatedAt: fi.ModTime().Format(time.RFC3339),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	writeJSON(w, 200, map[string]any{"dir": dir, "backups": out})
}

// kbBackupCreate POST /api/kb/backups —— 立刻做一份备份（zip: db + pocs）。
//
// db 用 VACUUM INTO 生成：knowledge.db 跑在 WAL 模式（有 5 MB 的 -wal 伴随文件），
// 正在写的页可能还在 WAL 里没 checkpoint。直接拷 .db 会得到「看起来完整、实际少几条」
// 的备份 —— 那种备份只在需要它的时候才暴露问题。VACUUM INTO 对当前连接做一致性快照，
// 不停服务、不受未落盘 WAL 影响。
func (s *Server) kbBackupCreate(w http.ResponseWriter, r *http.Request) {
	dir, err := s.kbBackupDir()
	if err != nil {
		writeErr(w, 503, err.Error())
		return
	}
	root := s.kb.Dir()
	base := "kb-backup-" + time.Now().Format("20060102-150405")
	zipPath := filepath.Join(dir, base+".zip")
	if _, serr := os.Stat(zipPath); serr == nil {
		base = "kb-backup-" + time.Now().Format("20060102-150405.000")
		zipPath = filepath.Join(dir, base+".zip")
	}

	// 1) 先在临时目录生成 db 快照
	tmpDir, err := os.MkdirTemp("", "kb-backup-*")
	if err != nil {
		writeErr(w, 500, "创建临时目录失败: "+err.Error())
		return
	}
	defer os.RemoveAll(tmpDir)
	snap := filepath.Join(tmpDir, "knowledge.db")

	src := filepath.Join(root, "knowledge.db")
	db, err := sql.Open("sqlite", src+"?mode=ro")
	if err != nil {
		writeErr(w, 500, "打开知识库失败: "+err.Error())
		return
	}
	_, execErr := db.Exec(`VACUUM INTO ?`, snap)
	db.Close()
	if execErr != nil {
		writeErr(w, 500, "生成快照失败: "+execErr.Error())
		return
	}

	// 2) 打包 db + pocs/ 到 zip
	pocsDir := filepath.Join(root, "pocs")
	if err := zipBackup(zipPath, snap, "knowledge.db", pocsDir); err != nil {
		_ = os.Remove(zipPath)
		writeErr(w, 500, "打包失败: "+err.Error())
		return
	}

	fi, err := os.Stat(zipPath)
	if err != nil {
		writeErr(w, 500, "备份文件不可读: "+err.Error())
		return
	}
	removed := s.pruneKBBBackups(dir)

	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"name":    filepath.Base(zipPath),
		"size":    fi.Size(),
		"dir":     dir,
		"removed": removed,
	})
}

// zipBackup 把 dbFile（以 entryDBName 名字）和 pocsDir 下的所有文件打进 zipPath。
func zipBackup(zipPath, dbFile, entryDBName, pocsDir string) error {
	out, err := os.Create(zipPath)
	if err != nil {
		return err
	}
	defer out.Close()
	zw := zip.NewWriter(out)
	defer zw.Close()

	// db
	if err := addFileToZip(zw, dbFile, entryDBName); err != nil {
		return err
	}
	// pocs/（可能不存在，不存在就跳过）
	if fi, err := os.Stat(pocsDir); err == nil && fi.IsDir() {
		walker := func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return err
			}
			rel, rerr := filepath.Rel(pocsDir, path)
			if rerr != nil {
				return rerr
			}
			// zip 内路径统一按 Windows 规则清洗：这个包要能在 win / linux / mac
			// 三边都解开，Windows 限制最严（< > : " | ? * 和控制字符都不允许）。
			// 在 Linux 上打包含 <ip> 目录的包、拿到 Windows 导入会 mkdir 失败 ——
			// 打包时清掉就不会再有这种跨平台问题。导入侧也做同样的清洗，幂等。
			return addFileToZip(zw, path, "pocs/"+kb.SanitizeRelPathWindows(filepath.ToSlash(rel)))
		}
		if err := filepath.Walk(pocsDir, walker); err != nil {
			return err
		}
	}
	return nil
}

func addFileToZip(zw *zip.Writer, src, name string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	h, err := zip.FileInfoHeader(fi)
	if err != nil {
		return err
	}
	h.Name = name
	h.Method = zip.Deflate // 文本类压缩率很高
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

// pruneKBBBackups 删掉超出保留份数的旧备份，返回删除数量。
func (s *Server) pruneKBBBackups(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".zip") {
			names = append(names, e.Name())
		}
	}
	if len(names) <= kbBackupKeep {
		return 0
	}
	sort.Strings(names) // 名字里带时间戳，升序 = 旧在前
	removed := 0
	for i := 0; i < len(names)-kbBackupKeep; i++ {
		if err := os.Remove(filepath.Join(dir, names[i])); err == nil {
			removed++
		}
	}
	return removed
}

// kbBackupDownload GET /api/kb/backups/{name} —— 下载一份备份。
func (s *Server) kbBackupDownload(w http.ResponseWriter, r *http.Request) {
	dir, err := s.kbBackupDir()
	if err != nil {
		writeErr(w, 503, err.Error())
		return
	}
	name := filepath.Base(strings.TrimSpace(r.PathValue("name")))
	if name == "" || name == "." || name == ".." || !strings.HasSuffix(name, ".zip") {
		writeErr(w, 400, "非法的备份文件名（只接受 .zip）")
		return
	}
	clean := filepath.Clean(filepath.Join(dir, name))
	if !strings.HasPrefix(clean, filepath.Clean(dir)+string(os.PathSeparator)) {
		writeErr(w, 400, "非法的备份路径")
		return
	}
	f, err := os.Open(clean)
	if err != nil {
		writeErr(w, 404, "备份不存在: "+err.Error())
		return
	}
	defer f.Close()
	fi, _ := f.Stat()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Content-Length", fmt.Sprint(fi.Size()))
	_, _ = io.Copy(w, f)
}

// kbBackupDelete DELETE /api/kb/backups/{name} —— 删一份备份。
func (s *Server) kbBackupDelete(w http.ResponseWriter, r *http.Request) {
	dir, err := s.kbBackupDir()
	if err != nil {
		writeErr(w, 503, err.Error())
		return
	}
	name := filepath.Base(strings.TrimSpace(r.PathValue("name")))
	if name == "" || !strings.HasSuffix(name, ".zip") {
		writeErr(w, 400, "非法的备份文件名")
		return
	}
	clean := filepath.Clean(filepath.Join(dir, name))
	if !strings.HasPrefix(clean, filepath.Clean(dir)+string(os.PathSeparator)) {
		writeErr(w, 400, "非法的备份路径")
		return
	}
	if err := os.Remove(clean); err != nil {
		writeErr(w, 500, "删除失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// kbRestore POST /api/kb/restore —— 从别人的备份包合并进来。
//
// 语义（这就是「给别人用」的核心）：
//   - 只补本地没有的 code，已存在的一律跳过 —— 不会覆盖对方自己验证过的条目
//   - 正文文件同样只补缺的，本地已有同名文件不动
//   - 全程按 code 去重，重复导入同一份包不会产生重复条目
//
// 为什么要这个而不是让人手工替换 knowledge.db：替换是整库覆盖，
// 会抹掉对方自己积累的东西。这里要的是「增量合并」。
func (s *Server) kbRestore(w http.ResponseWriter, r *http.Request) {
	if s.kb == nil {
		writeErr(w, 503, "知识库未启用")
		return
	}
	if err := r.ParseMultipartForm(kbRestoreMaxBytes); err != nil {
		writeErr(w, 400, "读取上传内容失败（上限 "+strconv.Itoa(kbRestoreMaxBytes>>20)+" MB）: "+err.Error())
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "缺少 file 字段")
		return
	}
	defer file.Close()

	tmpDir, err := os.MkdirTemp("", "kb-restore-*")
	if err != nil {
		writeErr(w, 500, "创建临时目录失败: "+err.Error())
		return
	}
	defer os.RemoveAll(tmpDir)

	pkgPath := filepath.Join(tmpDir, "upload")
	if err := writeFileFromReader(pkgPath, file); err != nil {
		writeErr(w, 500, "保存上传文件失败: "+err.Error())
		return
	}

	// 兼容两种输入：.zip（db + pocs）或裸 .db
	extractDir := filepath.Join(tmpDir, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil {
		writeErr(w, 500, err.Error())
		return
	}

	dbPath := ""
	pocsFrom := ""
	if strings.HasSuffix(strings.ToLower(hdr.Filename), ".zip") {
		n, err := unzipTo(pkgPath, extractDir)
		if err != nil {
			writeErr(w, 400, "解压失败: "+err.Error())
			return
		}
		_ = n
		dbPath = findKnowledgeDB(extractDir)
		if p, statErr := os.Stat(filepath.Join(extractDir, "pocs")); statErr == nil && p.IsDir() {
			pocsFrom = filepath.Join(extractDir, "pocs")
		}
	} else if strings.HasSuffix(strings.ToLower(hdr.Filename), ".db") {
		dbPath = pkgPath
	} else {
		writeErr(w, 400, "只接受 .zip 或 .db 备份文件")
		return
	}
	if dbPath == "" {
		writeErr(w, 400, "备份包里找不到 knowledge.db")
		return
	}

	// 从上传的 db 读出所有条目，转成 ExportBundle 交给既有合并逻辑
	bundle, err := readBundleFromDB(dbPath, pocsFrom)
	if err != nil {
		writeErr(w, 400, "读取备份库失败: "+err.Error())
		return
	}

	res, err := s.kb.Import(bundle, kb.ImportOptions{
		// 关键：不覆盖 —— 只补对方没有的
		Overwrite: false,
		// 保护本地痕迹（跟同步一致）：本地验过的不被降级，hit_count 不动
		ProtectLocal: true,
	})
	if err != nil {
		writeErr(w, 500, "合并失败: "+err.Error())
		return
	}

	// 补正文文件：只补本地缺的
	copied, skippedFiles := 0, 0
	if pocsFrom != "" {
		copied, skippedFiles = copyMissingPocs(pocsFrom, filepath.Join(s.kb.Dir(), "pocs"))
	}

	writeJSON(w, 200, map[string]any{
		"ok":            true,
		"total":         res.Total,
		"created":       res.Created,
		"skipped":       res.Skipped, // 本地已有，没动
		"updated":       res.Updated, // 应为 0（Overwrite=false）
		"failed":        res.Failed,
		"errors":        res.Errors,
		"files_copied":  copied,
		"files_skipped": skippedFiles,
	})
}

// findKnowledgeDB 在解压目录里找 knowledge.db（可能在根或某个子目录）。
func findKnowledgeDB(root string) string {
	var found string
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || found != "" {
			return nil
		}
		if strings.EqualFold(info.Name(), "knowledge.db") {
			found = path
		}
		return nil
	})
	return found
}

// copyMissingPocs 把 src 下的文件复制到 dst，已存在的跳过。返回 (复制数, 跳过数)。
func copyMissingPocs(src, dst string) (int, int) {
	copied, skipped := 0, 0
	_ = filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(src, path)
		if rerr != nil {
			return nil
		}
		target := filepath.Join(dst, rel)
		if _, serr := os.Stat(target); serr == nil {
			skipped++ // 本地已有，不动
			return nil
		}
		if merr := os.MkdirAll(filepath.Dir(target), 0o755); merr != nil {
			return nil
		}
		in, oerr := os.Open(path)
		if oerr != nil {
			return nil
		}
		defer in.Close()
		out, cerr := os.Create(target)
		if cerr != nil {
			return nil
		}
		defer out.Close()
		if _, werr := io.Copy(out, in); werr == nil {
			copied++
		}
		return nil
	})
	return copied, skipped
}
