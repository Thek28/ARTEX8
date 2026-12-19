package server

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

// TestTaskChanAcquireRelease 验证通道分配是幂等、可复用、且不会重复发放。
func TestTaskChanAcquireRelease(t *testing.T) {
	p := newTaskChanPool()

	a := p.Acquire(100)
	if a == nil {
		t.Fatal("首次分配应成功")
	}
	if a.Group != "TASK-001" || a.Port != 25300 {
		t.Fatalf("第一个通道应为 TASK-001:25300，实际 %s:%d", a.Group, a.Port)
	}

	// 幂等：再领一次是同一个
	a2 := p.Acquire(100)
	if a2 != a {
		t.Fatal("同一任务重复 Acquire 应返回同一个通道")
	}

	b := p.Acquire(200)
	if b.Group == a.Group {
		t.Fatalf("不同任务不能拿到同一个通道：都拿到 %s", b.Group)
	}

	// 释放后可以复用
	p.Release(100)
	if p.Port(100) != 0 {
		t.Fatal("释放后 Port 应为 0")
	}
	c := p.Acquire(300)
	if c.Group != a.Group {
		t.Fatalf("释放的通道应优先复用：期望 %s，实际 %s", a.Group, c.Group)
	}

	// 负面用例
	if p.Acquire(0) != nil {
		t.Fatal("taskID=0 不应分配")
	}
	if p.Acquire(-1) != nil {
		t.Fatal("负 taskID 不应分配")
	}
}

// TestTaskChanExhaustion 通道用尽时返回 nil（调用方回落全局）。
func TestTaskChanExhaustion(t *testing.T) {
	p := newTaskChanPool()
	for i := 0; i < taskChanCount; i++ {
		if p.Acquire(int64(i + 1)) == nil {
			t.Fatalf("第 %d 个通道不应失败", i+1)
		}
	}
	if p.Acquire(99999) != nil {
		t.Fatal("通道用尽后应返回 nil")
	}
}

// TestPickNextNodeSkipsBanned 切换时排除该任务已封的节点和当前节点。
func TestPickNextNodeSkipsBanned(t *testing.T) {
	p := newTaskChanPool()
	p.Acquire(100)
	nodes := []string{"GW-01", "GW-02", "GW-03"}

	usage := map[string]int{"GW-01": 5, "GW-02": 2, "GW-03": 9}

	// 当前是 GW-01（被封的那个），应选最空闲的 GW-02
	got := p.PickNextNode(100, nodes, usage, "GW-01")
	if got != "GW-02" {
		t.Fatalf("应选最空闲的 GW-02，实际 %s", got)
	}

	// 把 GW-02 也标成封禁，应选 GW-03
	p.MarkBanned(100, "GW-02")
	got = p.PickNextNode(100, nodes, usage, "GW-01")
	if got != "GW-03" {
		t.Fatalf("GW-02 已封，应选 GW-03，实际 %s", got)
	}

	// 全封了返回空
	p.MarkBanned(100, "GW-03")
	if got := p.PickNextNode(100, nodes, usage, "GW-01"); got != "" {
		t.Fatalf("全部封禁应返回空，实际 %s", got)
	}

	// ResetBanned 之后能重新选
	p.ResetBanned(100)
	if got := p.PickNextNode(100, nodes, usage, "GW-01"); got == "" {
		t.Fatal("ResetBanned 后应能重新选到节点")
	}
}

// TestPickNextNodePrefersLeastUsed 多任务场景：优先挑被最少通道占用的节点。
func TestPickNextNodePrefersLeastUsed(t *testing.T) {
	p := newTaskChanPool()
	p.Acquire(1)
	nodes := []string{"GW-01", "GW-02", "GW-03"}
	// GW-01 被 12 个通道用着，GW-02 被 3 个，GW-03 被 8 个
	usage := map[string]int{"GW-01": 12, "GW-02": 3, "GW-03": 8}

	got := p.PickNextNode(1, nodes, usage, "GW-01")
	if got != "GW-02" {
		t.Fatalf("应选占用最少的 GW-02，实际 %s", got)
	}
}

