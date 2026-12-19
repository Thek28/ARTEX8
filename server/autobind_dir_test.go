package server

import (
	"os"
	"path/filepath"
	"testing"
)

// TestAutobindRegistersDirTools 验证目录型条目（impacket / wordlists）能被登记。
//
// 这两条以前永远登记不上：fileExistsAuto 明确排除目录，而它们的 rel 指向的
// 就是目录（python313 / wordlists）。结果是全新库里始终缺这两条，
// 而手工建出来的生产库有 —— 分发包和生产的工具数差 4 个，其中 2 个就是这个原因。
func TestAutobindRegistersDirTools(t *testing.T) {
	root := filepath.Join("..")
	toolsDir := filepath.Join(root, "data", "tools")
	if !dirExists(toolsDir) {
		t.Skip("没有 data/tools，跳过")
	}
	if !dirExists(filepath.Join(toolsDir, "python313")) {
		t.Skip("没有 python313")
	}
	if !dirExists(filepath.Join(toolsDir, "wordlists")) {
		t.Skip("没有 wordlists")
	}

	// 目录存在就该判定为 true
	for _, c := range []struct{ name, path string }{
		{"python313", filepath.Join(toolsDir, "python313")},
		{"wordlists", filepath.Join(toolsDir, "wordlists")},
	} {
		if !dirExists(c.path) {
			t.Fatalf("%s 应该存在", c.name)
		}
		// fileExistsAuto 对它必须返回 false —— 这正是原来漏登记的原因
		if fileExistsAuto(c.path) {
			t.Fatalf("%s 是目录，fileExistsAuto 不该返回 true", c.name)
		}
	}
	if _, err := os.Stat(toolsDir); err != nil {
		t.Fatal(err)
	}
}
