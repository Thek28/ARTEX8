package server

import "testing"

// parseStaticLines 的三种写法都要能吃：服务商给的 URL、手抄的竖线格式、
// 以及带注释/空行的混合清单。这是用户第一次接触这个功能时唯一的输入口，
// 解析错了他只会看到"没解析出任何可用代理"，无从排查。
func TestParseStaticLines(t *testing.T) {
	in := `# 剪贴板里直接粘过来
socks5://user:pass@203.0.113.10:443
http://u2:p2@1.2.3.4:8080

5.6.7.8:3128|u3|p3
bad-line-without-pipe
`
	nodes, errs := parseStaticLines(in, "http")

	if len(nodes) != 3 {
		t.Fatalf("期望 3 个节点，实际 %d：%+v", len(nodes), nodes)
	}
	if len(errs) != 1 {
		t.Fatalf("期望 1 条错误，实际 %d：%v", len(errs), errs)
	}
	if nodes[0].Type != "socks5" || nodes[0].Server != "203.0.113.10" || nodes[0].Port != 443 {
		t.Errorf("第 1 条解析错：%+v", nodes[0])
	}
	if nodes[0].Raw["username"] != "user" || nodes[0].Raw["password"] != "pass" {
		t.Errorf("第 1 条账密丢失：%+v", nodes[0].Raw)
	}
	if nodes[2].Type != "http" || nodes[2].Server != "5.6.7.8" || nodes[2].Port != 3128 {
		t.Errorf("第 3 条（竖线格式）解析错：%+v", nodes[2])
	}
	if nodes[2].Raw["username"] != "u3" {
		t.Errorf("第 3 条账密丢失：%+v", nodes[2].Raw)
	}
}

// 全空/全注释时不应该 panic，且返回 0 节点。
func TestParseStaticLinesEmpty(t *testing.T) {
	for _, in := range []string{"", "\n\n", "# only comments\n# more\n"} {
		nodes, errs := parseStaticLines(in, "http")
		if len(nodes) != 0 || len(errs) != 0 {
			t.Errorf("%q 应该解析出 0 节点 0 错误，实际 %d/%d", in, len(nodes), len(errs))
		}
	}
}
