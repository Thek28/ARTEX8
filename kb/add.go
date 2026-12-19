package kb

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// AddInput is one backfill request. The "three-piece set" is mandatory:
// category (never "other"), engagement (id or name) + asset_target, and
// verified=true + verified_note. Missing pieces are returned to the caller so
// an agent can fix and retry.
type AddInput struct {
	Title     string
	Code      string // optional; derived from title+cve when empty
	Kind      string // poc | exp | script | template | payload (default poc)
	Category  string
	CVE       string
	Component string
	Versions  string
	Severity  string
	Language  string
	Source    string
	SourceURL string

	Description string
	Usage       string
	Content     string
	Filename    string // payload filename; derived from language when empty

	Verified     bool
	VerifiedNote string

	EngagementID   string
	EngagementName string
	AssetTarget    string
	FoundByAgent   string
	Tags           string
	CreatedBy      string

	// Polarity is an optional explicit classification; stored in ARTEX's
	// sidecar (the DSH schema has no such column and is never altered).
	Polarity string

	// Manual marks a human-entered entry (UI form). Human input drops the
	// agent-side "three-piece set" gate: engagement/asset_target become
	// optional and verified defaults to whatever the operator ticked.
	Manual bool
	// ProtectLocal=true 走同步合并语义：内容按远端更新，但本地独有的
	// 使用痕迹（verified / verified_note / hit_count / used_on）保留。
	ProtectLocal bool
	// KeepCode=true 时不重新 slug 化 code，按传入值原样落库。
	//
	// 导入/同步必须开它：slugCode 会把 code 截断到 60 字符、把非字母数字换成 '-'，
	// 于是一个本来合法的导出 code 被改写后与库里那条对不上，ON CONFLICT 认不出来，
	// 结果「同步」变成本地凭空多出一批重复条目（实测：自同步一次多出 150 条）。
	KeepCode bool
}

// MissingError reports the mandatory fields a rejected backfill did not provide.
type MissingError struct{ Missing []string }

func (e *MissingError) Error() string {
	return "缺少必填项：" + strings.Join(e.Missing, "、")
}

// AddResult describes a successful backfill.
type AddResult struct {
	ID      int64
	Code    string
	Created bool
	Path    string
}

