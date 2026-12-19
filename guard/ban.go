package guard

// 出口封禁检测 + 自动换 IP（IP 代理池的第二层）。
//
// 背景：
//   mihomo 的 url-test 策略组每 60 秒测一次延迟，节点挂了会自动挑最快的。
//   那是"节点本身不通"的兜底。但真正打靶时更常见的是：
//   节点是通的，只是**目标站按来源 IP 封了你**（403 / 429 / 人机验证 / WAF 页）。
//   这种情况下延迟测试完全正常，mihomo 不会切；必须由 ARTEX 自己识别。
//
// 做法：
//   Bash 工具跑完后看输出，命中封禁特征就回调宿主切到下一个节点。
//   不拦截、不改工具结果 —— agent 看到 403 本来就会自己重试，
//   我们只要保证它重试时源 IP 已经变了。
//
// 冷却：
//   同一次运行里连续十几条命令都可能命中同一个封禁页（同一个 IP 被封，
//   后续命令自然全挂）。所以加冷却窗口，避免每条命令都触发一次切换
//   —— 那会把节点列表快速轮空，而且切换本身有成本（重新握手）。

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/hook"
)

// banSignals 是"目标按 IP 封了你"的文本特征。
//
// 取舍：宁可多认几个，也不要漏 —— 漏了就是 agent 在封禁状态下白跑几十条命令。
// 假阳性的代价只是多换一次 IP。
var banSignals = []string{
	// HTTP 状态
	"403 Forbidden", "429 Too Many Requests", "503 Service Unavailable",
	"503 Service Temporarily Unavailable",
	// 常见 WAF / CDN 拦截页
	"Access Denied", "access denied", "Request blocked", "request blocked",
	"Blocked by", "blocked by", "Web Application Firewall",
	"Attention Required! | Cloudflare", "cf-error-details",
	"Checking your browser before accessing",
	// 人机验证
	"captcha", "CAPTCHA", "g-recaptcha", "h-captcha", "turnstile",
	"人机验证", "安全验证", "请完成验证",
	// 国内 WAF
	"安全狗", "云锁", "网站防火墙", "您的访问过于频繁",
	"访问被拒绝", "请求被拦截", "非法请求",
	// 限流 / 封禁明确文案
	"IP has been blocked", "Your IP has been", "IP 已被封",
	"too many requests", "Too Many Requests", "rate limit exceeded",
}

// OnBan 是封禁命中时的回调，由宿主（server 包）注入。
//
// 返回切换后的节点名（空表示没切成），err 非空表示失败。
// guard 不直接依赖代理池 —— 保持这个包只管"判定"，动作交给宿主。
type BanHandler func(reason string) (switchedTo string, err error)

// banState 记录冷却与统计。
type banState struct {
	mu       sync.Mutex
	lastAt   time.Time     // 上次触发时间
	cooldown time.Duration // 冷却窗口
	hits     int           // 命中次数
	lastNode string        // 上次切换到的节点
	lastErr  string        // 上次切换的错误

	// wallHits 是「连续连接类失败」的计数。
	//
	// 为什么要单独计数：被墙（连接被重置/超时）的输出里没有可匹配的
	// 文字特征，但连续几次都连不上，基本可以判定这条出口 IP 废了。
	// 单次不切 —— 节点抖动、目标偶尔慢都会产生一次失败，按次切会把
	// 节点池瞬间耗光。连续 2 次才动手。
	wallHits int
	// proxyDown 记录「最近一次失败是代理本身连不上」。
	// 这种不该切节点（换多少个都一样），该提示重启 mihomo。
	proxyDown bool
}

// SetBanHandler 安装封禁回调。nil 表示关闭该功能（代理池未启用时就是 nil）。
func (g *Guard) SetBanHandler(h BanHandler) {
	g.mu.Lock()
	g.banHandler = h
	g.mu.Unlock()
}

// BanStats 返回封禁检测的统计，给前端/日志用。
func (g *Guard) BanStats() (hits int, lastNode, lastErr string) {
	g.ban.mu.Lock()
	defer g.ban.mu.Unlock()
	return g.ban.hits, g.ban.lastNode, g.ban.lastErr
}

// detectBan 在 Bash 输出里找封禁特征。
//
// 只扫前 8KB：封禁页通常很短；长输出多半是正常业务数据，
// 里面偶然出现 "Access Denied" 之类的概率也不高，限制长度能减少误判。
// bareStatusRe 匹配「整行只有一个状态码」的输出。
//
// 为什么需要：agent 探测目标时最常用
//   curl -s -o /dev/null -w "%{http_code}"
// 输出就是裸的 "403"，不含 "403 Forbidden" 这种短语。只匹配短语会漏掉
// 这一类最常见的探测方式 —— 而漏检的后果是封了也不换 IP，agent 继续白跑。
// 限定整行匹配，避免把日志里的 "/var/log/403.log" 之类误判成封禁。
var bareStatusRe = regexp.MustCompile(`(?m)^[ 	]*(403|429|503)[ 	]*$`)

// DetectBanText 是 detectBan 的导出包装，给不走 hook 管道的调用方用。
//
// 为什么要这个：guard 的封禁检测挂在 hook.Event 上，而它只覆盖 chat / planner /
// main-agent 三条执行链（它们共用 s.m.interceptor）。任务 worker 的流量走的是
// taskproxy 的独立 MITM 实例（traffic.Traffic），record() 直接落 SQLite，压根
// 不产生 hook.Event —— 于是 worker 拿到 403/captcha 时 OnBan 永远不触发，
// 代理池一次都不会自动换节点，planner 只能看到「IP 被封且换不了」然后收手。
//
// traffic 包按分层不该 import guard，所以由 server 层在构造 taskproxy 时把这个
// 函数注入进去，traffic 只负责把响应文本递过来。
func DetectBanText(output string) (string, bool) { return detectBan(output) }

