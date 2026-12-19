package server

// taskchan_rotate.go — 任务通道的切换动作。
//
// 与 proxypool_wire.go 的全局切换（makeBanHandler → poolRotate）对称：
// 那边切 ARTEX-POOL（影响所有任务），这边切 TASK-xxx（只影响一个任务）。
//
// 选节点不用延迟测速，而是「当前被最少通道选中」：
//   · 封禁切换是紧急路径，测 11 个节点的延迟要 3-10 秒，期间任务还在被封的 IP 上跑；
//   · 目标封 IP 看的是「同一 IP 对它的请求特征」，把任务摊到最空的那个节点上
//     比挑延迟最低的更能降低再次被封的概率。
// 节点真死了怎么办：PUT 会失败，这里回落为「试下一个」，最多 3 个候选。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
)

// taskChans 是全局的任务通道分配表。
//
// 放包级而不是挂 Manager 上：通道分配要能在 Manager 重建（改配置、切 LLM）
// 之后仍然有效 —— 任务是长期存在的，重建一次 Manager 把所有任务的通道打散
// 会让已经在跑的 MITM 指向旧端口。
var taskChans = newTaskChanPool()

// taskChanPortOf 给 taskProxyManager 用的端口解析（没通道返回 0）。
func taskChanPortOf(taskID int64) int {
	return taskChans.Port(taskID)
}

// rotateTaskChannel 只切该任务自己的出口节点。
//
// 返回 true 表示「已经处理了」（切成功，或该任务的节点已全被封需要它自己停），
// false 表示「这个任务没有专属通道」，调用方应回落到全局 banHandler。
func (m *Manager) rotateTaskChannel(taskID int64, reason string) bool {
	c := taskChans.Get(taskID)
	if c == nil {
		return false
	}
	if m == nil || m.pg == nil {
		return false
	}
	p, err := m.pg.GetProxyPool()
	if err != nil || p == nil {
		return false
	}
	// 只看「代理池是不是开着」和「mihomo 在不在」，**不看全局 p.AutoSwitch**。
	//
	// 为什么：AutoSwitch 是全局池的概念 —— 它被关掉的典型原因是某个（没有通道的）
	// 任务把 11 个节点轮完了，noteBanRotate 判定「池子疑似全部被封」。但那是
	// 那个任务自己的遭遇，不该连坐其他任务。任务通道有各自的封禁名单和耗尽逻辑
	// （见 rotateTaskChannel 的重置重试），全局标志跟它无关。
	if !p.Enabled || !poolMgr.running {
		log.Printf("[taskchan] 任务 %d 封禁(%s) 但代理池未启用(enabled=%v running=%v)，不动",
			taskID, reason, p.Enabled, poolMgr.running)
		return true // 已判定，不必回落全局
	}

	// 全量候选节点：网关在前、静态在后（与 AR TEX-POOL 的成员顺序一致）
	nodes := make([]string, 0, len(p.Nodes))
	for _, n := range p.Nodes {
		nodes = append(nodes, n.Name)
	}
	if len(nodes) == 0 {
		return true
	}

	cur := taskChanCurrent(c.Group)
	usage := taskChanUsage(nodes)

	// 第一轮：排除该任务已封的 + 当前这个
	target := taskChans.PickNextNode(taskID, nodes, usage, cur)
	if target == "" {
		// 全被该任务试过了。清空封禁名单再来一轮 —— 节点可能已经解封
		// （站点封禁多有时间窗），总比彻底卡死强。
		log.Printf("[taskchan] 任务 %d 的 %d 个节点均已试过，重置名单后重试", taskID, len(nodes))
		taskChans.ResetBanned(taskID)
		target = taskChans.PickNextNode(taskID, nodes, usage, cur)
	}
	if target == "" {
		log.Printf("[taskchan] 任务 %d 节点池耗尽(%s)，无法再切", taskID, reason)
		return true
	}

	// 最多试 3 个候选：PUT 到刚死的节点会卡超时，不能一条道走到黑
	tried := 0
	for try := 0; try < 3; try++ {
		if target == "" || target == cur {
			break
		}
		tried++
		if err := taskChanSwitchTo(c.Group, target); err != nil {
			log.Printf("[taskchan] 任务 %d 切到 %s 失败(%v)，试下一个", taskID, target, err)
			taskChans.MarkBanned(taskID, target) // 切不过去就当它不可用
			usage[target] = 1 << 20              // 拉高，下轮不会再选它
			target = taskChans.PickNextNode(taskID, nodes, usage, cur)
			continue
		}
		// 切完必须验证这条通道真的能出网：PUT 成功只说明 mihomo 接受了节点，
		// 不代表这个节点对目标可用（实测切到坏节点后，该任务会闷头一直失败，
		// 而其他任务看着都正常，排查起来比全局坏更难）。
		if port := taskChans.Port(taskID); port > 0 {
			if verr := probeHTTPProxyPort(context.Background(), port); verr != nil {
				log.Printf("[taskchan] 任务 %d 切到 %s 后通道出口不可用(%v)，试下一个", taskID, target, verr)
				taskChans.MarkBanned(taskID, target)
				usage[target] = 1 << 20
				target = taskChans.PickNextNode(taskID, nodes, usage, cur)
				continue
			}
		}
		taskChans.MarkBanned(taskID, target)
		log.Printf("[taskchan] 任务 %d 封禁(%s) → 通道 %s 切到 %s（出口已验证，其他任务不受影响）",
			taskID, reason, c.Group, target)
		return true
	}
	log.Printf("[taskchan] 任务 %d 试了 %d 个候选都切不过去(%s)", taskID, tried, reason)
	return true
}

