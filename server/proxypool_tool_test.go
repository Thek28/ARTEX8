package server

import "testing"

func TestProxyPoolToolSchema(t *testing.T) {
	var s *Server
	tool := s.proxyPoolControlTool()
	if tool.Name() != "proxy_pool_control" {
		t.Errorf("工具名 = %q", tool.Name())
	}
	if !tool.IsReadOnly([]byte(`{"action":"status"}`)) {
		t.Error("status 应为只读")
	}
	for _, a := range []string{"auto_on", "auto_off", "rotate", "pin", "unpin"} {
		if tool.IsReadOnly([]byte(`{"action":"` + a + `"}`)) {
			t.Errorf("%s 不该是只读", a)
		}
	}
	// 描述里必须写清使用时机，否则 agent 不知道该不该用
	desc := tool.Description()
	for _, kw := range []string{"auto_off", "登录态", "白名单", "auto_on"} {
		if !containsStr(desc, kw) {
			t.Errorf("描述缺少关键词 %q", kw)
		}
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}
