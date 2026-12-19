package server

// 本地公开 CVE 语料检索（系统工具 cve_search）。
//
// 背景：0.4.8 曾有编译进二进制的 cve_search（读 redteam/cve.db，本地语料约 228k 条）。
// 0.4.12 上游去掉了该工具与语料库；这里按原版定位（系统工具、同样的入参 schema、
// 同样的 Agent 绑定）重新实现，并改用 NVD 官方数据把语料补全（2002–2026 全量 +
// 每日增量，见 redteam/cve_tools/cve_sync.py 与 /etc/cron.d/artex-cve-sync）。
//
// 语料库：SQLite（WAL），表 cve(id,year,vendor,products,published,desc,refs) +
// 外部内容 FTS5 索引 cve_fts(id,vendor,products,desc) + meta(key,value)。
// 本工具只读打开；检索路径：CVE 编号精确查 → FTS5（多词 AND + bm25）→ LIKE 兜底 → 条件浏览。

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Autumn-27/artex/config"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	_ "modernc.org/sqlite"
)

const cveSearchDesc = "检索本地公开 CVE 语料（NVD 全量历史 + 每日增量，离线秒级）。用途：看到目标跑某个组件（PAN-OS / Struts2 / ThinkPHP / Log4j / 1Panel …），" +
	"先查它有哪些公开 CVE，再决定往哪个方向打。\n" +
	"和 kb_search 的区别：cve_search 查「有什么洞」（公开语料，不含利用代码）；kb_search 查「怎么打」（自己验证过的 POC/EXP）。\n" +
	"先用本工具摸面，再用 kb_search 找弹药。\n" +
	"参数：q=产品/组件/漏洞类型关键词，或直接填 CVE 编号；可选 year、vendor、product、limit（默认 20，上限 100）。"

var (
	cveIDRe    = regexp.MustCompile(`(?i)\bCVE-\d{4}-\d{4,7}\b`)
	cveTokenRe = regexp.MustCompile(`[0-9A-Za-z][0-9A-Za-z_.\-]*|[\p{Han}]+`)
	cveSpaceRe = regexp.MustCompile(`\s+`)
)

func cveDBPath(s *Server) string {
	if v := strings.TrimSpace(os.Getenv("ARTEX_CVE_DB")); v != "" {
		return v
	}
	if s != nil && s.kb != nil {
		if d := strings.TrimSpace(s.kb.Dir()); d != "" {
			return filepath.Join(d, "cve.db")
		}
	}
	if d := strings.TrimSpace(config.KnowledgeDir()); d != "" {
		return filepath.Join(d, "cve.db")
	}
	return "/app/redteam/cve.db"
}

func cveClean(s string) string {
	return strings.TrimSpace(cveSpaceRe.ReplaceAllString(s, " "))
}

func cveTruncate(s string, n int) string {
	s = cveClean(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimRight(string(r[:n-1]), " ") + "…"
}

func cveEscLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func cveIntParam(v any, def int) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(x), "%d", &n); err == nil {
			return n
		}
	}
	return def
}

func cveStrParam(v any) string {
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func cveComma(n int) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	return string(out)
}

type cveDBRow struct {
	id        string
	year      sql.NullInt64
	vendor    sql.NullString
	products  sql.NullString
	published sql.NullString
	desc      sql.NullString
	refs      sql.NullString
}

const cveSelectCols = `c.id, c.year, c.vendor, c.products, c.published, c."desc" AS description, c.refs`

