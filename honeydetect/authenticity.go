package honeydetect

// 业务真实性评分("正向确证"):不证明"它是不是蜜罐",而证明"它是不是真实业务"。
//
// 为什么需要这一层:高交互蜜罐能克隆系统,但克隆不了互联网生态——域名注册史、
// 证书透明度日志、历史快照、搜索收录。这些对蜜罐是"造不出来的历史"。
//
// 设计约束:
//   - 全部免费源,不需要任何 API key(whois:43 / crt.sh / web.archive.org);
//   - 任一源失败不影响其它源,拿不到的证据按 0 计(不猜);
//   - 只对域名生效:IP 目标没有这些证据,直接跳过(返回空输入,分数 0、
//     且证据里注明"IP 目标无生态证据,不可据此判定")。
//
// 判定口径与蜜罐状态互补:
//   authenticity 高  → 可以进入"阶梯投入"的下一级;
//   authenticity 低  → 即使没有任何蜜罐信号,也按 suspected 对待(降级交互)。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// AuthenticityInput 是一次真实性评估的输入。未知字段用 -1 表示。
type AuthenticityInput struct {
	Domain           string
	WhoisAgeDays     int // 域名注册至今的天数
	CTCertCount      int // 证书透明度日志里的证书条数(去重近似)
	CTFirstYear      int // 最早一张证书的年份(0=未知)
	WaybackFirstYear int // 最早快照年份(0=未知)
	SearchHits       int // 搜索引擎收录数(需 key,默认 -1 未知)
}

// ScoreAuthenticity 把生态证据折算成 0-1 的真实性分,并给出证据说明。
//
// 权重设计(总和上限 1.0):
//
//	域名年龄 ≥365d +0.30 / ≥90d +0.15
//	证书历史 ≥10 张 +0.25 / ≥3 张 +0.12
//	历史快照 ≥2 年前 +0.25 / 有 1 年以上 +0.15
//	搜索收录 ≥100 条 +0.20 / ≥10 条 +0.10
//
// 为什么这样配:域名年龄与历史快照是"时间成本",蜜罐组织方最不愿意付;
// 证书历史反映业务连续性;搜索收录反映外部世界对它的引用。
func ScoreAuthenticity(in AuthenticityInput) (float64, []string) {
	if strings.TrimSpace(in.Domain) == "" {
		return 0, []string{"无域名:IP 目标没有生态证据,不可据此判定"}
	}
	var score float64
	var ev []string

	switch {
	case in.WhoisAgeDays >= 365:
		score += 0.30
		ev = append(ev, fmt.Sprintf("域名已注册 %d 天(+0.30)", in.WhoisAgeDays))
	case in.WhoisAgeDays >= 90:
		score += 0.15
		ev = append(ev, fmt.Sprintf("域名已注册 %d 天(+0.15)", in.WhoisAgeDays))
	case in.WhoisAgeDays >= 0:
		ev = append(ev, fmt.Sprintf("域名注册仅 %d 天(无加分,新注册常见于演练)", in.WhoisAgeDays))
	}

	switch {
	case in.CTCertCount >= 10:
		score += 0.25
		ev = append(ev, fmt.Sprintf("CT 日志 %d 张证书(+0.25)", in.CTCertCount))
	case in.CTCertCount >= 3:
		score += 0.12
		ev = append(ev, fmt.Sprintf("CT 日志 %d 张证书(+0.12)", in.CTCertCount))
	case in.CTCertCount > 0:
		ev = append(ev, fmt.Sprintf("CT 日志仅 %d 张证书(无加分)", in.CTCertCount))
	}

	curYear := time.Now().Year()
	if in.WaybackFirstYear > 0 {
		age := curYear - in.WaybackFirstYear
		switch {
		case age >= 2:
			score += 0.25
			ev = append(ev, fmt.Sprintf("最早快照 %d 年(+0.25)", in.WaybackFirstYear))
		case age >= 1:
			score += 0.15
			ev = append(ev, fmt.Sprintf("最早快照 %d 年(+0.15)", in.WaybackFirstYear))
		default:
			ev = append(ev, fmt.Sprintf("最早快照 %d 年(无加分)", in.WaybackFirstYear))
		}
	}

	switch {
	case in.SearchHits >= 100:
		score += 0.20
		ev = append(ev, fmt.Sprintf("搜索收录 %d 条(+0.20)", in.SearchHits))
	case in.SearchHits >= 10:
		score += 0.10
		ev = append(ev, fmt.Sprintf("搜索收录 %d 条(+0.10)", in.SearchHits))
	}

	if score > 1 {
		score = 1
	}
	sort.SliceStable(ev, func(i, j int) bool { return false }) // 保持录入顺序,便于阅读
	return score, ev
}

