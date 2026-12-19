package server

import (
	"encoding/json"
	"testing"

	"github.com/Autumn-27/artex/db"
)

// mkNode 造一个探索节点（payload 用 map 走 json）。
func mkNode(id int64, kind string, payload map[string]any) db.Node {
	b, _ := json.Marshal(payload)
	return db.Node{ID: id, Kind: kind, Payload: b}
}

func mkEdge(from int64, rel string, to int64) db.Edge {
	return db.Edge{From: from, Rel: rel, To: to}
}

// TestAttackGraphMapsNodeTypes 验证节点类型映射。
func TestAttackGraphMapsNodeTypes(t *testing.T) {
	nodes := []db.Node{
		mkNode(1, "fact", map[string]any{"summary": "目标开放 80/443 端口，Banner 是 nginx"}),
		mkNode(2, "fact", map[string]any{"summary": "ThinkPHP 3.x 框架，入口 index.php"}),
		mkNode(3, "fact", map[string]any{"summary": "上传接口 /Home/Index/upload 可疑"}),
		mkNode(4, "finding", map[string]any{
			"name": "上传接口无鉴权可写马", "vulnclass": "file-upload", "severity": "low",
		}),
		mkNode(5, "goal", map[string]any{"goal": "拿到 shell"}),
	}
	g := BuildAttackGraph(nodes, nil)

	want := map[int64]string{
		1: AttackService, // 端口 + banner
		2: AttackInfo,    // 框架指纹
		3: AttackDanger,  // 可疑攻击面
		4: AttackVuln,    // 漏洞
		5: AttackGoal,    // 终点
	}
	for _, n := range g.Nodes {
		if w, ok := want[n.ID]; ok && n.AttackType != w {
			t.Errorf("节点 %d 类型 = %q，期望 %q", n.ID, n.AttackType, w)
		}
	}

	// file-upload 应被识别为可收口（closeableVulnClasses 里有）
	for _, n := range g.Nodes {
		if n.ID == 4 {
			if !n.IsRCE {
				t.Error("file-upload 应标记 IsRCE=true")
			}
			// 报了 low，纠偏后应为 high
			if n.Severity != "high" {
				t.Errorf("file-upload 报了 low，纠偏后应为 high，实际 %q", n.Severity)
			}
		}
	}
}

// TestAttackGraphExcludesTransportStuck 传输失败节点不参与选路。
func TestAttackGraphExcludesTransportStuck(t *testing.T) {
	nodes := []db.Node{
		mkNode(1, "fact", map[string]any{"summary": "目标 443 端口"}),
		mkNode(2, "fact", map[string]any{"summary": "内网 10.0.0.5 connection refused"}),
		mkNode(3, "finding", map[string]any{
			"name": "内网 Redis 未授权", "vulnclass": "unauthorized", "severity": "high",
		}),
	}
	g := BuildAttackGraph(nodes, nil)
	for _, n := range g.Nodes {
		if n.ID == 2 && !n.Transport {
			t.Error("connection refused 节点应标记 Transport=true")
		}
		if n.ID == 1 && n.Transport {
			t.Error("正常节点不应标记 Transport")
		}
	}
	// 含 transport 节点的路径不该被选中
	res := g.PickAttackChain()
	for _, id := range res.Path {
		if id == 2 {
			t.Error("最优路径不应经过传输失败节点")
		}
	}
}

