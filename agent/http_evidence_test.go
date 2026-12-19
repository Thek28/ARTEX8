package agent

import "testing"

// looksLikeHTTPEvidence：只有真正的 HTTP 请求/响应痕迹才算，避免误伤非 HTTP 漏洞。
func TestLooksLikeHTTPEvidence(t *testing.T) {
	yes := []string{
		`curl -s -k --noproxy "*" "https://x/Admin/Index/login"`,
		"GET /admin/users HTTP/1.1\nHost: x",
		"POST /login\nContent-Type: application/x-www-form-urlencoded",
		"→ HTTP/1.1 200 OK\nServer: nginx",
		"直接访问 https://45.151.135.166/App/Conf/config.php/ 返回 200",
	}
	for _, s := range yes {
		if !looksLikeHTTPEvidence(s) {
			t.Errorf("应判定为 HTTP 痕迹: %q", s)
		}
	}
	no := []string{
		"",
		"短",
		"TCP 反连 10.0.0.5:4444 成功",
		"目标未开放 HTTP 服务",
		"通过 MySQL UDF 提权",
	}
	for _, s := range no {
		if looksLikeHTTPEvidence(s) {
			t.Errorf("不该判定为 HTTP 痕迹: %q", s)
		}
	}
}
