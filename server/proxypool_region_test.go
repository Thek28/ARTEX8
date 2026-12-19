package server

import (
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func TestGatewayRegionAndSession(t *testing.T) {
	// A) 账号 + 地区 → 拼成 acct-region-XX-sid-xxx-t-N
	g := &db.GatewayConfig{
		Host: "h", Port: 1, Account: "acct123", Region: "US",
		Password: "p", Duration: 15, NodeCount: 3, Scheme: "http",
	}
	if err := normalizeGateway(g); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	nodes := buildGatewayNodes(g)
	if len(nodes) != 3 {
		t.Fatalf("sticky 节点数 = %d, want 3", len(nodes))
	}
	u, _ := nodes[0].Raw["username"].(string)
	if !strings.HasPrefix(u, "acct123-region-US-sid-") || !strings.HasSuffix(u, "-t-15") {
		t.Errorf("用户名格式不对: %q", u)
	}

	// B) 轮换模式 → 只 1 个节点，且不带 sid
	g2 := &db.GatewayConfig{
		Host: "h", Port: 1, Account: "acct123", Region: "Rand",
		Password: "p", Duration: 15, NodeCount: 10, Scheme: "http",
		SessionType: "rotating",
	}
	if err := normalizeGateway(g2); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	n2 := buildGatewayNodes(g2)
	if len(n2) != 1 {
		t.Fatalf("rotating 节点数 = %d, want 1", len(n2))
	}
	u2, _ := n2[0].Raw["username"].(string)
	if u2 != "acct123-region-Rand" {
		t.Errorf("rotating 用户名 = %q, want acct123-region-Rand", u2)
	}

	// C) 直接填完整用户名 → 解析出账号和地区
	g3 := &db.GatewayConfig{
		Host: "h", Port: 1, Password: "p",
		Username: "acct123-region-JP-sid-old123-t-5",
		Duration: 15, NodeCount: 2, Scheme: "http",
	}
	if err := normalizeGateway(g3); err != nil {
		t.Fatalf("normalize: %v", err)
	}
	if g3.Account != "acct123" || g3.Region != "JP" {
		t.Errorf("解析结果 account=%q region=%q", g3.Account, g3.Region)
	}
	u3, _ := buildGatewayNodes(g3)[0].Raw["username"].(string)
	if strings.Contains(u3, "old123") {
		t.Errorf("旧 sid 没被替换: %q", u3)
	}
	if !strings.HasPrefix(u3, "acct123-region-JP-sid-") {
		t.Errorf("用户名 = %q", u3)
	}
}