// TestTaskChanIsolationPerTask 核心断言：A 的封禁记录不影响 B。
func TestTaskChanIsolationPerTask(t *testing.T) {
	p := newTaskChanPool()
	a := p.Acquire(100)
	b := p.Acquire(200)
	if a.Group == b.Group {
		t.Fatal("两个任务应有不同通道")
	}

	// A 封了 GW-01
	p.MarkBanned(100, "GW-01")

	if a.Banned["GW-01"] != true {
		t.Fatal("A 的封禁记录应生效")
	}
	if b.Banned["GW-01"] {
		t.Fatal("B 不应受 A 的封禁影响 —— 这是本次改动的核心目的")
	}

	// B 仍然能选到 GW-01（它自己没被封）
	nodes := []string{"GW-01", "GW-02"}
	usage := map[string]int{"GW-01": 1, "GW-02": 5}
	if got := p.PickNextNode(200, nodes, usage, "GW-02"); got != "GW-01" {
		t.Fatalf("B 应能选 GW-01（最空闲且自己没封），实际 %s", got)
	}
}

// TestTaskChanConfigGeneration mihomo 配置里确实生成了 128 组 + 128 listener。
func TestTaskChanConfigGeneration(t *testing.T) {
	members := []string{"GW-01", "GW-02", "ST-01"}
	groups, listeners := taskChanGroupsAndListeners(members)

	if len(groups) != taskChanCount {
		t.Fatalf("应生成 %d 个组，实际 %d", taskChanCount, len(groups))
	}
	if len(listeners) != taskChanCount {
		t.Fatalf("应生成 %d 个 listener，实际 %d", taskChanCount, len(listeners))
	}

	// 第一个组
	g0 := groups[0].(map[string]any)
	if g0["name"] != "TASK-001" {
		t.Fatalf("第一个组名应为 TASK-001，实际 %v", g0["name"])
	}
	if g0["type"] != "select" {
		t.Fatalf("必须是 select（只有 select 支持 PUT），实际 %v", g0["type"])
	}
	// 成员必须是具体节点名，不能是子组名 —— 否则 PUT 节点名会 400
	proxies := g0["proxies"].([]string)
	if len(proxies) != 3 || proxies[0] != "GW-01" {
		t.Fatalf("组成员应是全量节点，实际 %v", proxies)
	}

	// 第一个 listener
	l0 := listeners[0].(map[string]any)
	if l0["port"] != 25300 {
		t.Fatalf("第一个 listener 端口应为 25300，实际 %v", l0["port"])
	}
	if l0["proxy"] != "TASK-001" {
		t.Fatalf("listener 应绑定 TASK-001，实际 %v", l0["proxy"])
	}
	if l0["listen"] != "127.0.0.1" {
		t.Fatalf("应只监听回环，实际 %v", l0["listen"])
	}

	// 最后一个
	last := listeners[taskChanCount-1].(map[string]any)
	wantPort := taskChanPortBase + taskChanCount - 1
	if last["port"] != wantPort {
		t.Fatalf("最后一个 listener 端口应为 %d，实际 %v", wantPort, last["port"])
	}

	// 端口不能和任务 MITM 的 25100-25199 撞
	for _, l := range listeners {
		port := l.(map[string]any)["port"].(int)
		if port >= 25100 && port <= 25199 {
			t.Fatalf("端口 %d 与任务 MITM 端口段冲突", port)
		}
	}
}

// TestPickUpstreamPriority 上游优先级：隧道 > 通道 > 全局。
func TestPickUpstreamPriority(t *testing.T) {
	// 没隧道、有通道 → 用通道
	got := pickUpstream(nil, 25300, "http://127.0.0.1:17890")
	if got != "http://127.0.0.1:25300" {
		t.Fatalf("有通道时应走通道，实际 %s", got)
	}

	// 没隧道、没通道 → 回落全局
	got = pickUpstream(nil, 0, "http://127.0.0.1:17890")
	if got != "http://127.0.0.1:17890" {
		t.Fatalf("无通道时应回落全局，实际 %s", got)
	}

	// 有隧道 → 隧道优先于通道
	recs := []*db.TunnelRecord{{
		ID:           7,
		Kind:         "socks",
		State:        "alive",
		DeployParams: []byte(`{"socks_port":1080}`),
	}}
	got = pickUpstream(recs, 25300, "http://127.0.0.1:17890")
	if got != "socks5://127.0.0.1:1080" {
		t.Fatalf("隧道应优先于通道，实际 %s", got)
	}
}

