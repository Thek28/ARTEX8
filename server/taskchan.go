package server

// taskchan.go — 每任务独立出口通道。
//
// 要解决的问题：代理池只有一个当前节点（ARTEX-POOL 组的 now），所有任务共用。
// 任务 A 打站点 X 被 X 封了 IP，banHandler 切的是全局池 —— 任务 B/C/D 的出口
// IP 一起变，哪怕它们打的目标根本没封它们。更糟的是 noteBanRotate 的耗尽判定
// 也是全局的：A 一个人把 11 个节点轮完了，就把整个池子的 AutoSwitch 关掉，
// B 明明还能用却跟着一起停。
//
// 做法：在 mihomo 里预建 N 个独立 group（TASK-001..TASK-N），每个 group 一份
// 完整的节点列表，再给每个 group 绑一个 listener（端口 25300+）。任务是建
// MITM 时领一个通道，它的 MITM 上游指向自己那个 listener 端口 —— 于是它的出口
// 由自己的 group 决定，切节点只 PUT 自己的 group。
//
// 技术前提（已实测 mihomo v1.19.14）：
//   · listeners[].proxy 支持绑定策略组
//   · PUT /proxies/<group> 只改该组，别的组不受影响
//
// 节点数 vs 通道数：通道数不跟节点数走。11 个节点配 128 个通道意味着平均 12 个
// 任务共用一个节点（IP 复用无法避免），但**切换是隔离的** —— 这是本文件能给的；
// 想彻底不撞 IP 只能加节点。

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
	"sync"
)

const (
	// taskChanCount 预建通道数。128 够 100+ 任务并发；超出时为降级（回落全局池），
	// 不报错。多出来的通道只占 mihomo 一个 goroutine + 一个端口，成本很低。
	taskChanCount = 128

	// taskChanPortBase 通道 listener 起始端口。
	// 与 task_proxy_port_range（默认 25100-25199，任务 MITM 用）错开，避免撞端口。
	taskChanPortBase = 25300

	// taskChanGroupPrefix 通道策略组名前缀。
	taskChanGroupPrefix = "TASK-"
)

// taskChanGroupName 返回第 i 个通道（0-based）的策略组名，如 TASK-001。
func taskChanGroupName(i int) string {
	return fmt.Sprintf("%s%03d", taskChanGroupPrefix, i+1)
}

// taskChanPort 返回第 i 个通道的 listener 端口。
func taskChanPort(i int) int {
	return taskChanPortBase + i
}

// taskChan 是一个已分配的通道。
type taskChan struct {
	Index int      // 0-based 通道序号
	Group string   // TASK-007
	Port  int      // 25306
	Banned map[string]bool // 本任务已确认被封的节点（只对本任务生效）
	inited bool            // 是否已初始化到指定节点（避免重复 PUT）
}

// taskChanPool 管理「任务 → 通道」的分配。
//
// 只做分配和记账，不碰 mihomo —— 切节点由 proxypool_gateway_api 的
// rotateGroupForTask 负责，这里只提供「该任务现在用哪个 group」。
type taskChanPool struct {
	mu       sync.Mutex
	byTask   map[int64]*taskChan
	free     []int          // 空闲通道序号，升序
	nodeUse  map[string]int // 节点名 → 当前被多少个通道选中（切换时挑最空闲用）
}

func newTaskChanPool() *taskChanPool {
	p := &taskChanPool{
		byTask:  make(map[int64]*taskChan),
		free:    make([]int, 0, taskChanCount),
		nodeUse: make(map[string]int),
	}
	for i := 0; i < taskChanCount; i++ {
		p.free = append(p.free, i)
	}
	return p
}

// Acquire 给任务分配一个通道。已经分配过则原样返回（幂等）。
// 返回 nil 表示通道用尽，调用方应回落全局池。
func (p *taskChanPool) Acquire(taskID int64) *taskChan {
	if taskID <= 0 {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	if c, ok := p.byTask[taskID]; ok {
		return c
	}
	if len(p.free) == 0 {
		return nil
	}
	idx := p.free[0]
	p.free = p.free[1:]
	c := &taskChan{
		Index:  idx,
		Group:  taskChanGroupName(idx),
		Port:   taskChanPort(idx),
		Banned: make(map[string]bool),
	}
	p.byTask[taskID] = c
	return c
}

// Release 任务结束时释放通道（任务删除/归档）。
func (p *taskChanPool) Release(taskID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()

	c, ok := p.byTask[taskID]
	if !ok {
		return
	}
	delete(p.byTask, taskID)
	p.free = append(p.free, c.Index)
	sort.Ints(p.free)
}

// Get 查任务当前通道（不分配）。
func (p *taskChanPool) Get(taskID int64) *taskChan {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byTask[taskID]
}

// Port 返回任务通道的 listener 端口；没有通道返回 0。
func (p *taskChanPool) Port(taskID int64) int {
	if c := p.Get(taskID); c != nil {
		return c.Port
	}
	return 0
}

// MarkBanned 把一个节点记进该任务的封禁名单（只对该任务生效）。
func (p *taskChanPool) MarkBanned(taskID int64, node string) {
	if node == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.byTask[taskID]; ok {
		c.Banned[node] = true
	}
}

// initChannel 把通道初始化到「该通道序号对应的节点」。
//
// 只在任务刚领到通道时调一次（异步）。已初始化过的通道直接跳过。
//
// 为什么不在启动时批量做：实测 128 个 PUT 并发 8 路会打挂 mihomo 的 API 端口
// （跑到第 117 个时 API 就不响应了，代理端口还活着但改不了配置）。
// 按需做则是「任务创建时各 PUT 一次」，请求天然摊在时间轴上。
func (p *taskChanPool) initChannel(c *taskChan, nodes []string) {
	if c == nil || len(nodes) == 0 {
		return
	}
	p.mu.Lock()
	done := c.inited
	c.inited = true
	p.mu.Unlock()
	if done {
		return
	}
	target := nodes[c.Index%len(nodes)]

	// 重试 3 次、间隔递增。
	//
	// 为什么要重试：mihomo 刚起进程时 API 端口虽然 already listening，但要初始化
	// 131 个策略组，前几秒的请求会卡在 connectex 超时上（实测 PUT 报
	// "dial tcp 127.0.0.1:17891: connectex ..."）。等它忙完就好。
	//
	// 就算三次都失败也不影响正确性：通道会停在默认的 GW-01 上，而封禁切换走的
	// PickNextNode 按「当前被最少通道选中」挑节点，第一个被封的切 GW-02、
	// 第二个切 GW-03……自然就散开了。初始化只是把这个过程提前。
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt*3) * time.Second)
		}
		if cur := taskChanCurrent(c.Group); cur == target {
			return
		}
		if _, _, err := poolAPIWithTimeout("PUT", "/proxies/"+c.Group, map[string]string{"name": target}, 15); err == nil {
			log.Printf("[taskchan] 通道 %s 初始化 → %s", c.Group, target)
			return
		} else if attempt == 2 {
			log.Printf("[taskchan] 通道 %s 初始化到 %s 失败(已重试 3 次): %v", c.Group, target, err)
		}
	}
	p.mu.Lock()
	c.inited = false // 允许下次任务来时再试
	p.mu.Unlock()
}

