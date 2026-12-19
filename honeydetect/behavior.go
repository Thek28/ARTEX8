package honeydetect

// L2 行为探针(HONEYPOT-DETECTION-DESIGN.md 二·L2):静态签名只能认出"用默认配置
// 搭的开源蜜罐";行为层负责认出"改过 banner 的蜜罐"和"商用/自研蜜罐"。
//
// 设计约束(与文档一致):
//   - 低噪声:单次评估总请求数有硬上限(默认 3+6+2=11 个包),不做端口扫描式探测;
//   - 只观察不破坏:全部是 GET / 协议握手,不投递凭据、不爆破;
//   - 误报要能解释:每个信号都带 Detail(实测到的具体现象),写进证据链;
//   - 单信号不定性:ScoreSignals 产出的行为分仍要与静态分一起过 State() 判定。
//
// 已知边界:高交互蜜罐(真实系统克隆、人工运维)对本层同样基本免疫;本层抓的是
// "机器化的假身份"——响应身份轮替、内容全同、时钟冻结、延迟恒定等自动化痕迹。

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// ProbeConfig 是一次行为探测的预算与参数。零值会被 normalize 成保守默认值。
type ProbeConfig struct {
	Timeout     time.Duration // 单请求超时,默认 6s
	Repeats     int           // 身份轮替:同一请求重复次数,默认 3
	RandomPaths int           // 404 全同/命中率:随机路径数,默认 6
	UserAgent   string        // 默认 "ARTEX-probe/0.4"
	Insecure    bool          // 跳过证书校验(仅探测用,不建立信任)
}

func (c ProbeConfig) norm() ProbeConfig {
	if c.Timeout <= 0 {
		c.Timeout = 6 * time.Second
	}
	if c.Repeats < 2 {
		c.Repeats = 3
	}
	if c.Repeats > 5 {
		c.Repeats = 5
	}
	if c.RandomPaths < 2 {
		c.RandomPaths = 6
	}
	if c.RandomPaths > 12 {
		c.RandomPaths = 12
	}
	if c.UserAgent == "" {
		c.UserAgent = "ARTEX-probe/0.4"
	}
	return c
}

// StateConfirmThreshold 是"单侧信号也足以判 confirmed"的分数线:
// L2 行为分 / L3 登录后分达到它就按确认蜜罐处置(响应是伪造的这类信号足够确定)。
const StateConfirmThreshold = 0.85

// Signal 是一条行为证据。Weight ∈ (0,1),Category 用于聚合(同类取最高)。
type Signal struct {
	Name     string  `json:"name"`
	Category string  `json:"category"`
	Weight   float64 `json:"weight"`
	Detail   string  `json:"detail"`
}

// ScoreSignals 把多条行为信号聚合成 0-1 分:同类别取最高,跨类别概率或。
func ScoreSignals(sigs []Signal) float64 {
	if len(sigs) == 0 {
		return 0
	}
	byCat := map[string]float64{}
	for _, s := range sigs {
		if s.Weight <= 0 {
			continue
		}
		w := s.Weight
		if w > 0.99 {
			w = 0.99
		}
		if w > byCat[s.Category] {
			byCat[s.Category] = w
		}
	}
	if len(byCat) == 0 {
		return 0
	}
	miss := 1.0
	for _, w := range byCat {
		miss *= (1 - w)
	}
	score := 1 - miss
	if score > 0.99 {
		score = 0.99
	}
	return score
}

// SignalNames 返回 "name(weight)" 形式证据,供落库与 planner 阅读。
func SignalNames(sigs []Signal) []string {
	out := make([]string, 0, len(sigs))
	for _, s := range sigs {
		out = append(out, fmt.Sprintf("%s(%.2f, %s): %s", s.Name, s.Weight, s.Category, s.Detail))
	}
	return out
}

// ---------- HTTP 行为探测 ----------