func detectBan(output string) (string, bool) {
	if output == "" {
		return "", false
	}
	if len(output) > 8192 {
		output = output[:8192]
	}
	low := strings.ToLower(output)
	for _, sig := range banSignals {
		// 大小写不敏感匹配：WAF 页的大小写经常不统一
		if strings.Contains(low, strings.ToLower(sig)) {
			return sig, true
		}
	}
	// 短语没命中再看裸状态码（curl -w "%{http_code}" 这类输出）
	if m := bareStatusRe.FindStringSubmatch(output); m != nil {
		return "HTTP " + m[1], true
	}
	return "", false
}

// postToolUse 扩展：在原有统计之外增加封禁检测。
//
// 与原有逻辑的顺序：先做失败归因（原有），再做封禁检测。
// 两者互不影响 —— 被 WAF 拦不是"工具执行错误"，归因仍记 ok。
// wallSignals 是「连接层被中断」的特征。
//
// 和 banSignals 的区别：
//   banSignals  目标是通的，但目标主动拒绝你（403/captcha/WAF 页）
//   wallSignals 连接根本建立不起来或被掐断（GFW 重置、节点挂了）
//
// 后者没有页面文字可匹配，只能靠 curl/wget 的错误文案。
var wallSignals = []string{
	"connection reset by peer",
	"connection reset",
	"ssl_error_syscall",
	"empty reply from server",
	"connection timed out",
	"operation timed out",
	"connection refused",
	"no route to host",
	"network is unreachable",
	"tls handshake timeout",
	"i/o timeout",
	"eof",
}

// proxyDownSignals 表示「本地代理端口连不上」—— 这是 mihomo 挂了，不是墙。
//
// 判据：错误信息里出现本机回环地址 + 代理池端口。
// 这种情况切节点毫无意义（换多少个都是走同一个死代理），
// 应该提示用户重启代理池。
func looksLikeProxyDown(output string) bool {
	low := strings.ToLower(output)
	if !strings.Contains(low, "127.0.0.1") && !strings.Contains(low, "localhost") {
		return false
	}
	// 端口可能写成 ":17890"（URL 形式）也可能写成 "port 17890"（curl 报错形式），
	// 只匹配带冒号的会漏掉后一种 —— 那是最常见的写法。
	for _, port := range []string{"17890", "17891"} {
		if strings.Contains(low, port) {
			return true
		}
	}
	return false
}

// detectWall 判断输出是否是连接层失败，返回命中的特征。
func detectWall(output string) (string, bool) {
	if output == "" {
		return "", false
	}
	if len(output) > 8192 {
		output = output[:8192]
	}
	low := strings.ToLower(output)
	for _, sig := range wallSignals {
		if strings.Contains(low, sig) {
			return sig, true
		}
	}
	return "", false
}

// wallThreshold 是连续多少次连接失败才切换节点。
//
// 设 2：一次失败可能是抖动，两次基本可以确定这条 IP 不通。
// 再高的话 agent 要在断网状态下白跑好几条命令才等到切换。
const wallThreshold = 2

func (g *Guard) banCheck(ev hook.Event) {
	if g.banHandler == nil {
		return
	}
	out := string(ev.Result)

	// 先看是不是目标主动封禁（有页面文字特征）—— 这个要立刻切
	reason, hit := detectBan(out)
	if hit {
		g.ban.mu.Lock()
		g.ban.wallHits = 0 // 明确的封禁优先，清零被墙计数
		g.ban.mu.Unlock()
	} else {
		// 再看连接层失败。分两种：
		//   1) 本地代理端口连不上 → mihomo 挂了，切节点没用，只记录
		//   2) 其他连接失败        → 可能是被墙，连续 2 次才切
		wallSig, isWall := detectWall(out)
		if !isWall {
			// 没有任何异常特征：这是一次正常响应，把连败计数清零。
			// 不清零的话「今天零星失败 2 次」会在几小时后误触发切换。
			if !ev.IsError {
				g.ban.mu.Lock()
				g.ban.wallHits = 0
				g.ban.mu.Unlock()
			}
			return
		}

		if looksLikeProxyDown(out) {
			g.ban.mu.Lock()
			g.ban.proxyDown = true
			g.ban.lastErr = "本地代理端口连不上（mihomo 可能已退出），请重启代理池"
			g.ban.mu.Unlock()
			return // 不切节点：换多少个都走同一个死代理
		}

		g.ban.mu.Lock()
		g.ban.proxyDown = false
		g.ban.wallHits++
		reached := g.ban.wallHits >= wallThreshold
		if reached {
			g.ban.wallHits = 0 // 达到阈值后清零，重新累计
		}
		g.ban.mu.Unlock()

		if !reached {
			return // 单次失败不切，等下一次
		}
		reason = "连续连接失败(" + wallSig + ")"
	}

	g.ban.mu.Lock()
	defer g.ban.mu.Unlock()

	// 冷却：20 秒内只切一次。一次 Bash 调用通常几秒，
	// 20 秒能覆盖"连续几条命令都撞同一个封禁页"的常见情况。
	if time.Since(g.ban.lastAt) < g.ban.cooldown {
		return
	}
	g.ban.lastAt = time.Now()
	g.ban.hits++

	node, err := g.banHandler(reason)
	if err != nil {
		g.ban.lastErr = err.Error()
		return
	}
	g.ban.lastNode = node
	g.ban.lastErr = ""
}

// banCheckCtx 是带 ctx 版本（hook 签名要求 ctx，当前未用到但保留可扩展）。
func (g *Guard) banCheckCtx(_ context.Context, ev hook.Event) {
	g.banCheck(ev)
}