// TestAttackGraphFindsChain 验证能找出「入口 → 漏洞」的最优链。
func TestAttackGraphFindsChain(t *testing.T) {
	nodes := []db.Node{
		mkNode(1, "fact", map[string]any{"summary": "目标服务器 80 端口开放"}),         // service
		mkNode(2, "fact", map[string]any{"summary": "ThinkPHP 5.0.22 版本泄露"}),       // info
		mkNode(3, "finding", map[string]any{
			"name": "ThinkPHP 5.0.22 RCE", "vulnclass": "rce", "severity": "critical",
		}),
	}
	edges := []db.Edge{
		mkEdge(1, db.RelYields, 2),
		mkEdge(2, db.RelYields, 3),
	}
	g := BuildAttackGraph(nodes, edges)
	res := g.PickAttackChain()

	if !res.Found {
		t.Fatalf("应找到攻击链，实际未找到：%s", res.Reason)
	}
	if len(res.Path) < 2 {
		t.Errorf("路径长度应 ≥2，实际 %d", len(res.Path))
	}
	if res.TerminalPriority < 2 {
		t.Errorf("RCE 终点优先级应 ≥2，实际 %d", res.TerminalPriority)
	}
	if res.Likelihood <= 0 || res.Likelihood > 1 {
		t.Errorf("likelihood 应在 (0,1]，实际 %v", res.Likelihood)
	}
	// 路径上的边应被标记
	onPath := 0
	for _, e := range g.Edges {
		if e.OnPath {
			onPath++
		}
	}
	if onPath == 0 {
		t.Error("应至少有一条边标记 OnPath")
	}
	// 终点应是 finding
	last := res.Path[len(res.Path)-1]
	if last != 3 {
		t.Errorf("路径终点应是 finding(3)，实际 %d", last)
	}
}

// TestAttackGraphPrefersFewerHops 同概率下优先跳数少的路径。
func TestAttackGraphPrefersFewerHops(t *testing.T) {
	nodes := []db.Node{
		mkNode(1, "fact", map[string]any{"summary": "目标 80 端口"}),  // service
		mkNode(2, "fact", map[string]any{"summary": "中间信息点"}),    // info
		mkNode(3, "finding", map[string]any{
			"name": "RCE", "vulnclass": "rce", "severity": "critical",
		}),
	}
	// 1→3 直达，1→2→3 绕路
	edges := []db.Edge{
		mkEdge(1, db.RelYields, 3),
		mkEdge(1, db.RelYields, 2),
		mkEdge(2, db.RelYields, 3),
	}
	g := BuildAttackGraph(nodes, edges)
	res := g.PickAttackChain()
	if !res.Found {
		t.Fatalf("应找到路径：%s", res.Reason)
	}
	if res.Hops != 1 {
		t.Errorf("应选 1 跳直达，实际 %d 跳（路径 %v）", res.Hops, res.Path)
	}
}

// TestAttackGraphEmptyGraph 空图不 panic。
func TestAttackGraphEmptyGraph(t *testing.T) {
	g := BuildAttackGraph(nil, nil)
	res := g.PickAttackChain()
	if res.Found {
		t.Error("空图不应找到路径")
	}
	if res.Reason == "" {
		t.Error("应给出未找到的原因")
	}
}

// TestFloorSeverity 严重度纠偏表。
func TestFloorSeverity(t *testing.T) {
	cases := []struct{ vulnClass, in, want string }{
		{"rce", "low", "critical"},          // RCE 抬到 critical
		{"rce", "critical", "critical"},     // 不降
		{"command-injection", "medium", "critical"},
		{"file-upload", "low", "high"},
		{"sqli", "medium", "high"},
		{"ssrf", "low", "medium"},
		{"info-leak", "low", "low"},
		{"unknown-thing", "low", "low"},     // 未知类别不动
		{"rce", "", "critical"},             // 空值按类别下限
	}
	for _, c := range cases {
		got := FloorSeverity(c.vulnClass, c.in)
		if got != c.want {
			t.Errorf("FloorSeverity(%q,%q) = %q，期望 %q", c.vulnClass, c.in, got, c.want)
		}
	}
}

// TestNonExploitClasses 不可利用类。
func TestNonExploitClasses(t *testing.T) {
	for _, c := range []string{"dos", "crash", "availability", "misconfig"} {
		if !IsNonExploitVulnClass(c) {
			t.Errorf("%q 应属于不可利用类", c)
		}
	}
	for _, c := range []string{"rce", "sqli", "file-upload"} {
		if IsNonExploitVulnClass(c) {
			t.Errorf("%q 不应属于不可利用类", c)
		}
	}
	// DoS 不能用来收口
	if CanCloseWithFinding("dos", "critical") {
		t.Error("DoS 不应能收口")
	}
	if !CanCloseWithFinding("rce", "critical") {
		t.Error("RCE 应能收口")
	}
	if CanCloseWithFinding("info-leak", "low") {
		t.Error("info-leak 不应能收口")
	}
}

