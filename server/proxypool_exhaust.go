package server

// 节点池耗尽判定。
//
// 背景：自动切换能解决"某条 IP 被封"，但解决不了"整个池子都被封"。
// 后者的表现是：切了又封、封了又切，节点轮一圈回到原点，agent 却以为
// IP 已经换过了 —— 等于白跑。而且每次切换都要测速（每个节点 4 秒），
// 池子大时会明显拖慢任务。
//
// 判据：滑动窗口内切换次数达到「节点数」即认为轮完一圈仍在被封。
// 达到后自动关闭 AutoSwitch 并写下明确原因，让用户去换地区/换服务商，
// 而不是让它无意义地继续轮转。
//
// 为什么用内存计数而不是持久化字段：
//   · 它是"本次运行期的短期状态"，重启后重新观察更合理
//   · 写库会让每次封禁多一次事务，而这条路径可能很频繁
//   · 用户手动操作（换节点/重新启用/换一批 IP）时直接重置，不需要落库

import (
	"sync"
	"time"
)

const (
	// banRotateWindow 是耗尽判定的时间窗口。
	// 设 5 分钟：足够覆盖"连续几条命令都被封"的场景，
	// 又不会把几小时前的零星封禁累加进来。
	banRotateWindow = 5 * time.Minute
)

type banRotateTracker struct {
	mu     sync.Mutex
	count  int
	since  time.Time
	warned bool // 本轮是否已经告过警，避免刷屏
}

var banRotate banRotateTracker

// noteBanRotate 记录一次"因封禁而切换"，返回是否判定为池子耗尽。
func noteBanRotate(nodeCount int) (exhausted bool, count int) {
	banRotate.mu.Lock()
	defer banRotate.mu.Unlock()

	now := time.Now()
	if banRotate.since.IsZero() || now.Sub(banRotate.since) > banRotateWindow {
		banRotate.count = 0
		banRotate.since = now
		banRotate.warned = false
	}
	banRotate.count++
	count = banRotate.count

	if nodeCount > 0 && count >= nodeCount && !banRotate.warned {
		banRotate.warned = true
		return true, count
	}
	return false, count
}

// resetBanRotate 在用户做主动操作时清零计数。
//
// 调用时机：启用/停用、手动切节点、换一批 IP、重新拉订阅、改网关配置。
// 这些动作都意味着"局面变了"，旧的耗尽判定不再适用。
func resetBanRotate() {
	banRotate.mu.Lock()
	banRotate.count = 0
	banRotate.since = time.Time{}
	banRotate.warned = false
	banRotate.mu.Unlock()
}

// banRotateSnapshot 给日志/排查用。
func banRotateSnapshot() (count int, since time.Time) {
	banRotate.mu.Lock()
	defer banRotate.mu.Unlock()
	return banRotate.count, banRotate.since
}
