// taskproxy.go 期 3b:worker 流量按任务绑定上游——每任务懒建独立 traffic.Traffic
// (MITM)实例,上游 = 该任务当前 alive socks 隧道入口;无隧道回落全局出口代理
// (globalProxy)或直连。链路:worker Bash/WebFetch → 任务 MITM(本地照常录制,
// 留痕链不断) → socks5 隧道 → 内网目标(INTRANET-PIVOT-DESIGN.md §4.3「隧道消费」)。
//
// spike 结论(ROADMAP.md 6.3)的落地:
//   - go-mitmproxy 多实例共存可行,但每实例必须独立 CaRootPath 防首建竞争
//     → 实例目录 data/traffic-tasks/<taskID>/(_ca/_index/_auth 全在其中);
//   - SetUpstreamProxy 是实例字段、原子热切换 → 隧道新增/死亡/重拉只换上游,
//     不重建实例(经 tunnel.Manager.OnStateChange 触发 Refresh);
//   - Proxy.Close() 有 attacker goroutine 泄漏 → 实例生命周期与任务绑定
//     (任务删除/归档才 CloseTask,进程退出 Close 全清),实例数按任务数有界,
//     泄漏可接受;重启后不自动恢复实例(懒建,隧道状态由健康巡检负责)。
package server

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/traffic"
	"github.com/Autumn-27/artex/tunnel"
)

// tunnelLister 是任务隧道台账的最小读接口(*db.TunnelStore 满足;测试可注入假实现)。
type tunnelLister interface {
	ListByTask(ctx context.Context, taskID int64) ([]*db.TunnelRecord, error)
}

// taskProxyInst 是一个任务级 MITM 实例及其受管端口/当前上游。
type taskProxyInst struct {
	tr       *traffic.Traffic
	port     int
	upstream string // 当前上游原文(""/globalProxy/socks5://...),变化检测用
}

// taskProxyManager 按 taskID 懒建并管理任务级 MITM 实例。零值不可用,经
// newTaskProxyManager 构造;全部方法并发安全。
type taskProxyManager struct {
	dir         string        // 实例根目录(data/traffic-tasks)
	caRoot      string        // 共享 CA 根目录(全局 data/traffic/_ca)；空=各实例自建
	store       tunnelLister  // 隧道台账(上游选择的数据源)
	globalProxy func() string // 无隧道时的回落上游(Manager.GlobalProxy,每轮读)
	chanPort    func(int64) int      // 该任务的专属代理通道端口(0=没领到,回落全局)
	nodeNames   func() []string      // 代理池节点名(通道初始化时挑节点用)
	portMin     int           // 实例监听端口池(默认 21100-21199,见 config.TaskProxyPortRange)
	portMax     int
	mu          sync.Mutex
	proxies     map[int64]*taskProxyInst

	// banHook 把任务 MITM 的响应文本递给封禁检测（由 Manager 注入）。
	//
	// 任务 MITM 是独立实例，响应直接落 SQLite，不产生 hook.Event ——
	// 所以 guard 的 OnBan 对 worker 流量完全无效，任务被封时代理池一次都不换。
	// 这里补上这条链：record → banHook → guard.DetectBanText → 代理池换节点。
	// nil 表示不检测。
	banHook func(taskID int64, text string)
}

func newTaskProxyManager(dir string, store tunnelLister, globalProxy func() string, portMin, portMax int) *taskProxyManager {
	return &taskProxyManager{
		dir: filepath.Join(dir, "traffic-tasks"), caRoot: filepath.Join(dir, "traffic", "_ca"),
		store: store, globalProxy: globalProxy,
		portMin: portMin, portMax: portMax, proxies: map[int64]*taskProxyInst{},
	}
}

// SetBanHook 注入封禁检测回调（Manager 在装配代理池时调用一次）。
//
// 回调带 taskID：封禁只切该任务自己的通道，不能牵连别的任务。早前签名是
// func(text string)，检测到就调全局 banHandler 切全局池 —— 那正是「A 被封
// 连累 B」的根因。
func (m *taskProxyManager) SetBanHook(fn func(taskID int64, text string)) { m.banHook = fn }