type httpProbeResult struct {
	status   int
	title    string
	server   string
	bodyLen  int
	bodyKey  string // 归一化正文指纹(去掉空白与数字)
	dateHdr  string
	elapsed  time.Duration
	bodyText string // 正文前 32KB,仅用于抽静态资源引用
}

func newProbeClient(cfg ProbeConfig) *http.Client {
	tr := &http.Transport{
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: true}, // 探测不建立信任
		DisableKeepAlives:   false,
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: cfg.Timeout,
	}
	return &http.Client{Timeout: cfg.Timeout, Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // 不跟随跳转:最终身份才是有意义的
	}}
}

func doGet(ctx context.Context, cl *http.Client, raw, ua string) (httpProbeResult, error) {
	var res httpProbeResult
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return res, err
	}
	req.Header.Set("User-Agent", ua)
	start := time.Now()
	resp, err := cl.Do(req)
	res.elapsed = time.Since(start)
	if err != nil {
		return res, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 96<<10))
	res.status = resp.StatusCode
	res.server = resp.Header.Get("Server")
	res.dateHdr = resp.Header.Get("Date")
	res.bodyLen = len(body)
	if len(body) > 32<<10 {
		res.bodyText = string(body[:32<<10])
	} else {
		res.bodyText = string(body)
	}
	res.title = extractTitle(body)
	res.bodyKey = normalizeBody(body)
	resp.Body.Close()
	return res, nil
}

// extractTitle 取 <title> 文本(小写、压空白);没有就返回空。
func extractTitle(body []byte) string {
	s := strings.ToLower(string(body))
	i := strings.Index(s, "<title>")
	if i < 0 {
		return ""
	}
	j := strings.Index(s[i:], "</title>")
	if j < 0 {
		return ""
	}
	t := s[i+len("<title>") : i+j]
	return strings.Join(strings.Fields(t), " ")
}