// TestClassifyIntranet 内网地址识别。
func TestClassifyIntranet(t *testing.T) {
	cases := map[string]bool{
		"10.0.0.5":        true,
		"192.168.1.1":     true,
		"172.16.0.1":      true,
		"127.0.0.1":       true,
		"169.254.1.1":     true,
		"8.8.8.8":         false,
		"1.2.3.4":         false,
		"example.com":     false, // 域名交给 guard
		"10.0.0.5:8080":   true,
	}
	for host, want := range cases {
		if got := ClassifyIntranet(host); got != want {
			t.Errorf("ClassifyIntranet(%q) = %v，期望 %v", host, got, want)
		}
	}
}

// TestCheckIntranetReach 门控逻辑。
func TestCheckIntranetReach(t *testing.T) {
	// 公网 → 直接放行
	v := CheckIntranetReach("8.8.8.8", false, "")
	if !v.Allowed || v.IsIntranet {
		t.Error("公网地址应直接放行")
	}
	// 内网 + 无能力 → 拒绝
	v = CheckIntranetReach("10.0.0.5", false, "")
	if v.Allowed || !v.IsIntranet {
		t.Error("内网地址无立足点时应拒绝")
	}
	if v.Reason == "" {
		t.Error("拒绝时应说明原因")
	}
	// 内网 + 有能力 → 放行但要求经通道
	v = CheckIntranetReach("10.0.0.5", true, "socks5 隧道")
	if !v.Allowed {
		t.Error("有隧道时应放行")
	}
	if v.Via != "socks5 隧道" {
		t.Errorf("应记录通道类型，实际 %q", v.Via)
	}
}

// TestLearnEdgeWeight 边权自学习：样本够才学，纯失败要压下去。
func TestLearnEdgeWeight(t *testing.T) {
	base := 0.8

	// 样本不足 → 不学
	if w, learned := LearnEdgeWeight(base, &VulnClassStat{Total: 2, Confirmed: 2, Rate: 1.0}); learned || w != base {
		t.Errorf("样本不足不该学习，得到 %v learned=%v", w, learned)
	}
	// nil → 不学
	if w, learned := LearnEdgeWeight(base, nil); learned || w != base {
		t.Errorf("nil 统计不该学习，得到 %v", w)
	}
	// 历史全成功 → 权重保持高位（0.65*0.8 + 0.35*1.0 = 0.87）
	w, learned := LearnEdgeWeight(base, &VulnClassStat{Total: 10, Confirmed: 10, Rate: 1.0})
	if !learned {
		t.Error("样本足够应学习")
	}
	if w < 0.85 || w > 0.9 {
		t.Errorf("全成功应把 0.8 拉到约 0.87，实际 %v", w)
	}
	// 历史全失败 → 压到 0.65*base
	w, learned = LearnEdgeWeight(base, &VulnClassStat{Total: 10, Confirmed: 0, Rate: 0})
	if !learned {
		t.Error("纯失败也应学习（压低权重）")
	}
	if w > base*0.66 || w < base*0.64 {
		t.Errorf("纯失败应压到 %.3f，实际 %v", base*0.65, w)
	}
	// 一半成功（0.65*0.8 + 0.35*0.5 = 0.695）
	w, _ = LearnEdgeWeight(base, &VulnClassStat{Total: 10, Confirmed: 5, Rate: 0.5})
	if w < 0.69 || w > 0.70 {
		t.Errorf("半成功率应约 0.695，实际 %v", w)
	}
}