// pickUpstream 选任务上游，优先级：
//
//	① 最新(id 最大)的 alive socks 隧道入口（内网穿透，任务自己的链路）
//	② 该任务的专属代理通道（http://127.0.0.1:253xx，见 taskchan.go）
//	③ 全局出口代理（多个任务共用，会被别人的封禁切换牵连）
//	④ ""（直连）
//
// ②的存在意义：以前只有 ①③，没有隧道时所有任务都挂 globalProxy —— 一个任务
// 被目标封了 IP 就切全局池，别的任务出口跟着变。有了通道，每个任务的出口由它
// 自己的 TASK-xxx 组决定，切换互不影响。channelPort<=0 表示没领到通道（用尽），
// 此时才降级到全局。
//
// portfwd 不是上游形态，跳过。suo5 入口带 --auth 鉴权，上游 URL 必须内嵌
// user:pass（台账 deploy_params 里有）。纯函数。
func pickUpstream(recs []*db.TunnelRecord, channelPort int, globalProxy string) string {
	bestID := int64(-1)
	socksPort := 0
	var user, pass string
	for _, r := range recs {
		if r.State != db.TunnelAlive || r.Kind != tunnel.KindSocks || r.ID <= bestID {
			continue
		}
		var p tunnel.Plan
		if json.Unmarshal(r.DeployParams, &p) != nil || p.SocksPort <= 0 {
			continue
		}
		bestID, socksPort = r.ID, p.SocksPort
		user, pass = "", ""
		if r.Adapter == tunnel.AdapterSuo5 {
			user, pass = p.AuthUser, p.AuthPass
		}
	}
	if socksPort > 0 {
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(socksPort))
		if user != "" {
			return "socks5://" + user + ":" + pass + "@" + addr
		}
		return "socks5://" + addr
	}
	// 没隧道时优先走该任务的专属通道
	if channelPort > 0 {
		return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(channelPort))
	}
	return globalProxy
}

// resolveUpstream 读台账重算任务上游(容错:台账读失败保持现状,由调用方决定)。
func (m *taskProxyManager) resolveUpstream(ctx context.Context, taskID int64) (string, error) {
	recs, err := m.store.ListByTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	gp := ""
	if m.globalProxy != nil {
		gp = m.globalProxy()
	}
	// 通道端口：没领到（通道用尽）就是 0，pickUpstream 会自动降级到全局
	cp := 0
	if m.chanPort != nil {
		cp = m.chanPort(taskID)
	}
	return pickUpstream(recs, cp, gp), nil
}

// ForTask 返回任务 worker 应使用的代理地址与 CA:首次调用懒建该任务的 MITM
// 实例(独立 CA 目录防首建竞争、端口池分配并登记端口审计台账),之后每次调用
// 顺手重算上游(事件间隙的兜底,与 OnStateChange 的 Refresh 互补)。建实例失败
// 只记日志并返回 "","" —— 调用方回落全局代理,绝不让录制子系统拖垮 worker。
func (m *taskProxyManager) ForTask(ctx context.Context, taskID int64) (addr, caCert string) {
	if taskID <= 0 {
		return "", ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	inst := m.proxies[taskID]
	if inst == nil {
		// 领一个出口通道（幂等：已领过原样返回）。通道用尽时返回 nil，
		// 后续 pickUpstream 会回落 globalProxy —— 降级不报错。
		if c := taskChans.Acquire(taskID); c != nil {
			// 按需把该通道初始化到它「应该」的节点上。
			//
			// mihomo 的 select 组不认配置里的 default，所有通道起来后都选中第一个
			// 成员（GW-01）。如果不管，128 个任务全挤同一个出口 IP。
			// 启动时批量 PUT 过一版，结果 128 个请求把 mihomo 的 API 打挂了
			// （并发 8 路 × 12 秒超时，跑到 117 个时 API 端口就不响应了）。
			// 改成任务领通道时各自 PUT 一次：任务是渐进的，请求天然分散在时间轴上。
			go taskChans.initChannel(c, m.chanNodes())
		}
		created, err := m.buildLocked(ctx, taskID)
		if err != nil {
			log.Printf("[taskproxy] 任务 %d MITM 实例创建失败(回落全局代理): %v", taskID, err)
			return "", ""
		}
		inst = created
		m.proxies[taskID] = inst
		log.Printf("[taskproxy] 任务 %d MITM 实例就绪 %s(CA %s)", taskID, inst.tr.ProxyAddrRedacted(), inst.tr.CACertPath())
	}
	m.refreshLocked(ctx, taskID, inst)
	return inst.tr.ProxyAddr(), inst.tr.CACertPath()
}

// buildLocked 建实例:分配端口 → traffic.Open(独立目录/CA)→ 初始上游 → 起监听
// → 端口登记进审计台账。调用方必须持 m.mu。
func (m *taskProxyManager) buildLocked(ctx context.Context, taskID int64) (*taskProxyInst, error) {
	used := map[int]bool{}
	for _, inst := range m.proxies {
		used[inst.port] = true
	}
	port, err := tunnel.AllocatePort(m.portMin, m.portMax, used, tunnel.CanListen)
	if err != nil {
		return nil, err
	}
	tr, err := traffic.OpenWithCARoot(filepath.Join(m.dir, strconv.FormatInt(taskID, 10)),
		net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), m.caRoot)
	if err != nil {
		return nil, err
	}
	// 把任务 MITM 的响应也接进封禁检测。缺了这一步，worker 拿到 403/captcha
	// 时代理池毫无反应，planner 只能判定「IP 被封且换不了」然后收手。
	if m.banHook != nil {
		// 闭包里绑 taskID：traffic 的钩子签名是 func(string)，但上层必须知道
		// 是哪个任务触发的封禁 —— 切节点只切该任务自己的通道。
		tid := taskID
		tr.SetBanHook(func(text string) { m.banHook(tid, text) })
	}
	inst := &taskProxyInst{tr: tr, port: port}
	if up, err := m.resolveUpstream(ctx, taskID); err != nil {
		log.Printf("[taskproxy] 任务 %d 台账读取失败,初始上游按回落处理: %v", taskID, err)
		gp := ""
		if m.globalProxy != nil {
			gp = m.globalProxy()
		}
		inst.upstream = gp
	} else {
		inst.upstream = up
	}
	if err := tr.SetUpstreamProxy(inst.upstream); err != nil {
		_ = tr.Close()
		return nil, err
	}
	go func() {
		if err := tr.Start(); err != nil {
			log.Printf("[taskproxy] 任务 %d MITM 监听结束: %v", taskID, err)
		}
	}()
	registerManagedPort(port)
	return inst, nil
}

