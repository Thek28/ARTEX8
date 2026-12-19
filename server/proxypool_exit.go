package server

// 代理池的「出口 IP 探测」与「停用恢复原代理」。
//
// 两件事放一起是因为都围绕「启用/停用代理池时 global_proxy 怎么变」：
//   1. 启用前记住原来的 global_proxy，停用时恢复 —— 用户可能本来就配着
//      自建 SS/机场客户端（比如 127.0.0.1:7892），被代理池覆盖后停用
//      不该退化成直连。
//   2. 顶栏与代理池页要显示同一个出口 IP。顶栏走 /api/settings/proxy/test，
//      已经有完整逻辑；代理池页需要的只是"当前经池子出去是什么 IP"，
//      这里给一个带缓存的探测，避免 5 秒轮询把探测站打爆。

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
)

// poolExitCache 缓存出口 IP 探测结果。
//
// 为什么缓存：前端在 mihomo 运行时会 5 秒轮询一次 /api/proxy-pool，
// 每次都真发 HTTP 请求去问"我是谁"会很浪费（而且要过代理，单次 300~800ms）。
// 30 秒过期够用 —— 出口 IP 只在切节点时变，切换本身会清缓存。
type poolExitCache struct {
	mu       sync.Mutex
	ip       string
	checked  time.Time
	err      string
	inflight bool // 后台探测进行中，避免并发重复探测
}

var poolExit = &poolExitCache{}
const poolExitTTL = 30 * time.Second

// invalidatePoolExit 清缓存。切节点/启停/重新拉订阅后调用。
func invalidatePoolExit() {
	poolExit.mu.Lock()
	poolExit.ip = ""
	poolExit.checked = time.Time{}
	poolExit.err = ""
	poolExit.mu.Unlock()
}

// poolExitIP 返回经代理池出去时外界看到的 IP。
//
// force=true 时忽略缓存（用户点「刷新」或刚切完节点）。
func poolExitIP(force bool) (ip string, checkedAt time.Time, errMsg string) {
	// 关键：**探测本身不能在锁内做**。
	// 一次探测最多 6 个目标 × 8 秒 = 48 秒，持锁跑会把所有读缓存的
	// 请求一起堵死（连锁都抢不到）。锁只用来读写缓存字段。
	poolExit.mu.Lock()
	if !force && !poolExit.checked.IsZero() && time.Since(poolExit.checked) < poolExitTTL {
		ip, checkedAt, errMsg = poolExit.ip, poolExit.checked, poolExit.err
		poolExit.mu.Unlock()
		return
	}
	poolExit.mu.Unlock()

	// 锁外做网络探测
	newIP, err := probeThroughPool()

	poolExit.mu.Lock()
	poolExit.ip = newIP
	poolExit.checked = time.Now()
	if err != nil {
		poolExit.err = err.Error()
	} else {
		poolExit.err = ""
	}
	ip, checkedAt, errMsg = poolExit.ip, poolExit.checked, poolExit.err
	poolExit.mu.Unlock()
	return
}

// probeThroughPool 真发一次请求问"我的出口 IP 是什么"，走本机 mihomo。
//
// 探测站点选择：这些在国内直连也通，走代理更是必经 —— 但注意
// 如果节点本身挂了，这里会超时，返回错误而不是瞎猜。
var poolProbeTargets = []string{
	// 顺序讲究：代理池的出口通常在海外，所以**海外可达**的放前面。
	// ip.3322.net 是国内服务，经海外出口访问会 EOF（实测），只能垫底兜底。
	"https://api.ipify.org?format=text",
	"https://icanhazip.com",
	"https://ifconfig.me/ip",
	"https://ipinfo.io/ip",
	"https://api-ipv4.ip.sb/ip",
	"http://ip.3322.net",
}

func probeThroughPool() (string, error) {
	proxyURL, err := url.Parse(db.ProxyPoolURL())
	if err != nil {
		return "", err
	}
	// 只走代理池端口，不继承环境变量里的其他代理
	tr := &http.Transport{
		Proxy: http.ProxyURL(proxyURL),
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout: 8 * time.Second,
		DisableKeepAlives:   true,
	}
	cli := &http.Client{Transport: tr, Timeout: 8 * time.Second}
	defer tr.CloseIdleConnections()

	var lastErr error
	for _, tgt := range poolProbeTargets {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		req, rerr := http.NewRequestWithContext(ctx, "GET", tgt, nil)
		if rerr != nil {
			cancel()
			lastErr = rerr
			continue
		}
		req.Header.Set("User-Agent", "curl/8.0")
		resp, rerr := cli.Do(req)
		if rerr != nil {
			cancel()
			lastErr = rerr
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		cancel()
		if resp.StatusCode != 200 {
			lastErr = errFromStatus(resp.StatusCode)
			continue
		}
		if ip := extractIP(string(body)); ip != "" {
			return ip, nil
		}
		lastErr = errNoIPInBody
	}
	if lastErr == nil {
		lastErr = errNoProbeTarget
	}
	return "", lastErr
}

// extractIP 从探测响应里抠出 IPv4/IPv6。
// 有的站返回纯文本，有的返回 JSON，统一用正则抓第一个 IP 字面量。
func extractIP(s string) string {
	s = strings.TrimSpace(s)
	// 纯文本直接就是 IP
	if net.ParseIP(s) != nil {
		return s
	}
	// JSON 或带包装的：扫 token
	for _, f := range strings.FieldsFunc(s, func(r rune) bool {
		return !(r == '.' || r == ':' || (r >= '0' && r <= '9') ||
			(r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F'))
	}) {
		if len(f) >= 7 && net.ParseIP(f) != nil {
			return f
		}
	}
	return ""
}

type poolErr string

func (e poolErr) Error() string { return string(e) }

const (
	errNoIPInBody   = poolErr("探测响应里没有 IP")
	errNoProbeTarget = poolErr("所有探测地址都失败了")
)

func errFromStatus(code int) error {
	return poolErr("探测返回 HTTP " + strconv.Itoa(code))
}



// poolExitIPAsync 是给「前端轮询」用的非阻塞版本。
//
// 为什么需要：出口探测要走代理链（本机 → 前置 → 网关 → 目标），
// 一次最坏 6 个目标 × 8 秒。同步跑会把这个 HTTP 接口拖到几十秒，
// 而前端每 5 秒轮询一次 —— 请求直接堆积。
//
// 做法：有缓存就返回缓存；缓存过期则在后台起一个探测，本次仍返回旧值。
// 前端下一次轮询（5 秒后）就能看到新结果。
// force=true（用户点「重新探测」）仍然走同步，因为他就是在等这个结果。
func poolExitIPAsync(force bool) (ip string, checkedAt time.Time, errMsg string) {
	if force {
		return poolExitIP(true)
	}

	poolExit.mu.Lock()
	ip, checkedAt, errMsg = poolExit.ip, poolExit.checked, poolExit.err
	stale := checkedAt.IsZero() || time.Since(checkedAt) >= poolExitTTL
	if stale && !poolExit.inflight {
		poolExit.inflight = true
		go func() {
			defer func() {
				poolExit.mu.Lock()
				poolExit.inflight = false
				poolExit.mu.Unlock()
			}()
			_, _, _ = poolExitIP(true)
		}()
	}
	poolExit.mu.Unlock()
	return ip, checkedAt, errMsg
}
