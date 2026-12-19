package server

import "testing"

func TestParseSurfaceMapping(t *testing.T) {
	text := "```json\n{\"waf-bypass\":\"request\",\"weird\":\"logic\",\"bad\":\"nope\"}\n```"
	got := parseSurfaceMapping(text, []string{"waf-bypass", "bad"})
	if got["waf-bypass"] != "request" {
		t.Fatalf("waf-bypass = %q", got["waf-bypass"])
	}
	if _, ok := got["weird"]; ok {
		t.Fatal("mapping must ignore classes not in the input list")
	}
	if _, ok := got["bad"]; ok {
		t.Fatal("mapping must ignore invalid surface keys")
	}
}
