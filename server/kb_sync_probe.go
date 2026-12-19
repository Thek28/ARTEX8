package server

// kb_sync_probe.go — 知识源连通性自检。
//
// 为什么需要它：配知识源时要填「地址 + token」，这两样任何一个错了，
// 报出来的错都很像 —— 「对端返回 HTTP 401」「响应不是知识库导出格式」
// 「连接失败」在用户眼里都是「同步不了」。而真正的原因可能是：
//   地址写成 127.0.0.1（同步自己）
//   域名能解析但 nginx 没转发 /api（返回 HTML）
//   token 过期 / 被撤销 / 复制时少了字符
//   对端是 https 但证书自签（x509 报错）
//
// 这里把这些情况逐个分开，给一句能直接照做的结论，而不是让用户去猜。

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// kbProbeSource POST /api/kb/test-source —— 试拉一次导出，只验连通与凭据。
//
// 不落库、不改任何配置，纯只读探测。用 content=0 只拿元数据，
// 对端 650 条也只要几百毫秒。
func (s *Server) kbProbeSource(w http.ResponseWriter, r *http.Request) {
	var req struct {
		URL      string `json:"url"`
		Token    string `json:"token"`
		Insecure bool   `json:"insecure"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	raw := strings.TrimSpace(req.URL)
	if raw == "" {
		writeErr(w, 400, "请先填对端地址")
		return
	}
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		writeErr(w, 400, "地址要以 http:// 或 https:// 开头")
		return
	}
	// 本机地址照样探测（验证 token 与 export 链路是正当用途），
	// 但结果里明确标注「这是你自己」，免得看到「跳过 N 条」时误判成故障。
	selfTarget := isSelfKBUrl(raw)

	base := strings.TrimRight(raw, "/")
	probeURL := base + "/api/kb/export?download=0&content=0"

	client := &http.Client{Timeout: 20 * time.Second}
	if req.Insecure {
		client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}
	}

	httpReq, err := http.NewRequest(http.MethodGet, probeURL, nil)
	if err != nil {
		writeErr(w, 400, "构造请求失败: "+err.Error())
		return
	}
	if tok := strings.TrimSpace(req.Token); tok != "" {
		httpReq.Header.Set("Authorization", "Bearer "+tok)
	}

	start := time.Now()
	resp, err := client.Do(httpReq)
	elapsed := time.Since(start)
	if err != nil {
		// 按错误文本分类，每类给一句能照做的结论
		msg := err.Error()
		hint := ""
		switch {
		case strings.Contains(msg, "x509"), strings.Contains(msg, "certificate"):
			hint = "证书校验失败。对端是 https 且用自签证书时，把「允许自签证书」打开"
		// 错误文本各平台不一样：Linux 是 "connection refused"，
		// Windows 是 "connectex: No connection could be made..."，
		// 域名解析失败在 Windows 上还可能是裸 "EOF"。所以这里按多组关键词判。
		case strings.Contains(msg, "connection refused"),
			strings.Contains(msg, "connectex"),
			strings.Contains(msg, "No connection could be made"),
			strings.Contains(msg, "actively refused"):
			hint = "端口没开或对端没在跑。确认对方 ARTEX 已启动，监听地址是 0.0.0.0 而不是只有 127.0.0.1"
		case strings.Contains(msg, "timeout"),
			strings.Contains(msg, "deadline"),
			strings.Contains(msg, "timed out"):
			hint = "超时。网络不通、被防火墙挡住，或者对方在 NAT 后面没有端口映射"
		case strings.Contains(msg, "no such host"),
			strings.Contains(msg, "server misbehaving"),
			strings.Contains(msg, "lookup"),
			strings.HasSuffix(msg, "EOF"):
			hint = "域名解析不了。确认拼写正确、DNS 能查到，或者在你这台机器上 ping 一下这个域名"
		}
		writeJSON(w, 200, map[string]any{
			"ok":       false,
			"stage":    "connect",
			"error":    msg,
			"hint":     hint,
			"probe":    probeURL,
			"elapsed_ms": elapsed.Milliseconds(),
		})
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	text := strings.TrimSpace(string(body))

	res := map[string]any{
		"status":     resp.StatusCode,
		"probe":      probeURL,
		"elapsed_ms": elapsed.Milliseconds(),
	}

	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		// 401：token 问题。把对端给的原文带回去，通常是「分享 token 无效、已撤销或已过期」
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &e)
		res["ok"] = false
		res["stage"] = "auth"
		res["error"] = e.Error
		// 401 有两个完全不同的成因，容易混：
		//   ① token 本身失效（过期 / 撤销 / 复制漏字符）
		//   ② token 是好的，但不属于这个地址那台机器 —— 在 A 机生成的 token
		//      只能在 A 机的地址上用。用户很难自己想到这一层，因为报错只说
		//      「token 无效」，人会一路去怀疑 token。
		// 所以两句话都给出来，并提醒他去核对来源。
		res["hint"] = "两种可能：① token 已过期 / 被撤销 / 复制时漏了字符；" +
			"② token 和地址不是同一台机器的 —— 在 A 机生成的分享 token，" +
			"只能配 A 机的地址用（比如 Kali 上填 127.0.0.1 就必须用 Kali 自己生成的 token）。" +
			"核对一下：这个 token 是在哪台 ARTEX 上点的「分享给别人」？"
		writeJSON(w, 200, res)
		return
	case resp.StatusCode == http.StatusNotFound:
		res["ok"] = false
		res["stage"] = "route"
		res["error"] = "对端返回 404"
		res["hint"] = "地址对了但没有 /api/kb/export 这个路径 —— " +
			"如果前面有 nginx，确认它转发了 /api；或者对端 ARTEX 版本太老没有知识库功能"
		writeJSON(w, 200, res)
		return
	case resp.StatusCode != http.StatusOK:
		res["ok"] = false
		res["stage"] = "http"
		res["error"] = fmt.Sprintf("对端返回 HTTP %d：%s", resp.StatusCode, truncate(text, 200))
		writeJSON(w, 200, res)
		return
	}

	// 200 但内容不是 bundle：最常见是反代返回了 HTML（首页 / 错误页）
	if !strings.HasPrefix(text, "{") {
		res["ok"] = false
		res["stage"] = "format"
		res["error"] = "返回的不是 JSON：" + truncate(text, 160)
		res["hint"] = "多半是反向代理把 /api 也指到了前端页面。" +
			"确认 nginx 里 location /api/ 转发到了 ARTEX 的 8787 端口"
		writeJSON(w, 200, res)
		return
	}

	var bundle struct {
		Schema  string `json:"schema"`
		Version int    `json:"version"`
		Count   int    `json:"count"`
	}
	if err := json.Unmarshal(body, &bundle); err != nil {
		res["ok"] = false
		res["stage"] = "format"
		res["error"] = "JSON 解析失败: " + err.Error()
		writeJSON(w, 200, res)
		return
	}
	if bundle.Schema == "" || !strings.Contains(bundle.Schema, "kb") {
		res["ok"] = false
		res["stage"] = "format"
		res["error"] = "返回的 JSON 不是知识库导出格式（schema=" + bundle.Schema + "）"
		res["hint"] = "确认这个地址指向的是一台 ARTEX，且版本支持知识库同步"
		writeJSON(w, 200, res)
		return
	}

	res["ok"] = true
	res["stage"] = "done"
	res["count"] = bundle.Count
	res["schema"] = bundle.Schema
	if selfTarget {
		res["self_target"] = true
		res["hint"] = "链路是通的（token 与导出都正常）。但这个地址指向本机 —— " +
			"同步自己不会有新增条目，只会把同样的内容重新写一遍。" +
			"要真的拉数据，请填对方的 IP 或域名。"
	}
	writeJSON(w, 200, res)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// 保持 net/url 被引用（解析域名时可能用到）
var _ = url.Parse
