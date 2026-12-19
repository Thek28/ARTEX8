package server

// 网关型代理池的节点生成测试。
//
// 重点验证三件事：
//   1. 同一网关 + 不同 sid 生成的节点，mihomo 能当独立代理用（字段齐全）
//   2. 用户直接贴控制台给的完整用户名（带 sid/t）时，不会叠加成畸形值
//   3. 容错：scheme 前缀、host:port 合在一起、节点数越界等都能纠正

import (
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestBuildGatewayNodes_Basic(t *testing.T) {
	g := &db.GatewayConfig{
		Host: "us2.cliproxy.io", Port: 3010,
		Username: "acct123-region-US", Password: "secret",
		Duration: 15, NodeCount: 5, Scheme: "http",
	}
	if err := normalizeGateway(g); err != nil {
		t.Fatalf("normalize 失败: %v", err)
	}
	nodes := buildGatewayNodes(g)
	if len(nodes) != 5 {
		t.Fatalf("节点数 = %d, want 5", len(nodes))
	}

	seenSID := map[string]bool{}
	for i, n := range nodes {
		if n.Type != "http" {
			t.Errorf("[%d] type = %q, want http", i, n.Type)
		}
		if n.Server != "us2.cliproxy.io" || n.Port != 3010 {
			t.Errorf("[%d] server = %s:%d", i, n.Server, n.Port)
		}
		user, _ := n.Raw["username"].(string)
		if !strings.Contains(user, "-sid-") || !strings.Contains(user, "-t-15") {
			t.Errorf("[%d] username 缺 sid/t 参数: %q", i, user)
		}
		if !strings.HasPrefix(user, "acct123-region-US-") {
			t.Errorf("[%d] username 前缀不对: %q", i, user)
		}
		if n.Raw["password"] != "secret" {
			t.Errorf("[%d] password 丢失", i)
		}
		// 每个节点的 sid 必须不同，否则两条节点是同一个出口 IP
		sid := user[strings.Index(user, "-sid-")+5:]
		sid = sid[:strings.Index(sid, "-")]
		if seenSID[sid] {
			t.Errorf("[%d] sid 重复: %s", i, sid)
		}
		seenSID[sid] = true
	}
	if len(seenSID) != 5 {
		t.Fatalf("唯一 sid 数 = %d, want 5", len(seenSID))
	}
}

func TestStripSessionParams(t *testing.T) {
	cases := []struct{ in, want string }{
		// 控制台给的完整用户名：应把 sid 和 t 都去掉
		{"acct123-region-Rand-sid-4ihKNwm7-t-5", "acct123-region-Rand"},
		{"acct123-region-US", "acct123-region-US"},
		{"acct123-region-US-t-15", "acct123-region-US"},
		{"acct123-region-US-sid-abc", "acct123-region-US"},
		// 带地区的多段（region-US_DE_SG）不能被误伤
		{"acct123-region-US_DE_SG-t-30", "acct123-region-US_DE_SG"},
	}
	for _, c := range cases {
		got := stripSessionParams(c.in)
		if got != c.want {
			t.Errorf("stripSessionParams(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestNormalizeGateway_Tolerances(t *testing.T) {
	cases := []struct {
		name  string
		in    db.GatewayConfig
		wantF func(*db.GatewayConfig) error // 额外断言
	}{
		{
			name: "带 scheme 前缀",
			in:   db.GatewayConfig{Host: "http://us2.cliproxy.io", Port: 3010, Username: "u", Password: "p"},
			wantF: func(g *db.GatewayConfig) error {
				if g.Host != "us2.cliproxy.io" {
					t.Errorf("host = %q", g.Host)
				}
				return nil
			},
		},
		{
			name: "host 里带端口",
			in:   db.GatewayConfig{Host: "us2.cliproxy.io:3010", Username: "u", Password: "p"},
			wantF: func(g *db.GatewayConfig) error {
				if g.Host != "us2.cliproxy.io" || g.Port != 3010 {
					t.Errorf("host=%q port=%d", g.Host, g.Port)
				}
				return nil
			},
		},
		{
			name: "默认值补齐",
			in:   db.GatewayConfig{Host: "h", Port: 1, Username: "u", Password: "p"},
			wantF: func(g *db.GatewayConfig) error {
				if g.Scheme != "http" {
					t.Errorf("scheme = %q, want http", g.Scheme)
				}
				if g.NodeCount != gatewayDefaultNodes {
					t.Errorf("nodeCount = %d", g.NodeCount)
				}
				if g.Duration != gatewayDefaultDuration {
					t.Errorf("duration = %d", g.Duration)
				}
				return nil
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g := c.in
			if err := normalizeGateway(&g); err != nil {
				t.Fatalf("normalize 失败: %v", err)
			}
			c.wantF(&g)
		})
	}
}

func TestNormalizeGateway_Rejects(t *testing.T) {
	bad := []db.GatewayConfig{
		{Host: "", Port: 3010, Username: "u", Password: "p"}, // 缺 host
		{Host: "h", Port: 0, Username: "u", Password: "p"},   // 缺 port
		{Host: "h", Port: 3010, Username: "", Password: "p"}, // 缺 user
		{Host: "h", Port: 3010, Username: "u", Password: ""}, // 缺 password
		{Host: "h", Port: 3010, Username: "u", Password: "p", Scheme: "ftp"},
		{Host: "h", Port: 3010, Username: "u", Password: "p", NodeCount: 999},
	}
	for i, c := range bad {
		g := c
		if err := normalizeGateway(&g); err == nil {
			t.Errorf("[%d] 应该拒绝: %+v", i, c)
		}
	}
}

func TestGatewayNodes_JSONRoundTrip(t *testing.T) {
	// 生成的 Raw 必须能序列化进 mihomo config.yaml
	g := &db.GatewayConfig{
		Host: "us2.cliproxy.io", Port: 3010,
		Username: "acct123-region-US", Password: "pw",
		Duration: 15, NodeCount: 2, Scheme: "http",
	}
	_ = normalizeGateway(g)
	for _, n := range buildGatewayNodes(g) {
		if n.Raw == nil {
			t.Fatal("Raw 为空")
		}
		if n.Raw["type"] != "http" {
			t.Errorf("Raw.type = %v", n.Raw["type"])
		}
	}
}

func TestGatewayConfig_InMihomoConfig(t *testing.T) {
	// buildMihomoConfig 要把网关节点原样塞进 proxies
	g := &db.GatewayConfig{
		Host: "us2.cliproxy.io", Port: 3010,
		Username: "acct123-region-US", Password: "pw",
		Duration: 15, NodeCount: 3, Scheme: "http",
	}
	_ = normalizeGateway(g)
	p := &db.ProxyPool{Kind: db.PoolKindGateway, Gateway: g, Nodes: buildGatewayNodes(g)}
	cfg := buildMihomoConfig(p)

	proxies, _ := cfg["proxies"].([]any)
	if len(proxies) != 3 {
		t.Fatalf("proxies = %d, want 3", len(proxies))
	}
	first, _ := proxies[0].(map[string]any)
	if first["type"] != "http" || first["username"] == nil || first["password"] == nil {
		t.Errorf("节点字段不全: %v", first)
	}
	// 只有网关一种来源时生成：来源子组（ARTEX-GATEWAY）+ 顶层组（ARTEX-POOL）
	// + 每任务通道组（TASK-001..TASK-128）。
	//
	// 通道组是后加的（见 taskchan.go）：通道组成员必须是具体节点、类型必须是
	// select（只有 select 支持 PUT），这些由 TestTaskChanConfigGeneration 覆盖，
	// 这里只确认数量对得上、ARTEX-* 两个组的相对位置没变。
	groups, _ := cfg["proxy-groups"].([]any)
	want := 2 + taskChanCount
	if len(groups) != want {
		t.Fatalf("proxy-groups = %d, want %d（来源子组 + 顶层组 + %d 个通道组）",
			len(groups), want, taskChanCount)
	}
	sub, _ := groups[0].(map[string]any)
	if sub["name"] != "ARTEX-GATEWAY" {
		t.Errorf("子组名 = %v", sub["name"])
	}
	// 顶层组在通道组之前（groups[1]），不是最后一个 —— 通道组排在它后面。
	grp, _ := groups[1].(map[string]any)
	if grp["name"] != db.ProxyPoolGroupTag {
		t.Errorf("顶层组名 = %v", grp["name"])
	}
	// 顶层必须排在最后，rules 里 MATCH 指向它
	rules, _ := cfg["rules"].([]any)
	if len(rules) == 0 || !strings.Contains(rules[0].(string), db.ProxyPoolGroupTag) {
		t.Errorf("rules 未指向顶层组: %v", rules)
	}
}
