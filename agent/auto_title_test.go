package agent

import "testing"

func TestCleanAutoTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{`"后台越权测试"`, "后台越权测试"},
		{`标题：后台越权测试`, "后台越权测试"},
		{"标题:后台越权测试", "后台越权测试"},
		{`“后台越权测试”`, "后台越权测试"},
		{`「后台越权测试」`, "后台越权测试"},
		{`后台越权测试
说明文字`, "后台越权测试"},
		{"  多余   空格\t和制表  ", "多余 空格 和制表"},
		{`"'嵌套'"`, "嵌套"},
	}
	for _, c := range cases {
		if got := cleanAutoTitle(c.in); got != c.want {
			t.Errorf("cleanAutoTitle(%q) = %q，期望 %q", c.in, got, c.want)
		}
	}
	// 超长截断到 40 rune
	long := ""
	for i := 0; i < 60; i++ { long += "字" }
	if n := len([]rune(cleanAutoTitle(long))); n != autoTitleMaxRunes {
		t.Errorf("超长标题应截断到 %d rune，实际 %d", autoTitleMaxRunes, n)
	}
}
