package db

import "database/sql"

// Stores for the two skill-library sidecars added in schema §K:
//   - skill_categories: page override / import-time inference per skill;
//   - skill_docs:     full-text index of SKILL.md / references/ / scripts/.

// SkillCategoryRow is one skill_categories row.
type SkillCategoryRow struct {
	Category string
	Source   string // page | inferred
}

// SkillCategories returns all sidecar rows keyed by skill (directory name).
func (d *DB) SkillCategories() (map[string]SkillCategoryRow, error) {
	out := map[string]SkillCategoryRow{}
	rows, err := d.Query(`SELECT skill, COALESCE(category,''), COALESCE(source,'') FROM skill_categories`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var skill string
		var row SkillCategoryRow
		if err := rows.Scan(&skill, &row.Category, &row.Source); err != nil {
			return nil, err
		}
		out[skill] = row
	}
	return out, rows.Err()
}

// SaveSkillCategory upserts one sidecar row.
func (d *DB) SaveSkillCategory(skill, category, source string) error {
	_, err := d.Exec(`
INSERT INTO skill_categories (skill, category, source, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (skill) DO UPDATE SET category=excluded.category, source=excluded.source, updated_at=now()`,
		skill, category, source)
	return err
}

// DeleteSkillCategory removes the sidecar row (page override cleared / skill
// deleted).
func (d *DB) DeleteSkillCategory(skill string) error {
	_, err := d.Exec(`DELETE FROM skill_categories WHERE skill=$1`, skill)
	return err
}

// SkillDocStamp is the incremental-refresh fingerprint of one indexed file.
type SkillDocStamp struct {
	Mtime int64
	Size  int64
}

// SkillDocStamps returns path -> (mtime,size) for one skill.
func (d *DB) SkillDocStamps(skill string) (map[string]SkillDocStamp, error) {
	out := map[string]SkillDocStamp{}
	rows, err := d.Query(`SELECT path, mtime, size FROM skill_docs WHERE skill=$1`, skill)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var path string
		var st SkillDocStamp
		if err := rows.Scan(&path, &st.Mtime, &st.Size); err != nil {
			return nil, err
		}
		out[path] = st
	}
	return out, rows.Err()
}

// UpsertSkillDoc writes one indexed file.
func (d *DB) UpsertSkillDoc(skill, path, kind, content string, mtime, size int64) error {
	_, err := d.Exec(`
INSERT INTO skill_docs (skill, path, kind, content, mtime, size, updated_at)
VALUES ($1,$2,$3,$4,$5,$6, now())
ON CONFLICT (skill, path) DO UPDATE SET
  kind=excluded.kind, content=excluded.content, mtime=excluded.mtime, size=excluded.size, updated_at=now()`,
		skill, path, kind, content, mtime, size)
	return err
}

// DeleteStaleSkillDocs removes rows for files that no longer exist (keep holds
// the current file set of the skill).
func (d *DB) DeleteStaleSkillDocs(skill string, keep []string) error {
	_, err := d.Exec(`DELETE FROM skill_docs WHERE skill=$1 AND NOT (path = ANY($2))`, skill, keep)
	return err
}

// DeleteSkillDocsForSkill drops the whole index of one skill (skill deleted).
func (d *DB) DeleteSkillDocsForSkill(skill string) error {
	_, err := d.Exec(`DELETE FROM skill_docs WHERE skill=$1`, skill)
	return err
}

// SkillDocHit is one matching document (content included; the caller extracts
// line numbers / snippets in Go).
type SkillDocHit struct {
	Skill   string
	Path    string
	Kind    string
	Content string
}

// SearchSkillDocs returns documents whose content matches the pattern. pattern
// must already be an escaped ILIKE pattern ("%...%"). With trgm the ordering is
// by trigram similarity (pg_trgm); without it the shorter documents rank first.
func (d *DB) SearchSkillDocs(pattern, raw string, limit int, trgm bool) ([]SkillDocHit, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if trgm {
		rows, err = d.Query(`
SELECT skill, path, kind, content FROM skill_docs
WHERE content ILIKE $1 ESCAPE '\'
ORDER BY similarity(content, $2) DESC, length(content) ASC
LIMIT $3`, pattern, raw, limit)
	} else {
		rows, err = d.Query(`
SELECT skill, path, kind, content FROM skill_docs
WHERE content ILIKE $1 ESCAPE '\'
ORDER BY length(content) ASC
LIMIT $2`, pattern, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillDocHit{}
	for rows.Next() {
		var h SkillDocHit
		if err := rows.Scan(&h.Skill, &h.Path, &h.Kind, &h.Content); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
