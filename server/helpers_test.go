package server

import (
	"os"
	"strings"
	"testing"
)

func mustReadFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Skipf("读不到 %s: %v", name, err)
	}
	return string(b)
}

func indexOf(s, sub string) int {
	return strings.Index(s, sub)
}