// Add validates and writes one entry: payload file under pocs/<code>/, then a
// short upsert transaction that also refreshes the FTS index. Existing entries
// with the same code are merged (their reuse counters are preserved).
func (c *Client) Add(in AddInput) (*AddResult, error) {
	if c == nil {
		return nil, fmt.Errorf("知识库未启用")
	}
	if missing := validateAdd(in); len(missing) > 0 {
		return nil, &MissingError{Missing: missing}
	}

	code := strings.TrimSpace(in.Code)
	if code == "" {
		code = slugCode(in.Title, strings.TrimSpace(in.CVE))
	} else if !in.KeepCode {
		// 只有「新建」时才把用户给的 code 规整成 slug。
		// 导入/同步过来的 code 是源库的稳定标识，改写它会导致认不出同一条。
		code = slugCode(code, "")
	}
	// 目录名要按平台清洗：code 在导入/同步时刻意不改写（它是源库的稳定标识），
	// 但 Windows 不允许 < > : " | ? * 和非打印字符。知识库里大量 POC 的 code
	// 来自标题，带 <ip> / <target> 这类占位符 —— 直接拼路径会让 os.MkdirAll
	// 在 Windows 上失败（"filename, directory name, or volume label syntax is
	// incorrect"）。DB 里存的 code 保持原样，只有物理目录名被清洗。
	dir := filepath.Join(c.pocsDir, SanitizeDirName(code))
	if !within(c.pocsDir, dir) {
		return nil, fmt.Errorf("code 非法（越出 pocs 目录）: %s", code)
	}

	// Payload file first (outside the transaction: filesystems have no rollback).
	var filePath string
	if strings.TrimSpace(in.Content) != "" {
		filename := sanitizeFilename(in.Filename)
		if filename == "" {
			filename = defaultFilename(in.Language)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("创建目录失败: %w", err)
		}
		filePath = filepath.Join(dir, filename)
		if !within(c.pocsDir, filePath) {
			return nil, fmt.Errorf("文件名非法: %s", filename)
		}
		if err := os.WriteFile(filePath, []byte(in.Content), 0o644); err != nil {
			return nil, fmt.Errorf("写入正文失败: %w", err)
		}
	}

	// 入库只存相对路径（pocs/<code>/<file>）：知识库常常整个目录拷到别的机器，
	// 存绝对路径会让老条目在那边全部指向不存在的文件。返回值仍给绝对路径。
	storedPath := ""
	if filePath != "" {
		if rel, err := filepath.Rel(c.dir, filePath); err == nil && !strings.HasPrefix(rel, "..") {
			storedPath = filepath.ToSlash(rel)
		} else {
			storedPath = filePath
		}
	}

	now := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		kind = "poc"
	}
	source := strings.TrimSpace(in.Source)
	if source == "" {
		source = "self"
	}
	createdBy := strings.TrimSpace(in.CreatedBy)
	if createdBy == "" {
		createdBy = "artex"
	}

	tx, err := c.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var existing int64
	created := true
	if err := tx.QueryRow(`SELECT id FROM poc WHERE code = ?`, code).Scan(&existing); err == nil {
		created = false
	}

	verified := 0
	if in.Verified {
		verified = 1
	}
	// 同步场景走保护性 upsert：内容更新，但本地验证结论与使用计数不被远端覆盖。
	// 普通 Add 的 upsert 里写着 verified=excluded.verified，同步一次就会把本机
	// 「验过」的结论盖成本机的对端「没验过」。见 ImportOptions.ProtectLocal。
	conflictClause := `DO UPDATE SET
  title=excluded.title, kind=excluded.kind, category=excluded.category,
  cve=COALESCE(NULLIF(excluded.cve,''), poc.cve),
  component=COALESCE(NULLIF(excluded.component,''), poc.component),
  versions=COALESCE(NULLIF(excluded.versions,''), poc.versions),
  severity=COALESCE(NULLIF(excluded.severity,''), poc.severity),
  language=COALESCE(NULLIF(excluded.language,''), poc.language),
  source=COALESCE(NULLIF(excluded.source,''), poc.source),
  source_url=COALESCE(NULLIF(excluded.source_url,''), poc.source_url),
  description=excluded.description, usage=excluded.usage,
  content=CASE WHEN excluded.content <> '' THEN excluded.content ELSE poc.content END,
  path=CASE WHEN excluded.path <> '' THEN excluded.path ELSE poc.path END,
  verified=excluded.verified, verified_note=excluded.verified_note,
  engagement_id=COALESCE(NULLIF(excluded.engagement_id,''), poc.engagement_id),
  engagement_name=COALESCE(NULLIF(excluded.engagement_name,''), poc.engagement_name),
  asset_target=excluded.asset_target,
  found_by_agent=COALESCE(NULLIF(excluded.found_by_agent,''), poc.found_by_agent),
  tags=COALESCE(NULLIF(excluded.tags,''), poc.tags),
  created_by=COALESCE(NULLIF(excluded.created_by,''), poc.created_by),
  updated_at=excluded.updated_at`
	if in.ProtectLocal {
		// 三条保护：
		//   verified      本地已验证就保持 true（远端的 false 不能降级）
		//   verified_note 本地非空时保留本地结论
		//   hit_count / used_on 完全不动（本机使用记录）
		conflictClause = `DO UPDATE SET
  title=excluded.title, kind=excluded.kind, category=excluded.category,
  cve=COALESCE(NULLIF(excluded.cve,''), poc.cve),
  component=COALESCE(NULLIF(excluded.component,''), poc.component),
  versions=COALESCE(NULLIF(excluded.versions,''), poc.versions),
  severity=COALESCE(NULLIF(excluded.severity,''), poc.severity),
  language=COALESCE(NULLIF(excluded.language,''), poc.language),
  source=COALESCE(NULLIF(excluded.source,''), poc.source),
  source_url=COALESCE(NULLIF(excluded.source_url,''), poc.source_url),
  description=CASE WHEN excluded.description <> '' THEN excluded.description ELSE poc.description END,
  usage=CASE WHEN excluded.usage <> '' THEN excluded.usage ELSE poc.usage END,
  content=CASE WHEN excluded.content <> '' THEN excluded.content ELSE poc.content END,
  path=CASE WHEN excluded.path <> '' THEN excluded.path ELSE poc.path END,
  verified=CASE WHEN poc.verified = 1 THEN 1 ELSE excluded.verified END,
  verified_note=CASE WHEN poc.verified = 1 AND poc.verified_note <> '' THEN poc.verified_note ELSE excluded.verified_note END,
  engagement_id=COALESCE(NULLIF(excluded.engagement_id,''), poc.engagement_id),
  engagement_name=COALESCE(NULLIF(excluded.engagement_name,''), poc.engagement_name),
  asset_target=CASE WHEN excluded.asset_target <> '' THEN excluded.asset_target ELSE poc.asset_target END,
  found_by_agent=COALESCE(NULLIF(excluded.found_by_agent,''), poc.found_by_agent),
  tags=COALESCE(NULLIF(excluded.tags,''), poc.tags),
  created_by=COALESCE(NULLIF(excluded.created_by,''), poc.created_by),
  updated_at=excluded.updated_at`
	}
	_, err = tx.Exec(`
INSERT INTO poc (code, title, kind, category, cve, component, versions, severity, language, source, source_url,
  description, usage, content, path, verified, verified_note, hit_count, used_on, engagement_id, engagement_name,
  asset_target, found_by_agent, tags, created_by, created_at, updated_at)
VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,'',?,?,?,?,?,?,?,?)
ON CONFLICT(code) `+conflictClause,
		code, in.Title, kind, in.Category, in.CVE, in.Component, in.Versions, in.Severity,
		in.Language, source, in.SourceURL,
		in.Description, in.Usage, in.Content, storedPath,
		verified, in.VerifiedNote,
		in.EngagementID, in.EngagementName, in.AssetTarget, in.FoundByAgent, in.Tags, createdBy,
		now, now)
	if err != nil {
		return nil, fmt.Errorf("写入知识库失败: %w", err)
	}

	id := existing
	if created {
		if err := tx.QueryRow(`SELECT id FROM poc WHERE code = ?`, code).Scan(&id); err != nil {
			return nil, fmt.Errorf("读取新条目 id 失败: %w", err)
		}
	}
	if c.hasFTS {
		if err := reindexFTS(tx, id, in.Title, in.CVE, in.Component, in.Versions, in.Tags, in.Description, in.Content); err != nil {
			// FTS 维护失败不阻断主写入（旧库结构差异时静默降级）。
			log.Printf("[kb] FTS 索引维护失败（条目已写入）: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// Sidecar polarity (ARTEX-side only; never written to the DSH schema).
	if p := strings.TrimSpace(in.Polarity); p != "" && c.meta != nil {
		if err := c.meta.SaveKB(code, p, ""); err != nil {
			log.Printf("[kb] 保存极性覆盖失败 %s: %v", code, err)
		}
	}
	return &AddResult{ID: id, Code: code, Created: created, Path: filePath}, nil
}

// validateAdd enforces the three-piece set; the returned list names what is
// missing so an agent can supply it and retry.
func validateAdd(in AddInput) []string {
	var missing []string
	if strings.TrimSpace(in.Title) == "" {
		missing = append(missing, "title")
	}
	cat := strings.TrimSpace(in.Category)
	if cat == "" || cat == "other" || !ValidCategory(cat) {
		missing = append(missing, "category（必填，不能为 other；枚举："+strings.Join(Categories, "/")+"）")
	}
	if in.Manual {
		// 人工录入：只要求标题 + 归类；勾了已验证才要求证据。
		if in.Verified && strings.TrimSpace(in.VerifiedNote) == "" {
			missing = append(missing, "verified_note（勾选已验证时必须填写证据）")
		}
		if p := strings.TrimSpace(in.Polarity); p != "" && p != "positive" && p != "negative" && p != "context" {
			missing = append(missing, "polarity（只能为 positive/negative/context）")
		}
		return missing
	}
	if strings.TrimSpace(in.EngagementID) == "" && strings.TrimSpace(in.EngagementName) == "" {
		missing = append(missing, "engagement（engagement_id 或 engagement_name 至少填一个）")
	}
	if strings.TrimSpace(in.AssetTarget) == "" {
		missing = append(missing, "asset_target（发现该知识的目标资产）")
	}
	// context 是资料/背景类条目（第三方框架、公开复现的阅读笔记），本来就没有
	// 本环境实测证据；强制 verified 只会逼 agent 编证据或放弃入库。实测类
	// （positive/negative）仍然要求 verified=true + 证据。
	if !in.Verified && strings.TrimSpace(in.Polarity) != "context" {
		missing = append(missing, "verified（实测类条目必须为已实测验证；资料类请传 polarity=context）")
	}
	if in.Verified && strings.TrimSpace(in.VerifiedNote) == "" {
		missing = append(missing, "verified_note（勾选已验证时必须填写证据）")
	}
	if p := strings.TrimSpace(in.Polarity); p != "" && p != "positive" && p != "negative" && p != "context" {
		missing = append(missing, "polarity（只能为 positive/negative/context）")
	}
	return missing
}

// reindexFTS replaces one row in the FTS mirror (poc_id is stored as TEXT, same
// convention as the DSH writers).
func reindexFTS(tx *sql.Tx, id int64, title, cve, component, versions, tags, description, content string) error {
	if _, err := tx.Exec(`DELETE FROM poc_fts WHERE poc_id = ?`, ftsPocID(id)); err != nil {
		return err
	}
	_, err := tx.Exec(
		`INSERT INTO poc_fts(poc_id, title, cve, component, versions, tags, description, content) VALUES (?,?,?,?,?,?,?,?)`,
		ftsPocID(id), title, cve, component, versions, tags, description, content)
	return err
}

// sanitizeFilename strips path separators / control characters and forbids
// dot-only names.
// sanitizeWinName 按 Windows 的文件名规则清洗一个路径段。
//
// Windows 是三个平台里限制最严的：< > : " | ? * 、0x00-0x1F 控制字符、
// 结尾的点和空格都不允许，CON / NUL / COM1 这类设备名也不能当文件名。
// Linux 与 macOS 只禁 "/" 和 NUL，但按 Windows 规则产出的名字在三边都合法，
// 所以打包时无条件用它，保证备份包能跨平台解开。
func sanitizeWinName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '<' || r == '>' || r == ':' || r == '"' || r == '|' ||
			r == '?' || r == '*' || r == '\\' || r == '/' || r < 32:
			b.WriteRune('_')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimRight(b.String(), ". ")
	if out == "" {
		return "_"
	}
	switch strings.ToUpper(strings.SplitN(out, ".", 2)[0]) {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return "_" + out
	}
	return out
}

// SanitizeNameWindows 无条件按 Windows 规则清洗，供打包使用。
// 打包不按当前平台走：产出的包要能被 win / linux / mac 都解开。
func SanitizeNameWindows(s string) string { return sanitizeWinName(s) }

// SanitizeDirName 按**当前平台**清洗目录名，供导入落地使用。
//
// 只在 Windows 动手：Linux / macOS 允许尖括号等字符，而知识库里已经有成千上万个
// 这样的目录，改写它们只会制造不一致；Windows 上不改就没法建目录。
func SanitizeDirName(s string) string {
	if runtime.GOOS != "windows" {
		return s
	}
	return sanitizeWinName(s)
}

// SanitizeRelPathWindows 把 zip 内的相对路径按 Windows 规则逐段清洗。
func SanitizeRelPathWindows(rel string) string {
	segs := strings.Split(filepath.ToSlash(rel), "/")
	for i, seg := range segs {
		segs[i] = sanitizeWinName(seg)
	}
	return strings.Join(segs, "/")
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	name = filepath.Base(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteRune('_')
		case r < 32:
			// drop control characters
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == "." || out == ".." {
		return ""
	}
	return out
}

// defaultFilename maps a language tag to the payload filename the DSH side
// expects (poc.py / poc.sh / ...).
func defaultFilename(language string) string {
	ext := map[string]string{
		"python": "py", "go": "go", "java": "java", "bash": "sh", "http": "http",
		"nuclei": "yaml", "js": "js", "php": "php", "markdown": "md", "md": "md",
		"powershell": "ps1", "shell": "sh", "c": "c", "ruby": "rb",
	}[strings.ToLower(strings.TrimSpace(language))]
	if ext == "" {
		ext = "txt"
	}
	return "poc." + ext
}

// ftsPocID renders the row id the way the DSH writers store it (TEXT).
func ftsPocID(id int64) string { return strconv.FormatInt(id, 10) }
