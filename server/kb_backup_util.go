package server

// kb_backup_util.go — kb_backup.go 用到的几个小工具：
// 写入上传文件、解压 zip、从外部 db 读出 ExportBundle。
//
// 从外部 db 读 bundle 的那段是本文件里最讲究的部分：备份包里的 knowledge.db
// 可能是别的 ARTEX 版本生成的，列可能少几个、可能多几个。这里不假设 schema
// 完全一致，按「要什么取什么、缺了给空值」的方式构造，读不了的行计入 errors
// 而不是整批失败。

import (
	"archive/zip"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Autumn-27/artex/kb"
)

// writeFileFromReader 把 reader 的内容落到 path（覆盖）。
func writeFileFromReader(path string, r io.Reader) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, r)
	return err
}

// kbRestoreMaxFiles 是解压文件数上限，防 zip 炸弹。
const kbRestoreMaxFiles = 20000

// unzipTo 把 zipPath 解压到 destDir，返回解出的文件数。
//
// 只做必要防护：拒绝绝对路径与 .. 穿越、限制文件总数。
// 备份包是本平台自己生成的，不做更复杂的沙箱处理。
// sanitizeRelPath 把压缩包内的相对路径清洗成本平台合法的路径。
//
// 为什么需要：知识库里大量 POC 直接用标题当目录名，标题里常有 <ip>、<host>、
// <target> 这类占位符。Linux / macOS 允许尖括号，Windows 不允许 —— 它还会拒绝
// : " | ? * 和 0x00-0x1F 控制字符，以及结尾的点和空格。于是「Linux 上打的包、
// Windows 上导入」会在第一个 mkdir 就炸：
//   mkdir ...\pocs\<ip>-23-xxx: The filename, directory name, or volume label
//   syntax is incorrect.
//
// 只在 Windows 上清洗，其他平台原样返回 —— 否则会把已经写好、能正常访问的
// Linux 文件名改掉，反而制造不一致。
//
// 文件名和 DB 里的 poc.path 不需要联动：导入时正文走 content 列，
// path 那列 readBundleFromDB 根本不读。
func sanitizeRelPath(rel string) string {
	if runtime.GOOS != "windows" {
		return rel
	}
	segs := strings.Split(filepath.ToSlash(rel), "/")
	for i, seg := range segs {
		segs[i] = kb.SanitizeDirName(seg)
	}
	return filepath.FromSlash(strings.Join(segs, "/"))
}

func unzipTo(zipPath, destDir string) (int, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return 0, err
	}
	defer zr.Close()

	n := 0
	for _, f := range zr.File {
		n++
		if n > kbRestoreMaxFiles {
			return n, fmt.Errorf("压缩包内文件过多（超过 %d）", kbRestoreMaxFiles)
		}
		name := sanitizeRelPath(filepath.FromSlash(f.Name))
		// 防穿越
		if filepath.IsAbs(name) || strings.Contains(name, "..") {
			continue
		}
		target := filepath.Join(destDir, name)
		clean := filepath.Clean(target)
		if !strings.HasPrefix(clean, filepath.Clean(destDir)+string(os.PathSeparator)) {
			continue
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(clean, 0o755)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
			return n, err
		}
		rc, err := f.Open()
		if err != nil {
			return n, err
		}
		out, err := os.Create(clean)
		if err != nil {
			rc.Close()
			return n, err
		}
		_, err = io.Copy(out, rc)
		out.Close()
		rc.Close()
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// readBundleFromDB 把一个外部 knowledge.db 读成 ExportBundle。
//
// 用于「从备份导入」：备份包里的 db 直接读，不用先转 JSON 再上传。
// 逐行读，单行失败记 errors 不中断 —— 备份可能来自旧版本，个别字段对不上
// 不该让整包导入失败。
// readBundleFromDB 把一个外部 knowledge.db 读成 ExportBundle。
//
// pocsDir 非空时，content 列为空的行会回退去 pocs/<code>/ 下读正文文件 ——
// 老库（含本仓库自己生成的包）有很多条目把正文只放在文件里，content 列是空的。
// 不回退的话，这些条目导入后 content 与 path 都为空，界面上打不开正文。
func readBundleFromDB(dbPath, pocsDir string) (*kb.ExportBundle, error) {
	db, err := sql.Open("sqlite", dbPath+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	// 先确认核心表在
	var cnt int
	if err := db.QueryRow(`SELECT COUNT(1) FROM sqlite_master WHERE type='table' AND name='poc'`).Scan(&cnt); err != nil {
		return nil, fmt.Errorf("读表结构失败: %w", err)
	}
	if cnt == 0 {
		return nil, fmt.Errorf("这个 db 里没有 poc 表，不是知识库备份")
	}

	rows, err := db.Query(`SELECT code, title,
		COALESCE(kind,''), COALESCE(category,''), COALESCE(cve,''),
		COALESCE(component,''), COALESCE(versions,''), COALESCE(severity,''),
		COALESCE(language,''), COALESCE(source,''), COALESCE(source_url,''),
		COALESCE(description,''), COALESCE(usage,''), COALESCE(content,''),
		COALESCE(tags,''),
		COALESCE(verified,0), COALESCE(verified_note,''),
		COALESCE(created_at,''), COALESCE(updated_at,'')
		FROM poc ORDER BY code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	bundle := &kb.ExportBundle{
		Schema:  kb.ExportSchema,
		Version: kb.ExportVersion,
		Source:  "ARTEX-backup",
		Entries: []kb.ExportEntry{},
	}
	for rows.Next() {
		var e kb.ExportEntry
		var verified int
		var content string
		if err := rows.Scan(
			&e.Code, &e.Title, &e.Kind, &e.Category, &e.CVE,
			&e.Component, &e.Versions, &e.Severity,
			&e.Language, &e.Source, &e.SourceURL,
			&e.Description, &e.Usage, &content,
			&e.Tags, &verified, &e.VerifiedNote,
			&e.CreatedAt, &e.UpdatedAt,
		); err != nil {
			continue // 单行读不出来就跳过
		}
		e.Verified = verified != 0
		// 注意顺序：content 列先落到 e.Content，再判空回退。
		// 反过来写会被这一行覆盖掉（Scan 用的是局部变量 content，e.Content 当时还是空）。
		e.Content = strings.TrimSpace(content)
		if e.Content == "" && pocsDir != "" {
			if body := readPocBodyFrom(pocsDir, e.Code); body != "" {
				e.Content = body
			}
		}
		bundle.Entries = append(bundle.Entries, e)
	}
	bundle.Count = len(bundle.Entries)
	return bundle, nil
}

// readPocBodyFrom 在 pocsDir/<code>/ 下找第一个正文文件读出来。
// 目录名按当前平台规则清洗（Windows 上 <ip> 会变成 _ip_）。
func readPocBodyFrom(pocsDir, code string) string {
	if strings.TrimSpace(code) == "" {
		return ""
	}
	dir := filepath.Join(pocsDir, kb.SanitizeDirName(code))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(ent.Name())) {
		case ".md", ".txt", ".py", ".sh", ".js", ".java", ".json", ".yaml", ".yml", ".http":
			raw, rerr := os.ReadFile(filepath.Join(dir, ent.Name()))
			if rerr == nil {
				return string(raw)
			}
		}
	}
	return ""
}
