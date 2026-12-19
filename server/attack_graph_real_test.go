package server

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/Autumn-27/artex/db"
)

// TestAttackGraphOnRealShape 用真实图的数据形状（intent 作为中心枢纽）验证推导。
//
// 这个测试不连数据库 —— 把 task 648 的真实边分布搬进来，确认：
//   yields        intent → fact/finding
//   derived_from  fact/finding → intent
// 两种方向都能把「同轮探索」的产出聚合起来，且 finding 不会成孤岛。
func TestAttackGraphOnRealShape(t *testing.T) {
	// 模拟真实分布：1 个 goal、若干 fact/finding、intent 居中
	var nodes []db.Node
	id := int64(1)
	add := func(kind string, payload map[string]any) int64 {
		n := mkNode(id, kind, payload)
		nodes = append(nodes, n)
		id++
		return n.ID
	}

	goal := add("goal", map[string]any{"goal": "拿到 webshell"})

	// 意图 1：侦察出端口和服务
	i1 := add("intent", map[string]any{"text": "扫端口"})
	svc := add("fact", map[string]any{"summary": "80/443 开放，Server: nginx"})
	tech := add("fact", map[string]any{"summary": "ThinkPHP 3.1.3 框架"})

	// 意图 2：发现上传接口
	i2 := add("intent", map[string]any{"text": "找上传点"})
	danger := add("fact", map[string]any{"summary": "上传接口 /Home/Index/upload 无鉴权"})

	// 意图 3：验证并报漏洞
	i3 := add("intent", map[string]any{"text": "验证上传"})
	vuln := add("finding", map[string]any{
		"name": "上传接口可写马拿 shell", "vulnclass": "file-upload", "severity": "medium",
	})

	var edges []db.Edge
	// yields：intent 产出
	edges = append(edges, mkEdge(i1, db.RelYields, svc), mkEdge(i1, db.RelYields, tech))
	edges = append(edges, mkEdge(i2, db.RelYields, danger))
	edges = append(edges, mkEdge(i3, db.RelYields, vuln))
	// derived_from：产出物指向它来自的那一轮
	edges = append(edges, mkEdge(svc, db.RelDerivedFrom, i1), mkEdge(tech, db.RelDerivedFrom, i1))
	edges = append(edges, mkEdge(danger, db.RelDerivedFrom, i2))
	edges = append(edges, mkEdge(vuln, db.RelDerivedFrom, i3))

	// finding 的资产归属来自 findings 表（探索节点 payload 里没有）
	g := BuildAttackGraphWithAssets(nodes, edges, map[int64][]int64{vuln: {7}})

	// 节点类型断言
	wantType := map[int64]string{
		goal: AttackGoal, svc: AttackService, tech: AttackInfo,
		danger: AttackDanger, vuln: AttackVuln,
	}
	for _, n := range g.Nodes {
		if w, ok := wantType[n.ID]; ok && n.AttackType != w {
			t.Errorf("节点 %d 类型=%q 期望 %q", n.ID, n.AttackType, w)
		}
	}
	// 严重度：file-upload 报 medium 应被抬到 high
	for _, n := range g.Nodes {
		if n.ID == vuln && n.Severity != "high" {
			t.Errorf("file-upload 报 medium 应纠偏为 high，实际 %q", n.Severity)
		}
		if n.ID == vuln && !n.IsRCE {
			t.Error("file-upload 应 IsRCE=true")
		}
	}

	// 同资产关联：给 svc 也挂上 asset 7，模拟"该端口所属机器的漏洞"
	for i := range nodes {
		if nodes[i].ID == svc {
			b, _ := json.Marshal(map[string]any{"summary": "80/443 开放，Server: nginx", "asset_ids": []int64{7}})
			nodes[i].Payload = b
		}
	}
	g = BuildAttackGraphWithAssets(nodes, edges, map[int64][]int64{vuln: {7}})

	// 边：finding 必须有入边（不成孤岛）
	inDeg := map[int64]int{}
	for _, e := range g.Edges {
		inDeg[e.Dst]++
	}
	if inDeg[vuln] == 0 {
		t.Errorf("finding(%d) 没有入边 —— 会成孤岛，推导逻辑有洞", vuln)
	}

	// 关键：同轮产出的 svc 和 tech 之间应有边（1→2 档位差）
	hasSvcTech := false
	for _, e := range g.Edges {
		if (e.Src == svc && e.Dst == tech) || (e.Src == tech && e.Dst == svc) {
			hasSvcTech = true
		}
	}
	if !hasSvcTech {
		t.Error("同一轮产出的 service 与 info 之间应有边")
	}

	res := g.PickAttackChain()
	if !res.Found {
		t.Fatalf("应找到攻击链，实际: %s（边数 %d）", res.Reason, len(g.Edges))
	}
	if res.Path[len(res.Path)-1] != vuln {
		t.Errorf("终点应是 finding(%d)，实际 %d（路径 %v）", vuln, res.Path[len(res.Path)-1], res.Path)
	}
	t.Logf("攻击链 %v，%d 跳，概率 %.3f，优先级 %d", res.Path, res.Hops, res.Likelihood, res.TerminalPriority)
}

