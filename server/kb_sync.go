package server

// kb_sync.go — 多台 ARTEX 之间的知识库同步。
//
// 场景：你手上有几台 ARTEX（本机、客户环境、自己的服务器），在一台上验证出来的
// POC 想让另外两台也能 kb_search 到。原来只能靠手工导出 JSON 再上传，很笨。
//
// 设计：对等同步，没有中心节点。
//   每台机器维护一份「知识源」清单（别的 ARTEX 的地址 + token），
//   点一次同步就依次拉取、按 code 合并进本地库。
//
//   想让 195 当主库：195 不配任何源，其他机器配它一条。
//   想让三台全对等：每台都配另外两台。
//   同一套实现，只是配置不同 —— 不做「主/从」角色区分，避免运维时要记谁是主。
//
// 为什么不做定时：POC 不是实时数据，一周同步几次足够；定时同步会引入
// 「两边同时改同一条谁赢」的调试面，等用顺了再加。

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	urlpkg "net/url"
	"strings"
	"time"

	"github.com/Autumn-27/artex/kb"
)

const (
	// settingKBSources 存知识源清单（JSON 数组）。跟其他配置一样落在 settings 表，
	// 不新开一张表 —— 这份数据是「一小撮配置」，不是业务实体。
	settingKBSources = "kb_sources"

	// kbSyncSourceTimeout 是拉单个源的总超时。知识库正文可能几十 MB，给宽一点。
	kbSyncSourceTimeout = 3 * time.Minute

	// kbSyncMaxBody 单次拉取的响应体上限。ExportBundle 带正文时通常几十 MB，
	// 留到 256 MB 兜底，防止某个源返回异常大的响应把内存吃光。
	kbSyncMaxBody = 256 << 20
)

// kbsource 是一个远程知识源。
type kbsource struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	URL        string `json:"url"`     // 例如 http://195.72.188.127:8787
	Token      string `json:"token"`   // 对端的 JWT（登录后拿到的那个）
	Enabled    bool   `json:"enabled"`
	LastSyncAt string `json:"last_sync_at,omitempty"` // RFC3339；下次增量拉取的起点
	// LastResult 是上次同步的结果摘要，给界面直接看，不用翻日志。
	LastResult string `json:"last_result,omitempty"`
	// Insecure 允许自签证书（对端用 https 且证书是自签时）。
	Insecure bool `json:"insecure,omitempty"`

	// GatePath / GateToken 对端启用了伪装门控时必填。
	// 监听 0.0.0.0 的实例默认开门控：拿不到 cookie 时 /api/kb/export 会返回
	// 伪装页（那是个 HTML），同步就会报「响应不是知识库导出格式」。
	// 填上对端的门控路径与口令后，同步前会先过一次门控拿 cookie。
	GatePath  string `json:"gate_path,omitempty"`
	GateToken string `json:"gate_token,omitempty"`
}

// kbSyncSourceResult 是单个源的同步结果。
type kbSyncSourceResult struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	Fetched int    `json:"fetched"` // 拉回来多少条
	Created int    `json:"created"`
	Updated int    `json:"updated"`
	Skipped int    `json:"skipped"`
	Failed  int    `json:"failed"`
	Errors  []string `json:"errors,omitempty"`
	// NextSince 是本次同步后应记录的增量起点（对端的 exported_at）。
	NextSince string `json:"next_since,omitempty"`
	// SelfTarget 表示这个源的地址指向本机（同步自己，不会有新数据）。
	SelfTarget bool `json:"self_target,omitempty"`
}

// loadKBSources 读知识源清单。空/损坏都返回空列表，不让配置出错把页面打挂。
func (s *Server) loadKBSources() []kbsource {
	raw, _, _ := s.m.pg.GetSetting(settingKBSources)
	if strings.TrimSpace(raw) == "" {
		return []kbsource{}
	}
	var out []kbsource
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []kbsource{}
	}
	return out
}

// saveKBSources 写回知识源清单。
func (s *Server) saveKBSources(list []kbsource) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.m.pg.SetSetting(settingKBSources, string(b))
}

