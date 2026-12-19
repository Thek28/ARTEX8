package selfupdate

import "testing"

func TestParseProxy(t *testing.T) {
	ok := []string{
		"",
		"http://127.0.0.1:1080",
		"https://proxy.example.com:8443",
		"socks5://user:pass@10.0.0.1:1080",
		"socks5h://127.0.0.1:1080",
		"http://proxy.example.com", // 无端口合法
	}
	for _, raw := range ok {
		if _, err := ParseProxy(raw); err != nil {
			t.Errorf("%q 应该合法，却报错: %v", raw, err)
		}
	}

	bad := []string{
		"127.0.0.1:1080",         // 缺 scheme
		"ftp://127.0.0.1:1080",   // 协议不支持
		"http://:1080",           // 缺主机
		"http://127.0.0.1:0",     // 端口越界
		"http://127.0.0.1:70000", // 端口越界
		"http://127.0.0.1:1080/path", // 带路径
		"http://127.0.0.1:1080?x=1",  // 带查询
		"http://127.0.0.1:1080#frag", // 带片段
	}
	for _, raw := range bad {
		if _, err := ParseProxy(raw); err == nil {
			t.Errorf("%q 应该被拒绝，却通过了", raw)
		}
	}
}