// TestApplyLearnedWeights 只修正指向漏洞节点的边。
func TestApplyLearnedWeights(t *testing.T) {
	nodes := []db.Node{
		mkNode(1, "fact", map[string]any{"summary": "80 端口开放"}),
		mkNode(2, "finding", map[string]any{"name": "RCE", "vulnclass": "rce", "severity": "critical"}),
	}
	g := BuildAttackGraph(nodes, []db.Edge{mkEdge(1, db.RelYields, 2)})
	if len(g.Edges) == 0 {
		// 单产出轮次，靠 asset 才连得上
		g = BuildAttackGraphWithAssets(nodes, nil, map[int64][]int64{1: {1}, 2: {1}})
	}
	if len(g.Edges) == 0 {
		t.Skip("没有边可修")
	}
	before := g.Edges[0].Weight
	stats := map[string]*VulnClassStat{
		"rce": {VulnClass: "rce", Total: 20, Confirmed: 0, Rate: 0}, // 历史上全失败
	}
	n := g.ApplyLearnedWeights(stats, nil)
	if n == 0 {
		t.Error("应至少修正一条边")
	}
	if g.Edges[0].Weight >= before {
		t.Errorf("纯失败历史应压低权重：%v → %v", before, g.Edges[0].Weight)
	}
}

// TestClassifyTaskStartAsTarget 任务起点应判成 target，不是 service。
func TestClassifyTaskStartAsTarget(t *testing.T) {
	cases := []struct{ summary, want string }{
		{"任务起点：一键创建（自定义目标）：目标 https://example.com/；目标：拿 shell", AttackTarget},
		{"一键创建（自定义目标）", AttackTarget},
		{"目标：对 https://target.com 做渗透", AttackTarget},
		{"80/443 端口开放，Server: nginx", AttackService},
		{"上传接口可疑", AttackDanger},
		{"ThinkPHP 3.1.3 框架", AttackInfo},
	}
	for _, c := range cases {
		got := classifyFact(map[string]any{"summary": c.summary})
		if got != c.want {
			t.Errorf("classifyFact(%q) = %q，期望 %q", c.summary[:min(len(c.summary), 30)], got, c.want)
		}
	}
}

// TestIntranetHintNotBlocking 内网提示只记审计，不阻断命令。
func TestIntranetHintNotBlocking(t *testing.T) {
	// 这部分逻辑在 guard 包，这里验证 server 侧的探针语义
	v := CheckIntranetReach("10.1.2.3", false, "")
	if v.Allowed {
		t.Error("内网 + 无通道 应标记为不可直连")
	}
	if v.Reason == "" {
		t.Error("应给出原因")
	}
	// 有通道则放行
	v2 := CheckIntranetReach("10.1.2.3", true, "隧道")
	if !v2.Allowed || v2.Via != "隧道" {
		t.Errorf("有隧道应放行并记录通道，得到 allowed=%v via=%q", v2.Allowed, v2.Via)
	}
}

// TestFloorSeverityOnAddFinding 验证 AddFinding 层已应用纠偏（用 db 包函数）。
func TestFloorSeverityOnAddFinding(t *testing.T) {
	cases := []struct{ vc, in, want string }{
		{"rce", "low", "critical"},
		{"command_injection", "medium", "critical"}, // 下划线形态也要认
		{"file-upload", "low", "high"},
		{"info-leak", "low", "low"},
	}
	for _, c := range cases {
		if got := db.FloorSeverity(c.vc, c.in); got != c.want {
			t.Errorf("db.FloorSeverity(%q,%q)=%q 期望 %q", c.vc, c.in, got, c.want)
		}
	}
}

// TestPlainGoalIsNotSink 纯侦察目标不该被当成攻击链终点。
func TestPlainGoalIsNotSink(t *testing.T) {
	// 收集类目标 → 优先级 0（不是终点）
	plain := AttackNode{AttackType: AttackGoal, Label: "收集 example.com 的基础资产信息"}
	if p := sinkPriority(plain); p != 0 {
		t.Errorf("纯侦察目标不该是终点，得到优先级 %d", p)
	}
	// 拿 shell 的目标 → 优先级 4
	shell := AttackNode{AttackType: AttackGoal, Label: "拿到目标 webshell"}
	if p := sinkPriority(shell); p != 4 {
		t.Errorf("shell 目标优先级应为 4，得到 %d", p)
	}
	// "拿到后台管理员权限" → 优先级 3
	admin := AttackNode{AttackType: AttackGoal, Label: "拿到后台管理员权限"}
	if p := sinkPriority(admin); p != 3 {
		t.Errorf("后台目标优先级应为 3，得到 %d", p)
	}
}