// kbListSources GET /api/kb/sources —— 列知识源（token 打码）。
func (s *Server) kbListSources(w http.ResponseWriter, r *http.Request) {
	list := s.loadKBSources()
	// token 不回明文：界面上只需要知道「配没配」，改的时候重新填即可。
	for i := range list {
		if list[i].Token != "" {
			list[i].Token = maskToken(list[i].Token)
		}
	}
	writeJSON(w, 200, map[string]any{"sources": list})
}

// kbSaveSources POST /api/kb/sources —— 整体覆盖保存（前端拿全量提交，简单可靠）。
//
// 为什么用「整体覆盖」而不是逐条 CRUD：这条配置就是一个几十项的数组，
// 前端本来就是列表编辑，逐条增删改要维护 id 一致性，而全量提交天然幂等。
// token 传空表示「保持原值」—— 因为读取时是打码的，用户不改就不该被清空。
func (s *Server) kbSaveSources(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Sources []kbsource `json:"sources"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	old := s.loadKBSources()
	oldToken := map[string]string{}
	for _, o := range old {
		oldToken[o.ID] = o.Token
	}

	seen := map[string]bool{}
	var selfWarnings []string // 哪些源填的是本机地址（保存时提醒，不拦）
	for i := range req.Sources {
		src := &req.Sources[i]
		src.Name = strings.TrimSpace(src.Name)
		src.URL = strings.TrimRight(strings.TrimSpace(src.URL), "/")
		if src.URL == "" {
			writeErr(w, 400, fmt.Sprintf("第 %d 个知识源缺少地址", i+1))
			return
		}
		if !strings.HasPrefix(src.URL, "http://") && !strings.HasPrefix(src.URL, "https://") {
			writeErr(w, 400, fmt.Sprintf("第 %d 个知识源地址必须以 http:// 或 https:// 开头", i+1))
			return
		}
		// 本机地址（127.0.0.1 / localhost）允许保存，但要提醒。
		//
		// 为什么不再拒绝：同步自己的地址是有正当用途的 —— 验证分享 token 链路、
		// 一台机器上跑两个实例互测、或者只是想看看「拉取 N 条全部跳过」长什么样。
		// 拦死等于把测试路径也堵了。
		//
		// 但也得说清楚：同步自己不会带来任何新数据，条目全是「已存在 → 跳过」。
		// 用户看到「拉取 650 跳过 650」时不该以为是 bug。
		//
		// 标记落在一个内部字段上（不落库），供 kbSync 汇报时用。
		if isSelfKBUrl(src.URL) {
			selfWarnings = append(selfWarnings, src.Name)
		}
		if src.ID == "" {
			src.ID = fmt.Sprintf("src-%d", time.Now().UnixNano())
		}
		if seen[src.ID] {
			writeErr(w, 400, fmt.Sprintf("知识源 id 重复: %s", src.ID))
			return
		}
		seen[src.ID] = true
		// 打码值（含 *）或空 → 沿用旧 token
		if src.Token == "" || strings.Contains(src.Token, "*") {
			src.Token = oldToken[src.ID]
		}
		if src.Name == "" {
			src.Name = src.URL
		}
	}

	if err := s.saveKBSources(req.Sources); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	resp := map[string]any{"ok": true, "count": len(req.Sources)}
	if len(selfWarnings) > 0 {
		resp["self_sources"] = selfWarnings
		resp["warning"] = fmt.Sprintf(
			"注意：%s 填的是本机地址。保存没问题，可以验证 token 链路，"+
				"但同步自己不会有新增（条目全已存在，只会走一遍内容更新）。"+
				"真要拉数据请填对方的地址。",
			strings.Join(selfWarnings, "、"))
	}
	writeJSON(w, 200, resp)
}

// kbSync POST /api/kb/sync —— 依次拉取所有启用的知识源并合并。
//
// 同步语义（见 kb.ImportOptions.ProtectLocal）：
//   本地没有的条目 → 完整插入
//   本地已有的    → 更新内容字段，但保留本地 verified / verified_note / hit_count / used_on
//
// 返回每个源各自的统计，单个源失败不影响其他源。
func (s *Server) kbSync(w http.ResponseWriter, r *http.Request) {
	if s.kb == nil {
		writeErr(w, 503, "知识库未启用")
		return
	}
	list := s.loadKBSources()
	if len(list) == 0 {
		writeJSON(w, 200, map[string]any{"ok": true, "results": []kbSyncSourceResult{}, "message": "还没有配置知识源"})
		return
	}

	var body struct {
		// IDs 非空时只同步这些源（界面上单个源点「同步」用）。
		IDs []string `json:"ids"`
		// Full=true 忽略 last_sync_at 做全量拉取（怀疑增量漏了东西时用）。
		Full bool `json:"full"`
	}
	_ = decode(r, &body)
	only := map[string]bool{}
	for _, id := range body.IDs {
		only[id] = true
	}

	results := make([]kbSyncSourceResult, 0, len(list))
	changed := false
	for i := range list {
		src := &list[i]
		if !src.Enabled {
			continue
		}
		if len(only) > 0 && !only[src.ID] {
			continue
		}
		res := s.syncOneKBSource(src, body.Full)
		results = append(results, res)
		// 把结果写回源清单，界面下次打开能直接看到
		if res.OK {
			src.LastSyncAt = res.NextSince
			src.LastResult = fmt.Sprintf("新增 %d · 更新 %d · 跳过 %d · 失败 %d",
				res.Created, res.Updated, res.Skipped, res.Failed)
		} else {
			src.LastResult = "失败: " + res.Error
		}
		changed = true
	}
	if changed {
		_ = s.saveKBSources(list)
	}

	total := kbSyncSourceResult{}
	for _, r := range results {
		total.Fetched += r.Fetched
		total.Created += r.Created
		total.Updated += r.Updated
		total.Skipped += r.Skipped
		total.Failed += r.Failed
	}
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"results": results,
		"total":   total,
	})
}

// syncOneKBSource 拉一个源并合并。错误就地转成 result.Error，不往上抛 ——
// 多源同步里一个源挂了不该让整次同步失败。
func (s *Server) syncOneKBSource(src *kbsource, full bool) kbSyncSourceResult {
	res := kbSyncSourceResult{ID: src.ID, Name: src.Name}

	// 本地知识库为空时强制全量。
	//
	// 为什么：last_sync_at 是「上次拉到哪里」的游标，但它没考虑「本地数据被清空」
	// 这种情况。用户删库后 last_sync_at 还停在旧时间，对端按 updated_at 过滤后
	// 认为没有新条目 —— 于是「拉取 0」，本地永远是空的，除非手工勾 full。
	// 这是个死循环：越同步越空。
	// 判据用本地条数而不是别的标志位：删库后任何一次同步都该把数据补回来，
	// 不管上次是什么时候同步的。
	if !full {
		if st, err := s.kb.Stats(); err == nil && st.Total == 0 {
			full = true
		}
	}

	url := src.URL + "/api/kb/export?download=0&content=1"
	if !full && src.LastSyncAt != "" {
		url += "&since=" + src.LastSyncAt
	}

	client := &http.Client{Timeout: kbSyncSourceTimeout}
	if src.Insecure {
		// 对端用自签证书时（常见于内网 https），允许跳过校验。
		// 这是显式配置项，不是默认放宽。
		client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}
	}

	// 对端开了伪装门控：先过一次口令拿签名 cookie，再带着它去拉导出。
	// 没配 gate 就直接拉（对端 loopback 监听或已关门的场景）。
	var gateCookie *http.Cookie
	if src.GatePath != "" && src.GateToken != "" {
		form := urlpkg.Values{"password": {src.GateToken}}
		greq, gerr := http.NewRequest(http.MethodPost, src.URL+src.GatePath, strings.NewReader(form.Encode()))
		if gerr == nil {
			greq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			// 门控成功时返回 302/303 到 "/" 并下发 cookie。必须不跟随跳转，
			// 否则拿到的是跳转后那个页面的响应头，里面没有 Set-Cookie。
			gclient := &http.Client{
				Timeout:       kbSyncSourceTimeout,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
				Transport:     client.Transport,
			}
			if gresp, gerr := gclient.Do(greq); gerr == nil {
				// 门控的 cookie 名是固定的 artex_gate；不能用"名字里带 gate"来判断——
				// 服务器下发的是 HttpOnly cookie，某些实现里 cookies 里拿到的名字
				// 大小写/编码不同，按包含匹配会漏掉，于是永远带着空 cookie 去拉导出。
				for _, ck := range gresp.Cookies() {
					if ck.Name == gateCookieName || strings.Contains(strings.ToLower(ck.Name), "gate") {
						gateCookie = ck
					}
				}
				gresp.Body.Close()
			}
		}
		if gateCookie == nil {
			res.Error = "对端门控口令校验失败（检查 gate_path / gate_token）"
			return res
		}
	}

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		res.Error = "构造请求失败: " + err.Error()
		return res
	}
	if src.Token != "" {
		req.Header.Set("Authorization", "Bearer "+src.Token)
	}
	if gateCookie != nil {
		req.AddCookie(gateCookie)
	}

	resp, err := client.Do(req)
	if err != nil {
		res.Error = "连接失败: " + err.Error()
		return res
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		res.Error = fmt.Sprintf("对端返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
		return res
	}

	// 先看有没有超限（ContentLength 可能为 -1，所以还要在读取时限制）
	if resp.ContentLength > kbSyncMaxBody {
		res.Error = fmt.Sprintf("对端响应过大（%d 字节），超过 %d MB 上限", resp.ContentLength, kbSyncMaxBody>>20)
		return res
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, kbSyncMaxBody+1))
	if err != nil {
		res.Error = "读取响应失败: " + err.Error()
		return res
	}
	if len(raw) > kbSyncMaxBody {
		res.Error = fmt.Sprintf("对端响应超过 %d MB 上限", kbSyncMaxBody>>20)
		return res
	}

	var bundle kb.ExportBundle
	if err := json.Unmarshal(raw, &bundle); err != nil {
		// 常见原因：token 失效时对端回的是 {"error":"未授权"} 而不是 bundle
		res.Error = "响应不是知识库导出格式（检查 Token 是否有效）: " + err.Error()
		return res
	}

	res.Fetched = bundle.Count
	res.NextSince = bundle.ExportedAt
	// 标记「源就是本机」：同步会显示「跳过 N 条」，不说清的话像是 bug
	if isSelfKBUrl(src.URL) {
		res.SelfTarget = true
	}

	if bundle.Count == 0 {
		res.OK = true
		return res
	}

	importRes, err := s.kb.Import(&bundle, kb.ImportOptions{
		Overwrite: true, // 同步要能把对端更新的内容拉过来
		// 关键：保护本地使用痕迹（verified / verified_note / hit_count / used_on）
		ProtectLocal: true,
	})
	if err != nil {
		res.Error = "合并失败: " + err.Error()
		return res
	}
	res.OK = true
	res.Created = importRes.Created
	res.Updated = importRes.Updated
	res.Skipped = importRes.Skipped
	res.Failed = importRes.Failed
	if len(importRes.Errors) > 0 {
		// 只回前 5 条逐条错误，避免响应体被撑爆
		n := len(importRes.Errors)
		if n > 5 {
			n = 5
		}
		res.Errors = importRes.Errors[:n]
	}
	return res
}

// maskToken 把 token 打码成前 4 + **** + 后 4，只用于展示。
// 保存时识别「含 *」即视为未修改，沿用旧值（见 kbSaveSources）。
func maskToken(t string) string {
	t = strings.TrimSpace(t)
	if t == "" {
		return ""
	}
	if len(t) <= 12 {
		return "****"
	}
	return t[:4] + "********" + t[len(t)-4:]
}

// isSelfKBUrl 判断这个地址是不是指向本机（自己同步自己没有意义）。
//
// 只拦 127.0.0.1 / localhost / [::1] 这几种明确指向本机的写法。
// 不拦「本机的局域网 IP」—— 那看起来像自己，但用户很可能就是在测链路，
// 或者 bind 在 0.0.0.0 上想让别的机器来拉；真正要判断得拿本机所有网卡去比，
// 而误判的代价（拦住一个合法配置）比漏判（用户自己也会发现拉不到数据）更烦人。
func isSelfKBUrl(raw string) bool {
	u, err := urlpkg.Parse(raw)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "127.0.0.1", "localhost", "::1", "0.0.0.0":
		return true
	}
	return false
}
