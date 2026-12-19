package server

import (
	"testing"

	"github.com/Autumn-27/artex/db"
)

// 回归：startMihomoWithFallback 造临时对象时必须带上 Kind/Gateway，
// 否则 enable 路径会丢掉 dialer-proxy（前置代理）。
func TestFallbackKeepsGatewayConfig(t *testing.T) {
	g := &db.GatewayConfig{
		Host: "h", Port: 1, Username: "u", Password: "p",
		Duration: 15, NodeCount: 2, Scheme: "http",
		Upstream: "http://127.0.0.1:7892",
	}
	_ = normalizeGateway(g)
	p := &db.ProxyPool{Kind: db.PoolKindGateway, Gateway: g, Nodes: buildGatewayNodes(g)}

	// 复刻 fallback 里的 tmp 构造
	tmp := &db.ProxyPool{
		Kind: p.Kind, Gateway: p.Gateway,
		SubscriptionURL: p.SubscriptionURL, Nodes: p.Nodes,
		ActiveName: p.ActiveName, AutoSwitch: p.AutoSwitch,
	}
	cfg := buildMihomoConfig(tmp)
	proxies, _ := cfg["proxies"].([]any)
	found := false
	for _, pr := range proxies {
		if m, ok := pr.(map[string]any); ok && m["name"] == upstreamNodeName {
			found = true
		}
	}
	if !found {
		t.Fatal("config 里没有前置节点 —— tmp 又漏字段了")
	}
	for _, pr := range proxies {
		m, _ := pr.(map[string]any)
		if m == nil || m["name"] == upstreamNodeName {
			continue
		}
		if m["dialer-proxy"] != upstreamNodeName {
			t.Errorf("节点 %v 缺 dialer-proxy", m["name"])
		}
	}
}