// TestAttackGraphNeedSameIntentGroup 只有同轮产出才连边，跨轮靠资产关联。
func TestAttackGraphNeedSameIntentGroup(t *testing.T) {
	// 两轮互不相关的探索：各自只有一个产出 → 没有组内边
	nodes := []db.Node{
		mkNode(1, "intent", map[string]any{}),
		mkNode(2, "fact", map[string]any{"summary": "80 端口开放"}),
		mkNode(3, "intent", map[string]any{}),
		mkNode(4, "finding", map[string]any{"name": "RCE", "vulnclass": "rce", "severity": "critical"}),
	}
	edges := []db.Edge{
		mkEdge(1, db.RelYields, 2),
		mkEdge(3, db.RelYields, 4),
		mkEdge(2, db.RelDerivedFrom, 1),
		mkEdge(4, db.RelDerivedFrom, 3),
	}
	g := BuildAttackGraph(nodes, edges)
	// 没有共同 intent、没有 asset → 不该凭空连边
	if len(g.Edges) != 0 {
		t.Errorf("跨轮无关联时不该连边，实际 %d 条", len(g.Edges))
	}
	// 有 asset 关联时才连
	nodes[1].Payload, _ = json.Marshal(map[string]any{"summary": "80 端口开放", "asset_ids": []int64{7}})
	nodes[3].Payload, _ = json.Marshal(map[string]any{"name": "RCE", "vulnclass": "rce", "severity": "critical", "asset_ids": []int64{7}})
	g2 := BuildAttackGraph(nodes, edges)
	if len(g2.Edges) == 0 {
		t.Error("同资产应产生边")
	}
	res := g2.PickAttackChain()
	if !res.Found {
		t.Errorf("同资产关联后应能找到链：%s", res.Reason)
	}
}

// TestAttackPathEndpointShape 确认对外 JSON 字段名稳定（前端依赖）。
func TestAttackPathEndpointShape(t *testing.T) {
	if os.Getenv("ARTEX_PG_DSN") == "" {
		t.Skip("需要 ARTEX_PG_DSN 指向 *_test 库")
	}
	if testing.Short() {
		t.Skip("short")
	}
	// 这里只验证结构体可序列化，不依赖具体数据
	res := AttackPathResult{Path: []int64{1, 2}, Hops: 1, Likelihood: 0.7, TerminalPriority: 3, Found: true}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"path", "hops", "likelihood", "terminal_priority", "found"} {
		if _, ok := m[k]; !ok {
			t.Errorf("JSON 缺少字段 %q（前端依赖）", k)
		}
	}
	fmt.Fprint(os.Stderr, "")
}
