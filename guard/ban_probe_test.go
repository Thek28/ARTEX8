package guard

import "testing"

func TestDetectBanRealistic(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   bool
	}{
		{"典型 WAF 页", "HTTP/1.1 403 Forbidden\nServer: nginx", true},
		{"Cloudflare 拦截", "Attention Required! | Cloudflare", true},
		{"纯状态码（curl -w）", "403", true},          // ← 目前会漏
		{"纯状态码 429", "429", true},                 // ← 目前会漏
		{"纯状态码 503", "503", true},                 // ← 目前会漏
		{"带换行状态码", " 403 \n", true},             // ← 目前会漏
		{"正常 200", "200", false},
		{"正常页面", "<html><body>hello</body></html>", false},
		{"数字出现在别处", "/var/log/403.log", false},
	}
	for _, c := range cases {
		_, hit := detectBan(c.output)
		if hit != c.want {
			t.Errorf("%s: detectBan(%q) = %v, want %v", c.name, c.output, hit, c.want)
		}
	}
}