func cveScanRows(rows *sql.Rows) ([]cveDBRow, error) {
	defer rows.Close()
	var out []cveDBRow
	for rows.Next() {
		var r cveDBRow
		if err := rows.Scan(&r.id, &r.year, &r.vendor, &r.products, &r.published, &r.desc, &r.refs); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// cveFilterSQL 构造 c.year/vendor/products 的公共过滤片段。
func cveFilterSQL(year *int, vendor, product string) ([]string, []any) {
	var where []string
	var args []any
	if year != nil {
		where = append(where, "c.year = ?")
		args = append(args, *year)
	}
	if vendor != "" {
		where = append(where, `c.vendor LIKE ? ESCAPE '\'`)
		args = append(args, "%"+cveEscLike(vendor)+"%")
	}
	if product != "" {
		where = append(where, `c.products LIKE ? ESCAPE '\'`)
		args = append(args, "%"+cveEscLike(product)+"%")
	}
	return where, args
}

func cveQuery(ctx context.Context, db *sql.DB, q string, year *int, vendor, product string, limit int) (rows []cveDBRow, total int, mode string, err error) {
	baseWhere, baseArgs := cveFilterSQL(year, vendor, product)

	// 1) q 里出现 CVE 编号：按 id 精确查（可多个）。
	if ids := cveIDRe.FindAllString(q, -1); len(ids) > 0 {
		seen := map[string]bool{}
		var uniq []string
		for _, id := range ids {
			id = strings.ToUpper(id)
			if !seen[id] {
				seen[id] = true
				uniq = append(uniq, id)
			}
		}
		ph := strings.TrimRight(strings.Repeat("?,", len(uniq)), ",")
		where := append([]string{"c.id IN (" + ph + ")"}, baseWhere...)
		args := append([]any{}, make([]any, 0, len(uniq))...)
		for _, id := range uniq {
			args = append(args, id)
		}
		args = append(args, baseArgs...)
		cond := strings.Join(where, " AND ")
		if err = db.QueryRowContext(ctx, "SELECT count(*) FROM cve c WHERE "+cond, args...).Scan(&total); err != nil {
			return nil, 0, "", err
		}
		rs, qerr := db.QueryContext(ctx, "SELECT "+cveSelectCols+" FROM cve c WHERE "+cond+" ORDER BY c.published DESC, c.id DESC LIMIT ?", append(args, limit)...)
		if qerr != nil {
			return nil, 0, "", qerr
		}
		rows, err = cveScanRows(rs)
		return rows, total, "id", err
	}

	var tokens []string
	for _, t := range cveTokenRe.FindAllString(q, -1) {
		t = strings.Trim(t, ".-_")
		if t == "" {
			continue
		}
		tokens = append(tokens, t)
		if len(tokens) >= 8 {
			break
		}
	}
	isFTSStop := func(t string) bool {
		switch strings.ToUpper(t) {
		case "AND", "OR", "NOT", "NEAR":
			return true
		}
		return false
	}
	// FTS 短语 token 去掉布尔关键字；LIKE 兜底仍使用原始 token 列表。
	var ftsParts []string
	for _, t := range tokens {
		if isFTSStop(t) {
			continue
		}
		ftsParts = append(ftsParts, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
	}

	// 2) FTS5 全文检索（bm25 相关度排序）。
	if len(ftsParts) > 0 {
		where := append([]string{"cve_fts MATCH ?"}, baseWhere...)
		args := append([]any{strings.Join(ftsParts, " AND ")}, baseArgs...)
		join := " FROM cve_fts JOIN cve c ON c.rowid = cve_fts.rowid WHERE " + strings.Join(where, " AND ")
		cerr := db.QueryRowContext(ctx, "SELECT count(*)"+join, args...).Scan(&total)
		if cerr == nil && total > 0 {
			rs, qerr := db.QueryContext(ctx, "SELECT "+cveSelectCols+join+" ORDER BY bm25(cve_fts), c.published DESC LIMIT ?", append(args, limit)...)
			if qerr == nil {
				r, serr := cveScanRows(rs)
				if serr == nil {
					return r, total, "fts", nil
				}
			}
		}
	}

	// 3) LIKE 兜底（处理连字符/点号/中文等 FTS 分词差异，以及 FTS 查询语法失败）。
	if len(tokens) > 0 {
		where := append([]string{}, baseWhere...)
		args := append([]any{}, baseArgs...)
		for _, t := range tokens {
			pat := "%" + cveEscLike(t) + "%"
			where = append(where, `(c.id LIKE ? ESCAPE '\' OR c.vendor LIKE ? ESCAPE '\' OR c.products LIKE ? ESCAPE '\' OR c."desc" LIKE ? ESCAPE '\')`)
			args = append(args, pat, pat, pat, pat)
		}
		wsql := " WHERE " + strings.Join(where, " AND ")
		if err = db.QueryRowContext(ctx, "SELECT count(*) FROM cve c"+wsql, args...).Scan(&total); err != nil {
			return nil, 0, "", err
		}
		rs, qerr := db.QueryContext(ctx, "SELECT "+cveSelectCols+" FROM cve c"+wsql+" ORDER BY c.published DESC, c.year DESC, c.id DESC LIMIT ?", append(args, limit)...)
		if qerr != nil {
			return nil, 0, "", qerr
		}
		rows, err = cveScanRows(rs)
		return rows, total, "like", err
	}

	// 4) 无关键词：按条件浏览（未限定年份时优先有发布日期的，按日期倒序）。
	where := append([]string{}, baseWhere...)
	args := append([]any{}, baseArgs...)
	if year == nil {
		where = append(where, "c.published <> ''")
	}
	wsql := ""
	if len(where) > 0 {
		wsql = " WHERE " + strings.Join(where, " AND ")
	}
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM cve c"+wsql, args...).Scan(&total); err != nil {
		return nil, 0, "", err
	}
	rs, qerr := db.QueryContext(ctx, "SELECT "+cveSelectCols+" FROM cve c"+wsql+" ORDER BY c.published DESC, c.year DESC, c.id DESC LIMIT ?", append(args, limit)...)
	if qerr != nil {
		return nil, 0, "", qerr
	}
	rows, err = cveScanRows(rs)
	return rows, total, "browse", err
}

func (s *Server) cveSearchTool() actool.CoreTool {
	schema := objSchema(map[string]any{
		"q":       strParam(`关键词：产品名 / 组件名 / 漏洞类型（英文效果最佳），如 "PAN-OS" "command injection" "Struts2"；也可直接填 CVE 编号如 CVE-2021-44228（留空则按其它条件浏览）`),
		"year":    map[string]any{"type": "integer", "description": "可选：只查某一年，如 2024"},
		"limit":   map[string]any{"type": "integer", "description": "可选：最多返回条数，默认 20，上限 100"},
		"vendor":  strParam(`可选：厂商名子串，如 "Apache" "Palo Alto"`),
		"product": strParam(`可选：产品名子串，如 "Log4j" "ThinkPHP"`),
	})
	return actool.Build(actool.Spec{
		Name: "cve_search", Description: cveSearchDesc, Schema: schema,
		ReadOnly:   func(json.RawMessage) bool { return true },
		Concurrent: func(json.RawMessage) bool { return true },
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var params map[string]any
			if len(in) > 0 {
				_ = json.Unmarshal(in, &params)
			}
			q := cveClean(cveStrParam(params["q"]))
			vendor := cveClean(cveStrParam(params["vendor"]))
			product := cveClean(cveStrParam(params["product"]))
			limit := cveIntParam(params["limit"], 20)
			if limit <= 0 {
				limit = 20
			}
			if limit > 100 {
				limit = 100
			}
			var yearPtr *int
			if y, ok := params["year"]; ok && y != nil {
				ys := strings.TrimSpace(fmt.Sprint(y))
				if ys != "" && ys != "<nil>" {
					if n := cveIntParam(y, -1); n >= 1999 && n <= 2100 {
						yearPtr = &n
					}
				}
			}

			path := cveDBPath(s)
			if _, statErr := os.Stat(path); statErr != nil {
				return actool.Text(fmt.Sprintf("CVE 语料库不存在：%s\n尚未同步语料。请在服务器运行：docker exec laowei412-artex python3 /app/redteam/cve_tools/cve_sync.py --since 2026-09-07", path)), nil
			}
			dsn := "file:" + path + "?mode=ro&_pragma=busy_timeout(8000)"
			db, openErr := sql.Open("sqlite", dsn)
			if openErr != nil {
				return actool.Errorf("打开 CVE 语料库失败: " + openErr.Error()), nil
			}
			defer db.Close()
			db.SetMaxOpenConns(1)

			rows, total, mode, qerr := cveQuery(ctx, db, q, yearPtr, vendor, product, limit)
			if qerr != nil {
				return actool.Errorf("CVE 语料检索失败: " + qerr.Error()), nil
			}

			var totalAll int
			_ = db.QueryRowContext(ctx, "SELECT count(*) FROM cve").Scan(&totalAll)
			meta := map[string]string{}
			if mr, merr := db.QueryContext(ctx, "SELECT key, value FROM meta"); merr == nil {
				for mr.Next() {
					var k, v sql.NullString
					if mr.Scan(&k, &v) == nil && k.Valid {
						meta[k.String] = v.String
					}
				}
				_ = mr.Close()
			}
			lastSync := meta["last_sync_utc"]
			if lastSync == "" {
				if fi, serr := os.Stat(path); serr == nil {
					lastSync = fi.ModTime().UTC().Format("2006-01-02T15:04:05Z")
				} else {
					lastSync = "未知"
				}
			}

			var conds []string
			if q != "" {
				conds = append(conds, fmt.Sprintf("q=%q", q))
			}
			if yearPtr != nil {
				conds = append(conds, fmt.Sprintf("year=%d", *yearPtr))
			}
			if vendor != "" {
				conds = append(conds, fmt.Sprintf("vendor~%q", vendor))
			}
			if product != "" {
				conds = append(conds, fmt.Sprintf("product~%q", product))
			}
			condText := strings.Join(conds, "，")
			if condText == "" {
				condText = "（无条件，按发布日期倒序）"
			}

			var b strings.Builder
			shown := total
			if shown > limit {
				shown = limit
			}
			fmt.Fprintf(&b, "CVE 公开语料离线检索 · 命中 %d 条（显示前 %d 条）\n", total, shown)
			fmt.Fprintf(&b, "条件: %s ｜ 语料总量: %s 条 ｜ 最近同步: %s\n", condText, cveComma(totalAll), lastSync)
			if total == 0 || len(rows) == 0 {
				b.WriteString("没有匹配的 CVE。\n")
				b.WriteString("建议：换更短或更通用的关键词（产品名 / 组件名 / 漏洞类型英文词，如 Apache、Struts2、command injection），去掉 year/vendor/product 过滤；若要看自有已验证的 POC/EXP 弹药，改用 kb_search。\n")
				return actool.Text(b.String()), nil
			}
			b.WriteString(strings.Repeat("─", 60) + "\n")
			for i, r := range rows {
				yv := "?"
				if r.year.Valid {
					yv = fmt.Sprintf("%d", r.year.Int64)
				}
				vend := cveTruncate(r.vendor.String, 90)
				if vend == "" {
					vend = "—"
				}
				prod := cveTruncate(r.products.String, 120)
				if prod == "" {
					prod = "—"
				}
				pub := cveClean(r.published.String)
				if pub == "" {
					pub = "未知"
				}
				fmt.Fprintf(&b, "%d) %s  [%s]  %s / %s\n", i+1, r.id, yv, vend, prod)
				fmt.Fprintf(&b, "   发布 %s\n", pub)
				if d := cveTruncate(r.desc.String, 260); d != "" {
					fmt.Fprintf(&b, "   %s\n", d)
				}
				var refs []string
				if raw := strings.TrimSpace(r.refs.String); raw != "" {
					_ = json.Unmarshal([]byte(raw), &refs)
				}
				if len(refs) > 0 {
					n := len(refs)
					if n > 3 {
						n = 3
					}
					more := ""
					if len(refs) > 3 {
						more = fmt.Sprintf(" 等 %d 条", len(refs))
					}
					fmt.Fprintf(&b, "   参考: %s%s\n", strings.Join(refs[:n], " | "), more)
				}
			}
			b.WriteString(strings.Repeat("─", 60) + "\n")
			if mode == "like" {
				b.WriteString("（FTS 未命中，以下为 LIKE 模糊匹配结果）\n")
			}
			b.WriteString("提示：公开 CVE 语料说明「组件有哪些公开漏洞」，不含利用代码；确认组件与版本后，再用 kb_search 找已验证的 POC/EXP 与打法，用 nuclei 做模板验证。\n")
			return actool.Text(b.String()), nil
		},
	})
}
