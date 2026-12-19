package server

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Autumn-27/artex/db"
)

// TestSkillCategoryEffectivePinsPrecedence locks the three-layer resolution:
// page sidecar > valid SKILL.md field > inferred sidecar; invalid SKILL.md values
// surface as `invalid` while the inferred fallback still applies.
func TestSkillCategoryEffectivePinsPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		sideCategory, sideSource, mdCat string
		wantCat, wantSrc, wantInvalid   string
	}{
		{name: "page wins over skillmd", sideCategory: "web", sideSource: "page", mdCat: "reverse", wantCat: "web", wantSrc: "page"},
		{name: "skillmd used when no sidecar", mdCat: "reverse", wantCat: "reverse", wantSrc: "skillmd"},
		{name: "skillmd beats inferred", sideCategory: "web", sideSource: "inferred", mdCat: "reverse", wantCat: "reverse", wantSrc: "skillmd"},
		{name: "invalid skillmd falls to inferred and is reported", sideCategory: "web", sideSource: "inferred", mdCat: "bogus", wantCat: "web", wantSrc: "inferred", wantInvalid: "bogus"},
		{name: "invalid skillmd alone", mdCat: "bogus", wantInvalid: "bogus"},
		{name: "inferred alone", sideCategory: "web", sideSource: "inferred", wantCat: "web", wantSrc: "inferred"},
		{name: "cleared page falls through to skillmd", sideSource: "page", mdCat: "crypto", wantCat: "crypto", wantSrc: "skillmd"},
		{name: "nothing at all", wantCat: "", wantSrc: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cat, src, invalid := skillCategoryEffective(tc.sideCategory, tc.sideSource, tc.mdCat)
			if cat != tc.wantCat || src != tc.wantSrc || invalid != tc.wantInvalid {
				t.Fatalf("effective(%q,%q,%q) = (%q,%q,%q), want (%q,%q,%q)",
					tc.sideCategory, tc.sideSource, tc.mdCat, cat, src, invalid, tc.wantCat, tc.wantSrc, tc.wantInvalid)
			}
		})
	}
}

// TestInferSkillCategoryKeywordScoring checks the conservative inference: a name
// hit weighs 2 and a description hit 1, unclassifiable skills stay empty.
func TestInferSkillCategoryKeywordScoring(t *testing.T) {
	for _, tc := range []struct {
		name, desc, want string
	}{
		{name: "xss-cross-site-scripting", want: "web"},
		{name: "active-directory-acl-abuse", want: "ad-internal"},
		{name: "kerberos-attacks", want: "ad-internal"},
		{name: "kernel-exploitation", want: "pwn"},
		{name: "rsa-attack-techniques", want: "crypto"},
		{name: "webshell-toolkit", want: "webshell-c2"},
		{name: "browser-automation", want: "tooling"},
		{name: "short-drama-write", desc: "写剧本", want: ""},
		{name: "nothing-relevant", desc: "a perfectly neutral description", want: ""},
		{name: "neutral-name", desc: "演示反序列化利用链", want: "web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := inferSkillCategory(tc.name, tc.desc); got != tc.want {
				t.Fatalf("inferSkillCategory(%q,%q)=%q, want %q", tc.name, tc.desc, got, tc.want)
			}
		})
	}
}

// TestSkillFrontmatterMapParsing covers the loose YAML reader (quotes stripped,
// only the frontmatter block considered).
func TestSkillFrontmatterMapParsing(t *testing.T) {
	md := []byte("---\nname: demo\ncategory: \"web\"\ndescription: 'x'\n---\ncategory: body-value\n")
	if got := skillCategoryFromFrontmatter(md); got != "web" {
		t.Fatalf("category=%q, want web (quotes stripped, body ignored)", got)
	}
	m := skillFrontmatterMap(md)
	if m["name"] != "demo" || m["description"] != "x" {
		t.Fatalf("frontmatter map = %v", m)
	}
	if got := skillCategoryFromFrontmatter([]byte("# no frontmatter\ncategory: web\n")); got != "" {
		t.Fatalf("body category must not be picked up, got %q", got)
	}
}

// TestEscapeLikePG makes sure every LIKE metacharacter is neutralised.
func TestEscapeLikePG(t *testing.T) {
	if got := escapeLikePG(`a\b%c_d`); got != `a\\b\%c\_d` {
		t.Fatalf("escapeLikePG=%q", got)
	}
	if got := escapeLikePG("fastjson"); got != "fastjson" {
		t.Fatalf("plain text must pass through, got %q", got)
	}
}