// AuthenticityVerdict 把分数折成处置建议(与蜜罐状态互补使用)。
func AuthenticityVerdict(score float64, hasSignal bool) string {
	switch {
	case score >= 0.6:
		return "真实业务证据充分:可按阶梯投入推进"
	case score >= 0.3:
		if hasSignal {
			return "真实性中等且有蜜罐信号:保持降级交互,不升级投入"
		}
		return "真实性中等:可继续侦察,高价值动作前再补证据"
	default:
		if hasSignal {
			return "真实性低 + 有蜜罐信号:按 suspected 以上处置,不升级投入"
		}
		return "真实性低(无历史/无生态):按 suspected 对待,只做被动只读"
	}
}

// ---------- 免费数据源采集 ----------

// authenticityUA 是生态查询统一使用的 UA。
// 实测:Go 默认空 UA 打 archive.org 会拿到 HTTP 498 + 404 页(curl 带 UA 才是 200),
// crt.sh 对空 UA 也更容易 502——所以三个源都必须带 UA。
const authenticityUA = "ARTEX-authenticity/0.4 (+honeypot-verdict)"

func newAuthClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout}
}

func authGet(ctx context.Context, cl *http.Client, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", authenticityUA)
	req.Header.Set("Accept", "application/json,text/plain,*/*")
	return cl.Do(req)
}

// CollectAuthenticity 并发抓取三个免费源,任一失败只少一项证据。
func CollectAuthenticity(ctx context.Context, domain string, timeout time.Duration) AuthenticityInput {
	in := AuthenticityInput{Domain: domain, WhoisAgeDays: -1, SearchHits: -1}
	if in.Domain == "" {
		return in
	}
	if timeout <= 0 {
		timeout = 8 * time.Second
	}

	type res struct {
		kind string
		in   AuthenticityInput
	}
	ch := make(chan res, 3)
	go func() {
		var x AuthenticityInput
		x.WhoisAgeDays = whoisAgeDays(ctx, domain, timeout)
		ch <- res{"whois", x}
	}()
	go func() {
		var x AuthenticityInput
		x.CTCertCount, x.CTFirstYear = ctHistory(ctx, domain, timeout)
		ch <- res{"ct", x}
	}()
	go func() {
		var x AuthenticityInput
		x.WaybackFirstYear = waybackFirstYear(ctx, domain, timeout)
		ch <- res{"wayback", x}
	}()

	deadline := time.After(timeout * 2)
	for i := 0; i < 3; i++ {
		select {
		case r := <-ch:
			switch r.kind {
			case "whois":
				if r.in.WhoisAgeDays >= 0 {
					in.WhoisAgeDays = r.in.WhoisAgeDays
				}
			case "ct":
				in.CTCertCount, in.CTFirstYear = r.in.CTCertCount, r.in.CTFirstYear
			case "wayback":
				in.WaybackFirstYear = r.in.WaybackFirstYear
			}
		case <-deadline:
			return in
		}
	}
	return in
}

var (
	reCreated = regexp.MustCompile(`(?im)^\s*(?:creation date|created|registered on|registration time|domain registration date)\s*:\s*([0-9]{4}-[0-9]{2}-[0-9]{2}|[0-9]{8}|[0-9]{2}\.[0-9]{2}\.[0-9]{4})`)
	reRefer   = regexp.MustCompile(`(?im)^\s*(?:refer|whois)\s*:\s*(\S+)`)
)

// whoisAgeDays 走 43 端口原生 whois(无 API key)。先问 IANA 拿权威服务器,
// 再向权威服务器取 Creation Date。解析失败返回 -1。
func whoisAgeDays(ctx context.Context, domain string, timeout time.Duration) int {
	iana := whoisQuery(ctx, "whois.iana.org:43", domain, timeout)
	server := "whois.verisign-grs.com:43"
	if m := reRefer.FindStringSubmatch(iana); len(m) == 2 && strings.Contains(m[1], ".") {
		server = m[1] + ":43"
	}
	text := whoisQuery(ctx, server, domain, timeout)
	if text == "" {
		return -1
	}
	m := reCreated.FindStringSubmatch(text)
	if len(m) != 2 {
		return -1
	}
	t, ok := parseWhoisDate(m[1])
	if !ok {
		return -1
	}
	days := int(time.Since(t).Hours() / 24)
	if days < 0 {
		return -1
	}
	return days
}

