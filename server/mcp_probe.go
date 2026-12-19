package server

// MCP 连通性探测 —— 在**保存之前**验证一组配置能不能连上。
//
// 与 /api/mcp/{id}/refresh 的区别：
//   refresh  必须已保存 → 按 id 读库 → 写回工具缓存 → 45 秒超时
//   probe    直接用请求体里的值 → 不写库 → 只报告能不能连 → 12 秒超时
//
// 用它的场景：用户在「安装说明」里看到一段 ScopeSentry 的配置，粘进表单后
// 想先确认通不通再保存 —— 保存一个连不上的 MCP 会在每个 worker 启动时都重试
// 一遍握手，日志里全是超时。
//
// 协议层直接复用 mcphttp / mcpx 的 initialize + tools/list，不重复实现。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/Autumn-27/artex/db"
)

// resolveProbeCommand 把说明里那种"通用写法"落到这台机器上。
//
// 说明卡片写的是 `python`，而 Linux / macOS 通常只有 `python3` —— 客户按说明
// 填完点测试，看到的是 exec: "python": executable file not found 这种和配置
// 本身无关的报错。这里对不含路径分隔符的裸命令做一次 PATH 查找，python 与
// python3 互为回退；都找不到就明确告诉他"这台机器上没有 X"。
func resolveProbeCommand(cmd string) (string, error) {
	if strings.ContainsAny(cmd, `/\`) {
		return cmd, nil
	}
	if _, err := exec.LookPath(cmd); err == nil {
		return cmd, nil
	}
	alt := ""
	switch cmd {
	case "python":
		alt = "python3"
	case "python3":
		alt = "python"
	}
	if alt != "" {
		if _, err := exec.LookPath(alt); err == nil {
			return alt, nil
		}
	}
	return cmd, fmt.Errorf("这台机器上找不到可执行文件 %q（要用绝对路径或先在 PATH 里装好）", cmd)
}

// probeErrHint 把常见失败翻译成能照着改的话。
//
// 原始错误对配 MCP 的人没意义（他看到的往往是 "Post \"http://...\": dial tcp:
// connect: connection refused"），这里只保留能定位问题的信息。
func probeErrHint(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	low := strings.ToLower(s)
	switch {
	// Windows 的原文是 "No connection could be made because the target machine
	// actively refused it"，比 Linux 的 "connection refused" 长得多，两个都要认。
	case strings.Contains(low, "connection refused") || strings.Contains(low, "actively refused") ||
		strings.Contains(low, "could not be made"):
		return "连接被拒绝：主机或端口不对，或者目标服务没在跑"
	case strings.Contains(low, "no such host") || strings.Contains(low, "getaddrinfo") ||
		strings.Contains(low, "name or service not known") ||
		strings.Contains(low, "no address associated"):
		return "域名解析失败：主机名写错了"
	case strings.Contains(low, "401") || strings.Contains(low, "unauthorized"):
		return "认证失败（401）：API Key 不对、过期，或没放进 Authorization 头"
	case strings.Contains(low, "403") || strings.Contains(low, "forbidden"):
		return "被拒绝（403）：Key 没有访问这个 MCP 端点的权限"
	case strings.Contains(low, "404"):
		return "路径不存在（404）：MCP 端点一般就是 /mcp，检查有没有多写或漏写前缀"
	case strings.Contains(low, "502") || strings.Contains(low, "503") || strings.Contains(low, "504"):
		// 这台机器的出厂配置走系统代理，代理连不到目标时会自己回 502，
		// 原文只有一句 "mcp http 502: "，看不出是谁挡的，容易误以为 MCP 配错了。
		return "网关错误（502/503/504）：经代理访问时多为代理连不到目标，或目标后面还有一层反向代理且后端没起"
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded"):
		return "超时：网络不通，或被防火墙挡了（未在限时内响应）"
	case strings.Contains(low, "tls") || strings.Contains(low, "certificate"):
		return "TLS 握手失败：多半是自签证书，勾上「跳过证书校验」再试"
	case strings.Contains(low, "executable file not found") || strings.Contains(low, "file not found"):
		return "找不到可执行文件：命令要写绝对路径，或先把它装进 PATH"
	case strings.Contains(low, "invalid host") || strings.Contains(low, "invalid character"):
		// 说明里的配置带 <主机> / <token> 这类占位符，原样粘进来必然到这里。
		return "URL 里还有占位符没替换：<主机>、<token> 这些要改成实际值"
	case strings.Contains(low, "protocol") || strings.Contains(low, "jsonrpc"):
		return "握手失败：对方不是 MCP 服务，或协议版本不兼容（" + s + "）"
	}
	return s
}

// POST /api/mcp/probe
//
// body: { name, transport, command, args, env, url, insecure }
// 返回: { ok, latency_ms, tool_count, tools[], error }
//
// 注意：这个接口让服务端去请求用户填的任意地址，等于一个 SSRF 入口。这里
// **不**加内网拦截 —— ARTEX 本来就是渗透平台，用户有权探测自己内网的目标，
// 拦掉反而让他没法连内网的 MCP。只限协议为 http/https，禁掉 file://、
// gopher:// 这些非 MCP 协议。
func (s *Server) probeMCP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string            `json:"name"`
		Transport string            `json:"transport"`
		Command   string            `json:"command"`
		Args      []string          `json:"args"`
		Env       map[string]string `json:"env"`
		URL       string            `json:"url"`
		Insecure  bool              `json:"insecure"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeErr(w, 400, "请求体不是合法 JSON")
		return
	}
	if req.Transport == "" {
		req.Transport = "http"
	}
	if req.Name == "" {
		req.Name = "probe"
	}

	// 协议白名单：只放 http/https
	if req.Transport == "http" || req.Transport == "sse" {
		u, err := url.Parse(req.URL)
		if err != nil || u.Host == "" {
			writeErr(w, 400, "URL 不合法，应形如 http://1.2.3.4:8082/mcp")
			return
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			writeErr(w, 400, "只支持 http:// 或 https://，不支持 "+u.Scheme+"://")
			return
		}
	}

	// 说明里的 stdio 样板带 <部署根> 占位符，原样探一定找不到文件，先拦一句。
	if req.Transport == "stdio" {
		for _, a := range append([]string{req.Command}, req.Args...) {
			if strings.Contains(a, "<") || strings.Contains(a, ">") {
				writeJSON(w, 200, map[string]any{
					"ok":    false,
					"error": "命令或参数里还有占位符没替换：" + a,
				})
				return
			}
		}
		if cmd, err := resolveProbeCommand(req.Command); err != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
			return
		} else {
			req.Command = cmd
		}
	}

	envJSON, _ := json.Marshal(req.Env)
	argsJSON, _ := json.Marshal(req.Args)
	m := &db.MCPServer{
		Name:      req.Name,
		Transport: req.Transport,
		Command:   req.Command,
		Args:      argsJSON,
		Env:       envJSON,
		URL:       req.URL,
		Enabled:   true,
		Insecure:  req.Insecure,
	}

	// stdio 是真实子进程，第一次跑 `npx @playwright/mcp@latest` 要下包（几十 MB
	// 到几百 MB），30 秒必然不够，会误报成"网络不通"。给 60 秒。
	// HTTP/SSE 是纯网络握手，12 秒够了 —— 探测要快，用户是在表单前面等结果。
	probeTimeout := 12 * time.Second
	if req.Transport == "stdio" {
		probeTimeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
	defer cancel()

	t0 := time.Now()
	cli, err := connectMCP(ctx, m)
	if err != nil {
		writeJSON(w, 200, map[string]any{
			"ok":         false,
			"error":      probeErrHint(err),
			"latency_ms": time.Since(t0).Milliseconds(),
		})
		return
	}
	defer func() { _ = cli.Close() }()

	tools, err := cli.Tools(ctx)
	lat := time.Since(t0).Milliseconds()
	if err != nil {
		writeJSON(w, 200, map[string]any{
			"ok":         false,
			"error":      probeErrHint(err),
			"latency_ms": lat,
		})
		return
	}

	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name())
	}
	writeJSON(w, 200, map[string]any{
		"ok":         true,
		"latency_ms": lat,
		"tool_count": len(names),
		"tools":      names,
	})
}
