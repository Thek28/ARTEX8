package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestSkillDocsIndexSearchRoundTrip exercises the real PostgreSQL path end to
// end: incremental disk walk → skill_docs index → snippet-bearing search, plus
// the skill_categories sidecar. Skipped automatically when PG is unavailable.
func TestSkillDocsIndexSearchRoundTrip(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	// LIFO：先注册 Close，最后注册删除——保证删行时连接池还活着。
	t.Cleanup(func() { _ = m.Close() })

	skill := fmt.Sprintf("zz-skilldocs-test-%d", time.Now().UnixNano())
	root := t.TempDir()
	dir := filepath.Join(root, skill)
	for _, d := range []string{dir, filepath.Join(dir, "scripts"), filepath.Join(dir, "refs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, content string) {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("SKILL.md", "---\nname: demo\n---\n反序列化利用总纲：shiro fastjson-xyz chain\nliteral 100%done marker\n")
	write("scripts/exp.py", "print('run fastjson-xyz exploit')\n")
	write("refs/notes.txt", "aaa100bbb done\n")
	write("payload.bin", "NUL\x00binary")
	write("image.png", "not indexed")

	t.Cleanup(func() {
		_ = m.pg.DeleteSkillDocsForSkill(skill)
		_ = m.pg.DeleteSkillCategory(skill)
	})

	kindOf := func(path string) string {
		var k string
		if err := m.pg.QueryRow(`SELECT kind FROM skill_docs WHERE skill=$1 AND path=$2`, skill, path).Scan(&k); err != nil {
			t.Fatalf("no index row for %s: %v", path, err)
		}
		return k
	}

	srv := &Server{skillDir: root, m: m}
	srv.refreshSkillDocs(skill)

	stamps, err := m.pg.SkillDocStamps(skill)
	if err != nil {
		t.Fatal(err)
	}
	if len(stamps) != 3 {
		t.Fatalf("indexed %d files (%v), want 3 (SKILL.md + scripts/exp.py + refs/notes.txt; .bin/.png excluded)", len(stamps), stamps)
	}
	if kindOf("SKILL.md") != "skill" || kindOf("scripts/exp.py") != "script" || kindOf("refs/notes.txt") != "reference" {
		t.Fatalf("kind classification wrong: %s/%s/%s",
			kindOf("SKILL.md"), kindOf("scripts/exp.py"), kindOf("refs/notes.txt"))
	}

	// Search by content — the CJK term goes through ILIKE like any other string.
	trgm := false
	if err := m.pg.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname='pg_trgm')`).Scan(&trgm); err != nil {
		t.Fatal(err)
	}
	hits, err := m.pg.SearchSkillDocs("%反序列化利用总纲%", "反序列化利用总纲", 50, trgm)
	if err != nil {
		t.Fatal(err)
	}
	var skillDoc *string
	for i, h := range hits {
		if h.Skill == skill && h.Path == "SKILL.md" {
			skillDoc = &hits[i].Content
		}
	}
	if skillDoc == nil {
		t.Fatalf("SKILL.md not returned for the CJK query (trgm=%v, %d hits)", trgm, len(hits))
	}
	// The snippet layer turns that hit into a highlighted, escaped line.
	marks := snippetMatches(*skillDoc, "反序列化利用总纲", 3)
	if len(marks) == 0 || !strings.Contains(marks[0].snippet, "<mark>") {
		t.Fatalf("no highlight produced for the CJK match: %+v", marks)
	}
	if marks[0].line != 4 {
		t.Fatalf("CJK match should be on line 4, got %d", marks[0].line)
	}

	// LIKE metacharacters must be neutralised: "100%done" is literal in SKILL.md,
	// while refs/notes.txt ("aaa100bbb done") would match an unescaped %100%done%.
	hits, err = m.pg.SearchSkillDocs("%"+escapeLikePG("100%done")+"%", "100%done", 50, trgm)
	if err != nil {
		t.Fatal(err)
	}
	sawLiteral, sawNotes := false, false
	for _, h := range hits {
		if h.Skill != skill {
			continue
		}
		switch h.Path {
		case "SKILL.md":
			sawLiteral = true
		case "refs/notes.txt":
			sawNotes = true
		}
	}
	if !sawLiteral {
		t.Fatal("escaped pattern must still match the literal percent text in SKILL.md")
	}
	if sawNotes {
		t.Fatal("escaped pattern matched a wildcard expansion — ESCAPE is broken")
	}
	// And the unescaped wildcard interpretation really does hit notes.txt (proves
	// the previous assertion is meaningful).
	hits, err = m.pg.SearchSkillDocs("%100%done%", "100%done", 50, false)
	if err != nil {
		t.Fatal(err)
	}
	sawNotes = false
	for _, h := range hits {
		if h.Skill == skill && h.Path == "refs/notes.txt" {
			sawNotes = true
		}
	}
	if !sawNotes {
		t.Fatal("unescaped wildcard pattern should match refs/notes.txt (wildcard semantics)")
	}

	// Incremental refresh: touching one file reindexes only that file, and a new
	// token becomes searchable.
	if err := os.WriteFile(filepath.Join(dir, "scripts", "exp.py"), []byte("print('marker-novel-77')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv.refreshSkillDocs(skill)
	hits, err = m.pg.SearchSkillDocs("%marker-novel-77%", "marker-novel-77", 50, false)
	if err != nil {
		t.Fatal(err)
	}
	updated := false
	for _, h := range hits {
		if h.Skill == skill && h.Path == "scripts/exp.py" {
			updated = true
		}
	}
	if !updated {
		t.Fatal("incremental refresh did not pick up the modified script")
	}

	// Stale cleanup keeps only the given paths.
	if err := m.pg.DeleteStaleSkillDocs(skill, []string{"SKILL.md"}); err != nil {
		t.Fatal(err)
	}
	stamps, err = m.pg.SkillDocStamps(skill)
	if err != nil {
		t.Fatal(err)
	}
	if len(stamps) != 1 {
		t.Fatalf("stale cleanup left %v, want only SKILL.md", stamps)
	}
	if _, ok := stamps["SKILL.md"]; !ok {
		t.Fatalf("SKILL.md disappeared from the index: %v", stamps)
	}

	// Deleting the skill directory purges its index.
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	srv.refreshSkillDocs(skill)
	if stamps, _ = m.pg.SkillDocStamps(skill); len(stamps) != 0 {
		t.Fatalf("deleted skill still indexed: %v", stamps)
	}

	// Category sidecar round-trip (page source overwrites inferred).
	if err := m.pg.SaveSkillCategory(skill, "web", "inferred"); err != nil {
		t.Fatal(err)
	}
	cats, err := m.pg.SkillCategories()
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := cats[skill]; !ok || got.Category != "web" || got.Source != "inferred" {
		t.Fatalf("category after inferred save = %+v (ok=%v)", got, ok)
	}
	if err := m.pg.SaveSkillCategory(skill, "crypto", "page"); err != nil {
		t.Fatal(err)
	}
	if cats, _ = m.pg.SkillCategories(); cats[skill].Category != "crypto" || cats[skill].Source != "page" {
		t.Fatalf("category after page save = %+v", cats[skill])
	}
	if err := m.pg.DeleteSkillCategory(skill); err != nil {
		t.Fatal(err)
	}
	if cats, _ = m.pg.SkillCategories(); cats[skill].Category != "" {
		t.Fatalf("category not cleared: %+v", cats[skill])
	}
}

// TestSkillDocKindMapping pins the file→kind mapping the UI groups by.
func TestSkillDocKindMapping(t *testing.T) {
	for _, tc := range []struct{ rel, want string }{
		{"SKILL.md", "skill"},
		{"scripts/exp.py", "script"},
		{"reference/notes.md", "reference"},
		{"SKILL.md.bak", "reference"},
	} {
		if got := skillDocKind(tc.rel); got != tc.want {
			t.Fatalf("skillDocKind(%q)=%q, want %q", tc.rel, got, tc.want)
		}
	}
}
