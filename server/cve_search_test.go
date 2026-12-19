package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestCVESearchSystemTool(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cve.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE cve (id TEXT PRIMARY KEY, year INTEGER, vendor TEXT, products TEXT, published TEXT, desc TEXT, refs TEXT)`,
		`CREATE VIRTUAL TABLE cve_fts USING fts5(id, vendor, products, desc, content='cve', content_rowid='rowid', tokenize='unicode61 remove_diacritics 2')`,
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT)`,
		`INSERT INTO meta VALUES('last_sync_utc','2026-12-19T13:59:55Z')`,
		`INSERT INTO cve VALUES('CVE-2021-44228',2021,'Apache Software Foundation','Apache Log4j2','2021-12-10','JNDI features used in configuration do not protect against attacker controlled LDAP.','["https://logging.apache.org/log4j/2.x/security.html"]')`,
		`INSERT INTO cve VALUES('CVE-2024-3400',2024,'Palo Alto Networks','PAN-OS','2024-04-12','A command injection vulnerability in the GlobalProtect feature of PAN-OS.','[]')`,
		`INSERT INTO cve_fts(cve_fts) VALUES('rebuild')`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("setup %q: %v", q, err)
		}
	}
	_ = db.Close()

	t.Setenv("ARTEX_CVE_DB", path)
	s := &Server{}
	tool := s.cveSearchTool()
	call := func(in string) string {
		t.Helper()
		r, err := tool.Call(context.Background(), json.RawMessage(in), nil)
		if err != nil || r.IsError {
			t.Fatalf("call %s: err=%v result=%s", in, err, r.Flatten())
		}
		return r.Flatten()
	}

	out := call(`{"q":"CVE-2021-44228","limit":1}`)
	for _, want := range []string{"CVE-2021-44228", "语料总量: 2 条", "Apache Software Foundation", "最近同步: 2026-12-19T13:59:55Z"} {
		if !strings.Contains(out, want) {
			t.Fatalf("id lookup missing %q in:\n%s", want, out)
		}
	}
	out = call(`{"q":"log4j JNDI","limit":5}`)
	if !strings.Contains(out, "CVE-2021-44228") {
		t.Fatalf("fts multi-token lookup failed:\n%s", out)
	}
	out = call(`{"year":2024,"limit":5}`)
	if !strings.Contains(out, "CVE-2024-3400") || strings.Contains(out, "CVE-2021-44228") {
		t.Fatalf("year filter failed:\n%s", out)
	}
	out = call(`{"q":"zzzznotexist","limit":5}`)
	if !strings.Contains(out, "没有匹配的 CVE") {
		t.Fatalf("zero-hit message missing:\n%s", out)
	}
}
