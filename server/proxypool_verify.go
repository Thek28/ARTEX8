package server

// 出口池切换后的「决定性验证」。
//
// 起因：封禁自动换节点只看 mihomo 的 url-test 结果（节点→gstatic 的 TLS 延迟），
// 但那跟 agent 实际走的路不是一条：agent 的请求是 MITM → 池 listener → 节点。
// 实测 02:46 切到 GW-12 之后，mihomo 认为节点健在，而 agent 侧 TLS 全部握不上手，
// 出口就这么一直坏着，没人发现——「封禁后自动换出口」变成了「封禁后彻底断网」。
//
// 所以换完必须真发一次请求：用一个轻量 204 探针走本机池的 mixed 口。
// 不通就继续换下一个节点；换满仍不通，把原因写进 LastError 让人能看见。

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Autumn-27/artex/db"
)

// poolProbeURLs 是验证用的目标。第一个是 TLS（真正要验的就是 TLS 通不通），
// 第二个是明文兜底——某些节点只坏了 TLS 隧道，明文还能过，先记下来不算死。
var poolProbeURLs = []string{
	"https://www.gstatic.com/generate_204",
	"http://cp.cloudflare.com/generate_204",
}

// rotateAndVerify 换节点并验证出口可用；最多换 3 次。
// 手动「换一个」和封禁自动切换都走它，避免两条路径的验证逻辑各自漂移。
func (s *Server) rotateAndVerify(p *db.ProxyPool, tries int) (node string, verified bool, err error) {
	if tries <= 0 {
		tries = 3
	}
	for attempt := 1; attempt <= tries; attempt++ {
		node, err = s.poolRotate(p)
		if err != nil {
			return node, false, err
		}
		if verr := probePoolEgress(context.Background()); verr == nil {
			if attempt > 1 {
				log.Printf("[proxy-pool] 第 %d 次切换后出口可用: %s", attempt, node)
			}
			return node, true, nil
		} else {
			log.Printf("[proxy-pool] 切到 %s 后出口仍不可用(%v)，继续换", node, verr)
		}
	}
	return node, false, nil
}

// poolProbePortOverride 只给测试用：把探测目标从"本机池端口"换成假代理端口。
var poolProbePortOverride int

// probePoolEgress 经本机代理池 mixed 口发一次真实请求。
// 返回 nil 表示这次切换之后出口确实能用。
func probePoolEgress(ctx context.Context) error {
	port := mixedPort()
	if poolProbePortOverride > 0 {
		port = poolProbePortOverride
	}
	return probeHTTPProxyPort(ctx, port)
}

// probeHTTPProxyPort 经本机某个 HTTP 代理端口发一次真实请求。
// 任务通道（TASK-xxx listener）和全局池（mixed 口）都用它验收。
func probeHTTPProxyPort(ctx context.Context, port int) error {
	if port <= 0 {
		return fmt.Errorf("代理端口无效: %d", port)
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	proxyURL := &url.URL{Scheme: "http", Host: addr}
	tr := &http.Transport{
		Proxy:               http.ProxyURL(proxyURL),
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 6 * time.Second,
	}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	defer tr.CloseIdleConnections()

	var lastErr error
	for _, target := range poolProbeURLs {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			lastErr = err
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", target, err)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK {
			return nil
		}
		lastErr = fmt.Errorf("%s: HTTP %d", target, resp.StatusCode)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("探测无结果")
	}
	return lastErr
}