// TestSnippetMatchesEscapesThenMarks is the XSS-safety + highlight contract:
// content HTML is escaped first, only the matched run is wrapped in <mark>.
func TestSnippetMatchesEscapesThenMarks(t *testing.T) {
	content := "line one\nprint('hello')\n<div>danger</div> tail\n"
	hits := snippetMatches(content, "hello", 3)
	if len(hits) != 1 {
		t.Fatalf("want 1 hit, got %d", len(hits))
	}
	if hits[0].line != 2 {
		t.Fatalf("line=%d, want 2", hits[0].line)
	}
	if !strings.Contains(hits[0].snippet, "<mark>hello</mark>") {
		t.Fatalf("snippet missing mark: %q", hits[0].snippet)
	}
	if strings.Contains(hits[0].snippet, "\n") {
		t.Fatalf("snippet must be clamped to one line: %q", hits[0].snippet)
	}

	hits = snippetMatches(content, "div", 3)
	if len(hits) != 2 {
		t.Fatalf("want 2 occurrences of div, got %d", len(hits))
	}
	for _, h := range hits {
		if strings.Contains(h.snippet, "<div>") || strings.Contains(h.snippet, "</div>") {
			t.Fatalf("raw HTML leaked through snippet: %q", h.snippet)
		}
		if !strings.Contains(h.snippet, "&lt;") {
			t.Fatalf("escaped markup expected in snippet: %q", h.snippet)
		}
	}

	// case-insensitive match, marking uses the original casing
	hits = snippetMatches("Hello World", "hello", 3)
	if len(hits) != 1 || !strings.Contains(hits[0].snippet, "<mark>Hello</mark>") {
		t.Fatalf("case-insensitive mark failed: %+v", hits)
	}
}

// TestSnippetMatchesRespectsMaxAndUTF8 ensures the cap holds and the 80-rune
// window never splits a multi-byte character.
func TestSnippetMatchesRespectsMaxAndUTF8(t *testing.T) {
	content := strings.Repeat("填充内容", 60) + "MARK" + strings.Repeat("填充内容", 60)
	hits := snippetMatches(content, "mark", 3)
	if len(hits) != 1 {
		t.Fatalf("want 1 hit, got %d", len(hits))
	}
	if !utf8.ValidString(hits[0].snippet) {
		t.Fatalf("snippet is not valid UTF-8: %q", hits[0].snippet)
	}
	if !strings.Contains(hits[0].snippet, "<mark>MARK</mark>") {
		t.Fatalf("mark missing: %q", hits[0].snippet)
	}
	if !strings.HasPrefix(hits[0].snippet, "…") || !strings.HasSuffix(hits[0].snippet, "…") {
		t.Fatalf("truncation ellipses expected on both sides: %q", hits[0].snippet)
	}

	multi := snippetMatches("X X X X X", "x", 3)
	if len(multi) != 3 {
		t.Fatalf("max cap not applied: got %d", len(multi))
	}
}

// TestSkillCategoriesEnumShape guards against accidental enum drift (the frontend
// dropdown and the sidecar validation both trust this list).
func TestSkillCategoriesEnumShape(t *testing.T) {
	if len(skillCategories) != 13 {
		t.Fatalf("enum size = %d, want 13", len(skillCategories))
	}
	seen := map[string]bool{}
	for _, c := range skillCategories {
		if c.Code == "" || c.Label == "" {
			t.Fatalf("empty code/label in %+v", c)
		}
		if c.Code == "other" {
			t.Fatal(`"other" must stay outside the enum`)
		}
		if seen[c.Code] {
			t.Fatalf("duplicate code %q", c.Code)
		}
		seen[c.Code] = true
		if len(skillCategoryKeywords[c.Code]) == 0 {
			t.Fatalf("category %q has no inference keywords", c.Code)
		}
	}
	if validSkillCategory("other") || validSkillCategory("") {
		t.Fatal("invalid codes must be rejected")
	}
}

// TestDeriveKBCategory covers the finding→knowledge-base category mapping: a
// valid explicit vulnclass wins; otherwise the text is guessed and "other"
// yields "" (which makes the backfill refuse the entry).
func TestDeriveKBCategory(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		vulnClass, fname, summary, want string
	}{
		{name: "explicit valid class wins", vulnClass: "sqli", fname: "反序列化", want: "sqli"},
		{name: "explicit other falls to guess", vulnClass: "other", fname: "Shiro 反序列化利用", want: "deserialization"},
		{name: "empty class guessed from text", fname: "文件上传 getshell", want: "file-upload"},
		{name: "unguessable yields empty", fname: "莫名其妙的问题", summary: "无", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &db.DBFinding{VulnClass: tc.vulnClass, Name: tc.fname, Summary: tc.summary}
			if got := deriveKBCategory(f); got != tc.want {
				t.Fatalf("deriveKBCategory(%q,%q,%q)=%q, want %q", tc.vulnClass, tc.fname, tc.summary, got, tc.want)
			}
		})
	}
}
