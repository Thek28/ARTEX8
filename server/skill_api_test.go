package server

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSkillAPIHandlersRoundTrip drives the three new HTTP handlers directly
// (no auth middleware): list+enum → content search → category write/clear.
// Skipped when PG is unavailable.
func TestSkillAPIHandlersRoundTrip(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	// LIFO：先注册 Close，最后注册删除——保证删行时连接池还活着。
	t.Cleanup(func() { _ = m.Close() })

	skill := "zz-skillapi-test"
	root := t.TempDir()
	dir := filepath.Join(root, skill)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 故意给一个非法 category，验证列表把它作为错误态上报。
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"),
		[]byte("---\nname: api-demo\ncategory: not-a-real-category\n---\nssrf 打点与元数据读取 ssrf-marker-123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("普通参考 notes-marker-456\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = m.pg.DeleteSkillDocsForSkill(skill)
		_ = m.pg.DeleteSkillCategory(skill)
	})

	srv := &Server{skillDir: root, m: m}
	srv.refreshSkillDocs(skill)

	// ── GET /api/skills ──
	w := httptest.NewRecorder()
	srv.fsListSkills(w, httptest.NewRequest("GET", "/api/skills", nil))
	if w.Code != 200 {
		t.Fatalf("list status=%d body=%s", w.Code, w.Body.String())
	}
	var list struct {
		Skills []struct {
			Name            string `json:"name"`
			Category        string `json:"category"`
			CategorySource  string `json:"category_source"`
			CategoryInvalid string `json:"category_invalid"`
		} `json:"skills"`
		Categories []SkillCategory `json:"categories"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Categories) != 13 {
		t.Fatalf("enum size=%d, want 13", len(list.Categories))
	}
	var found bool
	for _, s := range list.Skills {
		if s.Name != skill {
			continue
		}
		found = true
		if s.CategoryInvalid != "not-a-real-category" {
			t.Fatalf("非法 SKILL.md 值未上报: %+v", s)
		}
	}
	if !found {
		t.Fatalf("技能 %s 不在列表里", skill)
	}

	// ── GET /api/skills/search?q= ──
	w = httptest.NewRecorder()
	srv.searchSkillDocs(w, httptest.NewRequest("GET", "/api/skills/search?q=ssrf-marker-123", nil))
	if w.Code != 200 {
		t.Fatalf("search status=%d body=%s", w.Code, w.Body.String())
	}
	var sr struct {
		Hits []skillSearchHit `json:"hits"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &sr); err != nil {
		t.Fatal(err)
	}
	hitOK := false
	for _, h := range sr.Hits {
		if h.Skill == skill && h.Path == "SKILL.md" {
			hitOK = true
			if h.Line != 5 {
				t.Fatalf("行号=%d, want 5（frontmatter 4 行之后的正文行）", h.Line)
			}
			if !strings.Contains(h.Snippet, "<mark>ssrf-marker-123</mark>") {
				t.Fatalf("高亮缺失: %q", h.Snippet)
			}
		}
	}
	if !hitOK {
		t.Fatalf("搜索未命中 %s/SKILL.md: %+v", skill, sr.Hits)
	}
	// 空 q → 400
	w = httptest.NewRecorder()
	srv.searchSkillDocs(w, httptest.NewRequest("GET", "/api/skills/search?q=", nil))
	if w.Code != 400 {
		t.Fatalf("空 q status=%d, want 400", w.Code)
	}

	// ── PUT /api/skills/{name}/category ──
	put := func(cat string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("PUT", "/api/skills/"+skill+"/category", strings.NewReader(`{"category":"`+cat+`"}`))
		req.SetPathValue("name", skill)
		rec := httptest.NewRecorder()
		srv.setSkillCategory(rec, req)
		return rec
	}
	if rec := put("bogus"); rec.Code != 400 {
		t.Fatalf("非法分类 status=%d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if rec := put("web"); rec.Code != 200 {
		t.Fatalf("设置分类 status=%d body=%s", rec.Code, rec.Body.String())
	}
	// 覆盖生效且优先级最高（SKILL.md 里是非法值）。
	w = httptest.NewRecorder()
	srv.fsListSkills(w, httptest.NewRequest("GET", "/api/skills", nil))
	list.Skills = nil
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Skills {
		if s.Name == skill {
			if s.Category != "web" || s.CategorySource != "page" {
				t.Fatalf("页面覆盖未生效: %+v", s)
			}
		}
	}
	// 清除覆盖：SKILL.md 仍是非法值 → 回落为判定为空 + invalid 上报。
	if rec := put(""); rec.Code != 200 {
		t.Fatalf("清除分类 status=%d body=%s", rec.Code, rec.Body.String())
	}
	w = httptest.NewRecorder()
	srv.fsListSkills(w, httptest.NewRequest("GET", "/api/skills", nil))
	list.Skills = nil
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Skills {
		if s.Name == skill {
			if s.Category != "" || s.CategorySource != "" || s.CategoryInvalid != "not-a-real-category" {
				t.Fatalf("清除后状态不对: %+v", s)
			}
		}
	}
}

// TestSkillCategoryInferenceBackfillPersists checks the startup backfill writes
// source=inferred rows for skills whose SKILL.md has no valid category.
func TestSkillCategoryInferenceBackfillPersists(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	// LIFO：先注册 Close，最后注册删除——保证删行时连接池还活着。
	t.Cleanup(func() { _ = m.Close() })

	skill := "zz-skillcat-test"
	root := t.TempDir()
	dir := filepath.Join(root, skill)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"),
		[]byte("---\nname: "+skill+"\ndescription: kerberos 域渗透与票据利用\n---\n正文\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.pg.DeleteSkillCategory(skill) })

	srv := &Server{skillDir: root, m: m}
	srv.backfillSkillCategories()

	cats, err := m.pg.SkillCategories()
	if err != nil {
		t.Fatal(err)
	}
	got := cats[skill]
	if got.Category != "ad-internal" || got.Source != "inferred" {
		t.Fatalf("回填分类=%+v, want ad-internal/inferred（%d 条已存分类）", got, len(cats))
	}

	// 二次运行幂等，且不覆盖页面确认值。
	if err := m.pg.SaveSkillCategory(skill, "crypto", "page"); err != nil {
		t.Fatal(err)
	}
	srv.backfillSkillCategories()
	if cats, _ = m.pg.SkillCategories(); cats[skill].Category != "crypto" || cats[skill].Source != "page" {
		t.Fatalf("回填覆盖了页面值: %+v", cats[skill])
	}

	// 汇总列表接口也应体现该分类。
	w := httptest.NewRecorder()
	srv.fsListSkills(w, httptest.NewRequest("GET", "/api/skills", nil))
	var list struct {
		Skills []struct {
			Name           string `json:"name"`
			Category       string `json:"category"`
			CategorySource string `json:"category_source"`
		} `json:"skills"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Skills {
		if s.Name == skill && (s.Category != "crypto" || s.CategorySource != "page") {
			t.Fatalf("列表里的分类=%+v", s)
		}
	}
}