func parseWhoisDate(s string) (time.Time, bool) {
	layouts := []string{"2006-01-02", "20060102", "02.01.2006", "2006.01.02"}
	for _, l := range layouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func whoisQuery(ctx context.Context, addr, q string, timeout time.Duration) string {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if _, err := conn.Write([]byte(q + "\r\n")); err != nil {
		return ""
	}
	body, _ := io.ReadAll(io.LimitReader(conn, 256<<10))
	return string(body)
}

// ctHistory 用 crt.sh 的公开 JSON 接口取证书条数与最早年份(免 key)。
// crt.sh 经常 502/超时,所以:重试一次 + 流式解码(大域名响应可达数十 MB)+ 上限截断。
func ctHistory(ctx context.Context, domain string, timeout time.Duration) (count, firstYear int) {
	urls := []string{
		"https://crt.sh/?q=%25." + url.QueryEscape(domain) + "&output=json",
		"https://crt.sh/?Identity=%25." + url.QueryEscape(domain) + "&output=json",
	}
	for attempt := 0; attempt < 2; attempt++ {
		for _, u := range urls {
			if c, y := ctQuery(ctx, u, timeout); c > 0 {
				return c, y
			}
		}
		select {
		case <-ctx.Done():
			return 0, 0
		case <-time.After(time.Second):
		}
	}
	return 0, 0
}

func ctQuery(ctx context.Context, u string, timeout time.Duration) (count, firstYear int) {
	cl := newAuthClient(timeout)
	resp, err := authGet(ctx, cl, u)
	if err != nil {
		return 0, 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, 0
	}
	// 流式解码:顶层是数组,逐条读,避免把几十 MB 全读进内存。
	dec := json.NewDecoder(io.LimitReader(resp.Body, 64<<20))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return 0, 0
	}
	const maxEntries = 4000
	for dec.More() && count < maxEntries {
		var row struct {
			NotBefore string `json:"not_before"`
		}
		if err := dec.Decode(&row); err != nil {
			break
		}
		count++
		if len(row.NotBefore) >= 4 {
			if y, err := strconv.Atoi(row.NotBefore[:4]); err == nil && y > 1990 {
				if firstYear == 0 || y < firstYear {
					firstYear = y
				}
			}
		}
	}
	return count, firstYear
}

// waybackFirstYear 问 archive.org 的最早快照(CDX 接口,免 key,取首条时间戳)。
func waybackFirstYear(ctx context.Context, domain string, timeout time.Duration) int {
	cl := newAuthClient(timeout)
	var body []byte
	for _, scheme := range []string{"https", "http"} {
		u := scheme + "://web.archive.org/cdx/search/cdx?url=" + url.QueryEscape(domain) +
			"&output=json&limit=1&fl=timestamp&filter=statuscode:200"
		resp, err := authGet(ctx, cl, u)
		if err != nil {
			continue
		}
		if resp.StatusCode == 200 {
			body, _ = io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		}
		resp.Body.Close()
		if len(body) > 0 {
			break
		}
	}
	if len(body) == 0 {
		return 0
	}
	var rows [][]string
	if json.Unmarshal(body, &rows) != nil || len(rows) < 2 || len(rows[1]) == 0 {
		return 0
	}
	ts := rows[1][0]
	if len(ts) >= 4 {
		if y, err := strconv.Atoi(ts[:4]); err == nil && y > 1990 {
			return y
		}
	}
	return 0
}

// DomainFromURL 取出可做生态查询的域名;IP/localhost 返回空(没有生态证据)。
func DomainFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	h := u.Hostname()
	if h == "" || net.ParseIP(h) != nil || !strings.Contains(h, ".") {
		return ""
	}
	if strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".lan") {
		return ""
	}
	// 去掉 www 前缀:whois/CT 用根域更有意义
	h = strings.TrimPrefix(h, "www.")
	return h
}

// CTNames 取证书透明度日志里的域名(去重,最多 limit 个)。
// 与 ctHistory 共用同一个 crt.sh 接口,但这里要的是 name_value 明细。
func CTNames(ctx context.Context, domain string, timeout time.Duration, limit int) ([]string, error) {
	u := "https://crt.sh/?q=%25." + url.QueryEscape(domain) + "&output=json"
	cl := newAuthClient(timeout)
	resp, err := authGet(ctx, cl, u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("crt.sh 返回 %d", resp.StatusCode)
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 32<<20))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return nil, fmt.Errorf("crt.sh 响应格式异常")
	}
	if limit <= 0 {
		limit = 40
	}
	seen := map[string]bool{}
	var out []string
	for dec.More() && len(out) < limit {
		var row struct {
			NameValue  string `json:"name_value"`
			CommonName string `json:"common_name"`
		}
		if err := dec.Decode(&row); err != nil {
			break
		}
		for _, n := range append(strings.Split(row.NameValue, "\n"), row.CommonName) {
			n = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n), "*."))
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	return out, nil
}
