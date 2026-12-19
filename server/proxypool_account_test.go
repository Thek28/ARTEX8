package server

import (
	"regexp"
	"testing"

	"github.com/Autumn-27/artex/db"
)

// 前端 handleSaveGateway 会把「完整用户名」同时当 username 和 account 传给后端
// （见 proxy-pool 页面：const account = gwAccount.trim() || gwUser.trim()）。
// 如果后端直接拿它当 account 拼 base，会拼成
//   acct123-region-Rand-sid-abc12345-t-5-region-Rand-sid-xxxx-t-15
// 服务商拒认证，节点全部 Timeout 且界面看不出原因。这个测试锁住洗净行为。
func TestNormalizeAccount(t *testing.T) {
	cases := []struct{ in, want string }{
		{"acct123-region-Rand-sid-abc12345-t-5", "acct123"},
		{"acct123-region-US", "acct123"},
		{"acct123-region-rand-sid-abc-t-5", "acct123"},
		{"acct-sid-abc-t-15", "acct"},
		{"acct-sid-abc-t-15-region-JP", "acct"},
		{"acct123", "acct123"},
		{"  acct123  ", "acct123"},
		{"", ""},
	}
	for _, c := range cases {
		if got := normalizeAccount(c.in); got != c.want {
			t.Errorf("normalizeAccount(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// 验证生成的节点用户名是「账号-region-XX-sid-xxxx-t-N」这种规范形态，
// 不含重复的 region/sid 段。
func TestBuildGatewayNodesUsernameClean(t *testing.T) {
	full := "acct123-region-Rand-sid-abc12345-t-5"
	g := &db.GatewayConfig{
		Host: "gw.example.com", Port: 3010,
		Username: full,
		Account:  full, // 前端就是这么传的
		Password: "secret",
		Region:   "Rand", SessionType: "sticky", NodeCount: 2, Duration: 15, Scheme: "http",
	}
	nodes := buildGatewayNodes(g)
	if len(nodes) != 2 {
		t.Fatalf("节点数 = %d, want 2", len(nodes))
	}
	want := regexp.MustCompile(`^acct123-region-Rand-sid-[0-9a-f]{8}-t-15$`)
	for _, n := range nodes {
		u, _ := n.Raw["username"].(string)
		if !want.MatchString(u) {
			t.Errorf("节点用户名不规范: %q（应形如 acct123-region-Rand-sid-xxxxxxxx-t-15）", u)
		}
		if pw, _ := n.Raw["password"].(string); pw != "secret" {
			t.Errorf("密码 = %q, want secret", pw)
		}
		if srv, _ := n.Raw["server"].(string); srv != "gw.example.com" {
			t.Errorf("server = %q, want gw.example.com", srv)
		}
	}
	// 两个节点的 sid 必须不同，否则拿到同一个出口 IP
	u0, _ := nodes[0].Raw["username"].(string)
	u1, _ := nodes[1].Raw["username"].(string)
	if u0 == u1 {
		t.Errorf("两个节点 sid 相同: %q", u0)
	}
}

// rotating 模式用户名不带 sid，且只生成一个节点。
func TestBuildGatewayNodesRotating(t *testing.T) {
	g := &db.GatewayConfig{
		Host: "gw.example.com", Port: 8080,
		Account: "acct1", Password: "pw", Region: "US",
		SessionType: "rotating", NodeCount: 50, Duration: 15, Scheme: "socks5",
	}
	nodes := buildGatewayNodes(g)
	if len(nodes) != 1 {
		t.Fatalf("rotating 节点数 = %d, want 1", len(nodes))
	}
	if u, _ := nodes[0].Raw["username"].(string); u != "acct1-region-US" {
		t.Errorf("rotating 用户名 = %q, want acct1-region-US", u)
	}
	if typ, _ := nodes[0].Raw["type"].(string); typ != "socks5" {
		t.Errorf("节点类型 = %q, want socks5", typ)
	}
}