// TestTaskChanUsageParsing mihomo /proxies 返回 {"proxies":{...}} 的包装结构。
//
// 这条测试是为了防止回退：早期直接按平铺 map 解，只拿到 1 个键 "proxies"，
// usage 恒为 0 —— "挑最空闲节点"退化成"挑第一个"，多任务时全挤到同一个 IP 上，
// 而界面上一切正常，极难发现。
func TestTaskChanUsageParsing(t *testing.T) {
	raw := []byte(`{"proxies":{
		"TASK-001":{"now":"GW-01","type":"Selector"},
		"TASK-002":{"now":"GW-03","type":"Selector"},
		"TASK-003":{"now":"GW-01","type":"Selector"},
		"ARTEX-POOL":{"now":"GW-09","type":"Selector"},
		"GW-01":{"type":"Socks5"}
	}}`)

	var wrapper struct {
		Proxies map[string]struct {
			Now  string `json:"now"`
			Type string `json:"type"`
		} `json:"proxies"`
	}
	if err := json.Unmarshal(raw, &wrapper); err != nil {
		t.Fatalf("解析失败: %v", err)
	}

	usage := map[string]int{"GW-01": 0, "GW-03": 0, "GW-09": 0}
	for name, g := range wrapper.Proxies {
		if !strings.HasPrefix(name, taskChanGroupPrefix) {
			continue // ARTEX-POOL 等非通道组不计入
		}
		if g.Now != "" {
			usage[g.Now]++
		}
	}

	if usage["GW-01"] != 2 {
		t.Fatalf("GW-01 应被 2 个通道占用，实际 %d", usage["GW-01"])
	}
	if usage["GW-03"] != 1 {
		t.Fatalf("GW-03 应被 1 个通道占用，实际 %d", usage["GW-03"])
	}
	if usage["GW-09"] != 0 {
		t.Fatalf("GW-09 只在 ARTEX-POOL 里，不应计入通道占用，实际 %d", usage["GW-09"])
	}

	// 有了正确 usage，"挑最空闲"才会选 GW-09（0 个）而不是 GW-03（1 个）
	p := newTaskChanPool()
	p.Acquire(1)
	got := p.PickNextNode(1, []string{"GW-01", "GW-03", "GW-09"}, usage, "GW-01")
	if got != "GW-09" {
		t.Fatalf("应选最空闲的 GW-09，实际 %s", got)
	}
}

// TestTaskChanDefaultsRoundRobin 通道默认节点必须轮转，不能全指第一个。
//
// 踩过：128 个通道 default 都写 members[0]，128 个任务全挤同一个出口 IP，
// 比不加通道还糟。这条测试盯住这个回归。
func TestTaskChanDefaultsRoundRobin(t *testing.T) {
	members := []string{"GW-01", "GW-02", "GW-03", "ST-01"}
	groups, _ := taskChanGroupsAndListeners(members)

	count := map[string]int{}
	for _, g := range groups {
		d := g.(map[string]any)["default"].(string)
		count[d]++
	}

	if len(count) != len(members) {
		t.Fatalf("每个节点都应被分到通道，实际只用了 %d 个: %v", len(count), count)
	}
	// 128 / 4 = 32，每个节点应恰好 32 个
	for _, m := range members {
		if count[m] != taskChanCount/len(members) {
			t.Fatalf("%s 应分到 %d 个通道，实际 %d", m, taskChanCount/len(members), count[m])
		}
	}
}

// TestTaskChanIgnoresGlobalAutoSwitch 全局 AutoSwitch 被关掉时，带通道的任务仍能切换。
//
// 场景：某个没有通道的任务（>128 个并发）把 11 个节点轮完了，
// noteBanRotate 把全局 p.AutoSwitch 置 false。如果任务通道也跟着停，
// 那 128 个本来好好的任务全部失去封禁切换能力 —— 比不改还糟。
//
// 这条用例守住「通道的可用性只看 enabled + mihomo 在跑」。
func TestTaskChanIgnoresGlobalAutoSwitch(t *testing.T) {
	// 这个测试是行为契约的文档化：rotateTaskChannel 的判断条件里
	// 不能出现 p.AutoSwitch。用源码级断言比构造完整 Manager 更直接。
	src, err := os.ReadFile("taskchan_rotate.go")
	if err != nil {
		t.Fatalf("读源码失败: %v", err)
	}
	body := string(src)
	// 找到 enabled/running 那个判断块
	idx := strings.Index(body, "p.Enabled")
	if idx < 0 {
		t.Fatal("找不到 p.Enabled 检查")
	}
	// 往前 200 / 往后 200 字符范围内不能有 p.AutoSwitch
	start := idx - 200
	if start < 0 {
		start = 0
	}
	end := idx + 200
	if end > len(body) {
		end = len(body)
	}
	window := body[start:end]
	// 注释里提到 AutoSwitch 是允许的，只禁止它在条件表达式里
	for _, line := range strings.Split(window, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "//") {
			continue
		}
		if strings.Contains(trimmed, "p.AutoSwitch") {
			t.Fatalf("rotateTaskChannel 不应检查全局 p.AutoSwitch（会让全局耗尽连坐所有任务）: %s", trimmed)
		}
	}
}