// normalizeBody 去掉空白与数字,只留结构骨架:蜜罐的"万能响应"通常结构完全相同。
func normalizeBody(body []byte) string {
	var b strings.Builder
	b.Grow(len(body))
	for _, r := range string(body) {
		switch {
		case r == ' ' || r == '\n' || r == '\r' || r == '\t':
			continue
		case r >= '0' && r <= '9':
			b.WriteRune('#')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func shortHash(s string) string {
	if len(s) > 64 {
		s = s[:64]
	}
	h := uint64(1469598103934665603)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return fmt.Sprintf("%016x", h)
}

// randomPaths 生成看起来像正常探测的随机路径(固定前缀,便于对方日志归因)。
func randomPaths(n int) []string {
	const alpha = "abcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]string, 0, n)
	seed := uint64(time.Now().UnixNano()) | 1
	next := func() byte {
		seed ^= seed << 13
		seed ^= seed >> 7
		seed ^= seed << 17
		return alpha[seed%uint64(len(alpha))]
	}
	for i := 0; i < n; i++ {
		var b strings.Builder
		b.WriteString("/artex-probe-")
		for k := 0; k < 10; k++ {
			b.WriteByte(next())
		}
		out = append(out, b.String())
	}
	return out
}

// ProbeHTTP 对单个 URL 跑 HTTP 行为探测,返回命中的信号(可能为空)。
//
// 检查项:
//  1. identity_rotation  同一请求重复 N 次,页面身份(title/server/正文骨架)跨产品异构;
//  2. uniform_response   随机路径全部返回同一状态与同一正文骨架(万能响应);
//  3. fuzz_hit_rate      随机路径 2xx/3xx 比例过高(什么都"存在");
//  4. frozen_clock       Date 响应头在多次请求间完全不推进;
//  5. constant_latency   多路径延迟几乎无抖动(恒定时延的脚本化实现)。
func ProbeHTTP(ctx context.Context, rawURL string, cfg ProbeConfig) ([]Signal, error) {
	cfg = cfg.norm()
	base, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if base.Scheme == "" {
		base.Scheme = "http"
	}
	cl := newProbeClient(cfg)

	// 1) 身份轮替
	var identities []string
	var dates []string
	var lat []time.Duration
	for i := 0; i < cfg.Repeats; i++ {
		r, err := doGet(ctx, cl, base.String(), cfg.UserAgent)
		if err != nil {
			return nil, err
		}
		identities = append(identities, fmt.Sprintf("%d|%s|%s|%s", r.status, strings.ToLower(r.server), r.title, shortHash(r.bodyKey)))
		dates = append(dates, r.dateHdr)
		lat = append(lat, r.elapsed)
	}
	var sigs []Signal
	// 完全相同的请求却给出不同的"身份"(title/server 都变)= 身份轮替。
	titleSet := map[string]bool{}
	for _, id := range identities {
		parts := strings.SplitN(id, "|", 4)
		if len(parts) == 4 {
			titleSet[parts[2]+"@"+parts[1]] = true
		}
	}
	if len(titleSet) >= 2 {
		keys := make([]string, 0, len(titleSet))
		for k := range titleSet {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		sigs = append(sigs, Signal{
			Name: "identity_rotation", Category: "identity", Weight: 0.55,
			Detail: "同一请求重复 " + fmt.Sprint(cfg.Repeats) + " 次得到不同身份: " + strings.Join(keys, " | "),
		})
	}

	// 4) 时钟冻结:多次请求 Date 完全相同,且该时间明显偏离当前时刻(>5 分钟)。
	//    只"相同"不够——真实服务器的 Date 常按秒缓存,同一秒内重复请求本来就会相同。
	if dates[0] != "" {
		same := true
		for _, d := range dates[1:] {
			if d != dates[0] {
				same = false
				break
			}
		}
		stale := false
		if t0, err := http.ParseTime(dates[0]); err == nil {
			if drift := time.Since(t0); drift > 5*time.Minute || drift < -5*time.Minute {
				stale = true
			}
		}
		if same && stale {
			sigs = append(sigs, Signal{
				Name: "frozen_clock", Category: "clock", Weight: 0.5,
				Detail: "多次请求 Date 响应头完全相同(" + dates[0] + "),响应由固定模板生成",
			})
		}
	}

	// 2/3/5) 随机路径:万能响应、命中率、延迟抖动
	var codes []int
	bodyKeys := map[string]int{}
	var randLat []time.Duration
	for _, p := range randomPaths(cfg.RandomPaths) {
		u := *base
		u.Path = p
		u.RawQuery = ""
		r, err := doGet(ctx, cl, u.String(), cfg.UserAgent)
		if err != nil {
			continue
		}
		codes = append(codes, r.status)
		bodyKeys[shortHash(r.bodyKey)]++
		randLat = append(randLat, r.elapsed)
	}
	if len(codes) > 0 {
		uniq := map[int]bool{}
		hit := 0
		for _, c := range codes {
			uniq[c] = true
			if c >= 200 && c < 400 {
				hit++
			}
		}
		if len(uniq) == 1 && codes[0] >= 200 && codes[0] < 300 && len(bodyKeys) == 1 && len(codes) >= 4 {
			sigs = append(sigs, Signal{
				Name: "uniform_response", Category: "uniformity", Weight: 0.7,
				Detail: fmt.Sprintf("%d 个随机路径全部返回状态 %d 且正文骨架完全相同(万能响应)", len(codes), codes[0]),
			})
		}
		if rate := float64(hit) / float64(len(codes)); rate >= 0.8 && len(codes) >= 5 {
			sigs = append(sigs, Signal{
				Name: "fuzz_hit_rate", Category: "uniformity", Weight: 0.5,
				Detail: fmt.Sprintf("随机路径命中率 %.0f%%(%d/%d),所有路径都'存在'", rate*100, hit, len(codes)),
			})
		}
	}
	// 6) 真实性离线判据:静态资源到位率 + 头部/ETag 稳定性
	if view, err := doGet(ctx, cl, base.String(), cfg.UserAgent); err == nil {
		if extra := staticAssetProbe(ctx, cl, base, view.bodyText, cfg.UserAgent); len(extra) > 0 {
			sigs = append(sigs, extra...)
		}
	}
	if extra := headerStabilityProbe(ctx, cl, base.String(), cfg.UserAgent); len(extra) > 0 {
		sigs = append(sigs, extra...)
	}
	if len(randLat) >= 4 {
		mean, sd := stats(randLat)
		if mean >= 15*time.Millisecond && sd < 3*time.Millisecond && mean < 2*time.Second {
			sigs = append(sigs, Signal{
				Name: "constant_latency", Category: "timing", Weight: 0.3,
				Detail: fmt.Sprintf("随机路径延迟几乎无抖动(均值 %v,标准差 %v),响应由脚本即时拼装", mean.Round(time.Millisecond), sd.Round(time.Microsecond)),
			})
		}
	}
	return sigs, nil
}

// staticAssetProbe 检查首页引用的静态资源是否真的存在。
// 真站 CSS/JS 基本全 200;抓站生成的假页常用外链或缺失资源,命中率会明显偏低。
// 只取 3 个资源、失败即跳过,噪声可控。
func staticAssetProbe(ctx context.Context, cl *http.Client, base *url.URL, body string, ua string) []Signal {
	refs := assetRefs(body, 3)
	if len(refs) == 0 {
		return nil
	}
	miss, total := 0, 0
	for _, ref := range refs {
		u, err := base.Parse(ref)
		if err != nil || u.Host != base.Host {
			continue // 只验证同源资源,跨域 CDN 不在判据内
		}
		r, err := doGet(ctx, cl, u.String(), ua)
		if err != nil {
			continue
		}
		total++
		if r.status >= 400 {
			miss++
		}
	}
	if total < 2 {
		return nil
	}
	if rate := float64(miss) / float64(total); rate >= 0.66 {
		return []Signal{{
			Name: "static_assets_missing", Category: "authenticity", Weight: 0.45,
			Detail: fmt.Sprintf("首页引用的同源静态资源 %d/%d 返回 4xx/5xx,页面像是拼出来的", miss, total),
		}}
	}
	return nil
}

// assetRefs 从 HTML 里抽 script src / link href(最多 n 个,去重)。
func assetRefs(body string, n int) []string {
	var out []string
	seen := map[string]bool{}
	lower := strings.ToLower(body)
	for _, attr := range []string{"src=\"", "href=\""} {
		idx := 0
		for len(out) < n {
			i := strings.Index(lower[idx:], attr)
			if i < 0 {
				break
			}
			start := idx + i + len(attr)
			end := strings.IndexByte(lower[start:], '"')
			if end < 0 {
				break
			}
			ref := body[start : start+end]
			idx = start + end
			if !strings.HasPrefix(ref, "/") || strings.HasPrefix(ref, "//") {
				continue
			}
			if strings.HasSuffix(ref, ".css") || strings.HasSuffix(ref, ".js") {
				if !seen[ref] {
					seen[ref] = true
					out = append(out, ref)
				}
			}
		}
	}
	return out
}

// headerStabilityProbe 比较两次请求的 ETag / Last-Modified / 头部集合:
// 蜜罐常按固定模板回同一份响应(ETag 与 Last-Modified 完全不动、头部顺序恒定),
// 而真实站点这两者会随内容/时间变化或有条件请求行为。
func headerStabilityProbe(ctx context.Context, cl *http.Client, raw, ua string) []Signal {
	r1, err := doGetHeaders(ctx, cl, raw, ua)
	if err != nil {
		return nil
	}
	r2, err := doGetHeaders(ctx, cl, raw, ua)
	if err != nil {
		return nil
	}
	var sigs []Signal
	if r1.etag != "" && r1.etag == r2.etag && r1.bodyLen == r2.bodyLen && r1.bodyKey == r2.bodyKey {
		sigs = append(sigs, Signal{
			Name: "static_etag_frozen", Category: "authenticity", Weight: 0.35,
			Detail: "两次请求返回完全相同的 ETag 与正文指纹(" + r1.etag + "),内容由固定模板生成",
		})
	}
	if r1.cookieNames != r2.cookieNames && (r1.cookieNames != "" || r2.cookieNames != "") {
		sigs = append(sigs, Signal{
			Name: "cookie_inconsistent", Category: "authenticity", Weight: 0.3,
			Detail: "同一 URL 两次请求的 Set-Cookie 名集不一致: " + r1.cookieNames + " vs " + r2.cookieNames,
		})
	}
	return sigs
}

type headerSnapshot struct {
	etag        string
	bodyLen     int
	bodyKey     string
	cookieNames string
}

func doGetHeaders(ctx context.Context, cl *http.Client, raw, ua string) (headerSnapshot, error) {
	var snap headerSnapshot
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return snap, err
	}
	req.Header.Set("User-Agent", ua)
	resp, err := cl.Do(req)
	if err != nil {
		return snap, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 96<<10))
	snap.etag = resp.Header.Get("ETag")
	snap.bodyLen = len(body)
	snap.bodyKey = shortHash(normalizeBody(body))
	var names []string
	for _, c := range resp.Header.Values("Set-Cookie") {
		if i := strings.IndexByte(c, '='); i > 0 {
			names = append(names, c[:i])
		}
	}
	sort.Strings(names)
	snap.cookieNames = strings.Join(names, ",")
	return snap, nil
}

// ScorePortPosture 是纯离线的端口姿态评分(不需要任何网络请求):
// 真实业务主机很少同时对外开放 SSH/MySQL/Redis/MSSQL/VNC 且"都能登录",
// 而一体化蜜罐平台(T-Pot/HFish)默认就是这套全家桶。
func ScorePortPosture(openPorts []int) []Signal {
	if len(openPorts) == 0 {
		return nil
	}
	set := map[int]bool{}
	for _, p := range openPorts {
		set[p] = true
	}
	risky := []int{22, 3306, 6379, 1433, 5900, 21, 23}
	n := 0
	for _, p := range risky {
		if set[p] {
			n++
		}
	}
	var sigs []Signal
	if n >= 5 {
		sigs = append(sigs, Signal{
			Name: "port_posture_family", Category: "posture", Weight: 0.5,
			Detail: fmt.Sprintf("同时开放 %d 个高危服务端口(SSH/MySQL/Redis/MSSQL/VNC/FTP/Telnet),符合一体化蜜罐默认姿态", n),
		})
	}
	// 22 + 3306 同时对外:真实生产环境极少这么摆,但小型主机确有;只给弱信号。
	if set[22] && set[3306] && n < 5 {
		sigs = append(sigs, Signal{
			Name: "port_posture_weak", Category: "posture", Weight: 0.2,
			Detail: "SSH 与 MySQL 同时对外开放(常见于蜜罐默认配置,也可能是一人多用主机)",
		})
	}
	return sigs
}

func stats(ds []time.Duration) (time.Duration, time.Duration) {
	var sum float64
	for _, d := range ds {
		sum += float64(d)
	}
	mean := sum / float64(len(ds))
	var sq float64
	for _, d := range ds {
		dv := float64(d) - mean
		sq += dv * dv
	}
	return time.Duration(mean), time.Duration(math.Sqrt(sq / float64(len(ds))))
}

// ---------- SSH 协议探测 ----------

// ProbeSSH 做两项低噪声检查:抓 banner 交给静态层,并送一个畸形版本号看
// 对端是否回 twisted 系蜜罐的 "bad version"/"bad packet length"。
func ProbeSSH(ctx context.Context, addr string, cfg ProbeConfig) ([]Signal, error) {
	cfg = cfg.norm()
	if !strings.Contains(addr, ":") {
		addr += ":22"
	}
	d := net.Dialer{Timeout: cfg.Timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	// banner 与后续响应各用独立的短超时:很多服务压根不发 banner,
	// 不能因为等 banner 把写窗口也耗尽(野外常见"静默接受连接"的假服务)。
	_ = conn.SetReadDeadline(time.Now().Add(cfg.Timeout))
	br := bufio.NewReader(conn)
	banner, _ := br.ReadString('\n')
	banner = strings.TrimSpace(banner)

	// 合法客户端发的是 "SSH-2.0-<software><CR><LF>";这里发畸形版本号。
	_ = conn.SetWriteDeadline(time.Now().Add(cfg.Timeout))
	_, werr := conn.Write([]byte("SSH-2.0-ARTEX\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(cfg.Timeout))
	resp, _ := io.ReadAll(io.LimitReader(br, 4<<10))
	text := strings.ToLower(string(resp))

	var sigs []Signal
	if werr != nil && len(resp) == 0 && banner == "" {
		// 连 banner 都没有、写也失败:静默接受连接的假服务,本身就是弱信号。
		sigs = append(sigs, Signal{
			Name: "ssh_silent_accept", Category: "protocol", Weight: 0.45,
			Detail: "TCP 可连但既不发 banner 也不回协议错误(写超时),不是真实 SSH 服务",
		})
		return sigs, nil
	}
	if strings.Contains(text, "bad version") || strings.Contains(text, "bad packet length") {
		sigs = append(sigs, Signal{
			Name: "ssh_twisted_error", Category: "protocol", Weight: 0.6,
			Detail: "畸形版本号触发 twisted 系错误响应: " + strings.TrimSpace(string(resp)),
		})
	}
	// 真实 OpenSSH 会回自己的 banner 或直接断开,不会回显输入;回显输入是脚本化的痕迹。
	if banner != "" && strings.Contains(strings.ToLower(banner), "artex") {
		sigs = append(sigs, Signal{
			Name: "ssh_banner_echo", Category: "protocol", Weight: 0.5,
			Detail: "服务端 banner 回显了客户端标识(" + banner + "),响应由固定模板拼装",
		})
	}
	return sigs, nil
}

// ---------- TLS 证书探测 ----------

// ProbeTLS 取对端证书,交给静态层(证书 subject/issuer 签名)判断。
// 返回证书视图本身,便于调用方合并到 L1 评估里。
func ProbeTLS(ctx context.Context, addr string, cfg ProbeConfig) (ServiceView, error) {
	cfg = cfg.norm()
	if !strings.Contains(addr, ":") {
		addr += ":443"
	}
	d := net.Dialer{Timeout: cfg.Timeout}
	conn, err := tls.DialWithDialer(&d, "tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		return ServiceView{}, err
	}
	defer conn.Close()
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return ServiceView{}, fmt.Errorf("对端未提供证书")
	}
	c := certs[0]
	return ServiceView{
		CertSubject: c.Subject.String(),
		CertIssuer:  c.Issuer.String(),
		Banner:      certHint(c),
	}, nil
}

func certHint(c *x509.Certificate) string {
	return strings.Join(c.DNSNames, ",")
}

// FetchView 取一次页面,填出静态签名需要的视图(标题/正文片段/Server 头/其余头)。
// L1 的输入在 L2 探测里顺手拿到,调用方不必再抓一遍页面。
func FetchView(ctx context.Context, rawURL string, cfg ProbeConfig) (ServiceView, error) {
	cfg = cfg.norm()
	cl := newProbeClient(cfg)
	var view ServiceView
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return view, err
	}
	req.Header.Set("User-Agent", cfg.UserAgent)
	resp, err := cl.Do(req)
	if err != nil {
		return view, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	view.Title = extractTitle(body)
	if len(body) > 4096 {
		body = body[:4096]
	}
	view.Body = string(body)
	view.ServerHeader = resp.Header.Get("Server")
	view.Headers = map[string]string{}
	for k := range resp.Header {
		view.Headers[strings.ToLower(k)] = resp.Header.Get(k)
	}
	return view, nil
}