// ownerOf 返回占用该 group 的任务 ID（0 = 空闲）。
func (p *taskChanPool) ownerOf(group string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	for tid, c := range p.byTask {
		if c.Group == group {
			return tid
		}
	}
	return 0
}

// ResetBanned 清空该任务的封禁名单。
//
// 用在「所有节点都试过还是被封」的场景：站点的封禁多有时间窗，隔一阵可能
// 就解了。清空重试比彻底卡死好，代价是可能又试一次已经封了的节点。
func (p *taskChanPool) ResetBanned(taskID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c, ok := p.byTask[taskID]; ok {
		c.Banned = make(map[string]bool)
	}
}

// PickNextNode 为任务挑下一个出口节点。
//
// 规则（按优先级）：
//   1. 排除该任务已确认被封的节点（不原地打转）
//   2. 在剩下的里选「被最少通道选中」的（分散压力，避免切完立刻又被封）
//   3. 都封了返回 ""（调用方报「该任务节点耗尽」）
//
// usage 由调用方传入当前各通道的选中节点统计（从 mihomo 现查，不用缓存 ——
// 缓存会和用户手动切换脱节）。
func (p *taskChanPool) PickNextNode(taskID int64, allNodes []string, usage map[string]int, current string) string {
	p.mu.Lock()
	var banned map[string]bool
	if c, ok := p.byTask[taskID]; ok {
		banned = c.Banned
	}
	p.mu.Unlock()

	best := ""
	bestUse := -1
	for _, n := range allNodes {
		if n == current {
			continue // 当前这个就是被封的，跳过
		}
		if banned != nil && banned[n] {
			continue
		}
		u := usage[n]
		if bestUse < 0 || u < bestUse {
			best, bestUse = n, u
		}
	}
	return best
}

// snapshot 返回当前分配情况的只读快照（供状态接口展示）。
func (p *taskChanPool) snapshot() []map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]map[string]any, 0, len(p.byTask))
	for tid, c := range p.byTask {
		banned := make([]string, 0, len(c.Banned))
		for n := range c.Banned {
			banned = append(banned, n)
		}
		sort.Strings(banned)
		out = append(out, map[string]any{
			"task_id": tid,
			"group":   c.Group,
			"port":    c.Port,
			"banned":  banned,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["task_id"].(int64) < out[j]["task_id"].(int64)
	})
	return out
}

// taskChanGroupsAndListeners 生成 mihomo 配置里的 TASK-xxx 组和 listener。
//
// 单独抽出来是为了让 buildMihomoConfig 保持可读 —— 128 个组 + 128 个 listener
// 直接内联进去会把主逻辑淹掉。
func taskChanGroupsAndListeners(members []string) (groups []any, listeners []any) {
	if len(members) == 0 {
		return nil, nil
	}
	groups = make([]any, 0, taskChanCount)
	listeners = make([]any, 0, taskChanCount)
	for i := 0; i < taskChanCount; i++ {
		name := taskChanGroupName(i)
		// 每个通道一份独立的 select 组，成员是全量节点、默认第一个。
		//
		// 必须是 select 而不是 url-test/fallback：只有 select 支持 PUT，
		// 而「该任务被封后换节点」正是靠 PUT /proxies/TASK-xxx 实现的。
		m := append([]string{}, members...)
		// 默认节点按通道序号轮转，不能全指第一个。
		//
		// 踩过：128 个通道的 default 都写 m[0]（GW-01），于是 128 个任务全挤在
		// 同一个出口 IP 上 —— 比不加通道还糟（以前至少 poolRotate 会轮着换）。
		// 轮转后 11 个节点各领约 12 个通道，开箱即均匀。
		groups = append(groups, map[string]any{
			"name":    name,
			"type":    "select",
			"proxies": m,
			"default": m[i%len(m)],
		})
		listeners = append(listeners, map[string]any{
			"name":   "task-" + strings.ToLower(fmt.Sprintf("%03d", i+1)),
			"type":   "http",
			"port":   taskChanPort(i),
			"listen": "127.0.0.1",
			"proxy":  name,
		})
	}
	return groups, listeners
}