// refreshLocked 重算并热切换单实例上游(变化才 SetUpstreamProxy)。调用方持 m.mu。
func (m *taskProxyManager) refreshLocked(ctx context.Context, taskID int64, inst *taskProxyInst) {
	up, err := m.resolveUpstream(ctx, taskID)
	if err != nil {
		log.Printf("[taskproxy] 任务 %d 台账读取失败,上游保持 %q: %v", taskID, inst.upstream, err)
		return
	}
	if up == inst.upstream {
		return
	}
	if err := inst.tr.SetUpstreamProxy(up); err != nil {
		log.Printf("[taskproxy] 任务 %d 上游 %q 无效,保持 %q: %v", taskID, up, inst.upstream, err)
		return
	}
	log.Printf("[taskproxy] 任务 %d 上游热切换: %q → %q", taskID, inst.upstream, up)
	inst.upstream = up
}

// Refresh 在隧道状态变化(新增/死亡/重拉/teardown)时热切换该任务实例上游。
// 实例不存在时不建(懒建语义:只有 worker 真跑才消耗端口与实例)。
func (m *taskProxyManager) Refresh(ctx context.Context, taskID int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if inst := m.proxies[taskID]; inst != nil {
		m.refreshLocked(ctx, taskID, inst)
	}
}

// RefreshAll 重算全部实例上游(全局出口代理变更时,无隧道任务的回落上游随之变)。
func (m *taskProxyManager) RefreshAll(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, inst := range m.proxies {
		m.refreshLocked(ctx, id, inst)
	}
}

// CloseTask 销毁任务实例:停监听、关索引、端口注销;CA 目录保留(录制的留痕
// 数据不随实例销毁)。幂等。
func (m *taskProxyManager) CloseTask(taskID int64) {
	m.mu.Lock()
	inst := m.proxies[taskID]
	delete(m.proxies, taskID)
	m.mu.Unlock()
	if inst == nil {
		return
	}
	unregisterManagedPort(inst.port)
	if err := inst.tr.Close(); err != nil {
		log.Printf("[taskproxy] 任务 %d MITM 实例关闭: %v", taskID, err)
	}
}

// Close 进程退出时全清(幂等)。
func (m *taskProxyManager) Close() {
	m.mu.Lock()
	insts := m.proxies
	m.proxies = map[int64]*taskProxyInst{}
	m.mu.Unlock()
	for id, inst := range insts {
		unregisterManagedPort(inst.port)
		if err := inst.tr.Close(); err != nil {
			log.Printf("[taskproxy] 任务 %d MITM 实例关闭: %v", id, err)
		}
	}
}

// chanNodes 返回代理池节点名（通道初始化时用）。未注入时返回 nil。
func (m *taskProxyManager) chanNodes() []string {
	if m.nodeNames == nil {
		return nil
	}
	return m.nodeNames()
}