// taskChanSwitchTo 把指定策略组切到指定节点（只动这一个组）。
func taskChanSwitchTo(group, node string) error {
	if group == "" || node == "" {
		return fmt.Errorf("组名或节点为空")
	}
	// 复用 poolSwitchTo 的超时策略：8 秒。切到死节点会卡满，不能等 25 秒。
	_, _, err := poolAPIWithTimeout("PUT", "/proxies/"+group, map[string]string{"name": node}, 8)
	return err
}

// taskChanCurrent 查某通道组当前选中的节点。
func taskChanCurrent(group string) string {
	if group == "" {
		return ""
	}
	b, code, err := poolAPI("GET", "/proxies/"+group, nil)
	if err != nil || code != 200 {
		return ""
	}
	var j struct {
		Now string `json:"now"`
	}
	if json.Unmarshal(b, &j) != nil {
		return ""
	}
	return j.Now
}

// taskChanUsage 统计每个节点当前被多少个通道选中。
//
// 直接从 mihomo 现查（GET /proxies 一次性拿全部组），不维护本地缓存：
// 用户可能手动切过某个组，缓存会和实际脱节，导致挑出来的「最空闲节点」
// 其实是挤满的。
func taskChanUsage(allNodes []string) map[string]int {
	usage := make(map[string]int, len(allNodes))
	for _, n := range allNodes {
		usage[n] = 0
	}
	b, code, err := poolAPI("GET", "/proxies", nil)
	if err != nil || code != 200 {
		return usage
	}
	// 注意外层包了一层 {"proxies": {...}} —— 早期版本直接按平铺 map 解，
	// 只拿到 1 个键 "proxies"，usage 恒为 0，"挑最空闲"就退化成"挑第一个"。
	var wrapper struct {
		Proxies map[string]struct {
			Now  string `json:"now"`
			Type string `json:"type"`
		} `json:"proxies"`
	}
	if err := json.Unmarshal(b, &wrapper); err != nil {
		return usage
	}
	all := wrapper.Proxies
	for name, g := range all {
		if !strings.HasPrefix(name, taskChanGroupPrefix) {
			continue
		}
		if g.Now != "" {
			usage[g.Now]++
		}
	}
	return usage
}

// poolAPIWithTimeout 是 poolAPI 的可指定超时版本。
//
// poolAPI 固定 25 秒（给「切全局池」用，它会重新评估整个组）；任务通道切换
// 只需要改一个组的选中项，8 秒足够，卡住就快速放弃换下一个候选。
func poolAPIWithTimeout(method, path string, body any, sec int) ([]byte, int, error) {
	u := fmt.Sprintf("http://127.0.0.1:%d%s", db.ProxyPoolAPIPort, path)
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, u, rd)
	if err != nil {
		return nil, 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	cli := &http.Client{Timeout: time.Duration(sec) * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return b, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return b, resp.StatusCode, nil
}

// spreadTaskChannels 把 128 个通道分散到不同节点上。
//
// 为什么需要这一步：mihomo 的 select 组**不认配置里的 default 字段** ——
// 实测 128 个通道的 default 写成 GW-01..ST-01 轮转，mihomo 起来后全选中第一个
// 成员（GW-01）。于是 128 个通道全挤在同一个出口 IP 上，比不加通道还糟。
// 只能起进程后逐个 PUT 设置。
//
// 并发 8 路：单个 PUT 可能因为节点连不上卡到超时（实测 18 秒），串行 128 次
// 要半小时。8 路把最坏情况压到两分钟左右，且不跳过任何通道。
// 跳过已被任务占用的通道：那是任务自己切过的，不能覆盖。
func spreadTaskChannels(nodes []string) {
	if len(nodes) == 0 {
		return
	}
	// 等 mihomo 的 listener 全部起来，否则 PUT 会打空
	time.Sleep(2 * time.Second)

	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	spread := 0
	var mu sync.Mutex

	for i := 0; i < taskChanCount; i++ {
		group := taskChanGroupName(i)
		target := nodes[i%len(nodes)]

		// 有任务已经占着这个通道就别动
		if taskChans.ownerOf(group) != 0 {
			continue
		}

		wg.Add(1)
		go func(g, t string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			if _, _, err := poolAPIWithTimeout("PUT", "/proxies/"+g, map[string]string{"name": t}, 12); err != nil {
				return
			}
			mu.Lock()
			spread++
			mu.Unlock()
		}(group, target)
	}
	wg.Wait()
	log.Printf("[taskchan] 通道分散完成：%d/%d 个通道已分配到不同节点", spread, taskChanCount)
}
