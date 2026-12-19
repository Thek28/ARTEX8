package server

import "testing"

func TestAutoTitleIsUsable(t *testing.T) {
	for _, b := range []string{"", "   ", "无法生成标题", "抱歉，我不能", "I cannot do that", "Sorry"} {
		if autoTitleIsUsable(b) {
			t.Errorf("%q 应该被判为不可用", b)
		}
	}
	for _, g := range []string{"后台越权测试", "SQL 注入验证"} {
		if !autoTitleIsUsable(g) {
			t.Errorf("%q 应该可用", g)
		}
	}
}
