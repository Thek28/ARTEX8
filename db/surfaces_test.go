package db

import "testing"

func TestSurfaceKeyRules(t *testing.T) {
	cases := map[string]string{
		"waf-bypass":                    "request",
		"auth-bypass":                   "auth",
		"weak-password":                 "auth",
		"unauthorized":                  "authz",
		"unauthorized-access / info-leak": "authz",
		"info-leak":                     "infra",
		"file-upload":                   "file",
		"ssrf":                          "request",
		"xss":                           "client",
		"sql-injection":                 "injection",
		"mystery-class":                 "other",
	}
	for vc, want := range cases {
		if got := SurfaceKey(vc); got != want {
			t.Errorf("SurfaceKey(%q) = %q, want %q", vc, got, want)
		}
	}
}

func TestSurfaceCountsOverride(t *testing.T) {
	counts := map[string]int{"mystery-class": 2, "ssrf": 1}
	withOverride := surfaceCounts(counts, map[string]string{"mystery-class": "logic"})
	var logic, request int
	for _, item := range withOverride {
		switch item.Key {
		case "logic":
			logic = item.Count
		case "request":
			request = item.Count
		}
	}
	if logic != 2 || request != 1 {
		t.Fatalf("override counts: logic=%d request=%d", logic, request)
	}
	without := surfaceCounts(counts, nil)
	var other int
	for _, item := range without {
		if item.Key == "other" {
			other = item.Count
		}
	}
	if other != 2 {
		t.Fatalf("without override other=%d, want 2", other)
	}
}
