package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/mcphttp"
	"github.com/Autumn-27/artex/mcpx"
	actool "github.com/Autumn-27/norma/tool"
)

// mcpClient is the shared surface of a connected MCP server (stdio, Streamable HTTP,
// or legacy SSE),
// so tools/list and cleanup are handled uniformly regardless of transport.
type mcpClient interface {
	Tools(context.Context) ([]actool.CoreTool, error)
	Close() error
}

// connectMCP dials one MCP server per its transport. Callers must Close the client.
func connectMCP(ctx context.Context, m *db.MCPServer) (mcpClient, error) {
	switch m.Transport {
	case "stdio":
		if m.Command == "" {
			return nil, fmt.Errorf("stdio 传输缺少命令")
		}
		return mcpx.NewStdio(ctx, m.Name, m.Command, jsonStrMap(m.Env), jsonStrSlice(m.Args)...)
	case "http":
		if m.URL == "" {
			return nil, fmt.Errorf("http 传输缺少 URL")
		}
		// env map doubles as HTTP headers (e.g. Authorization).
		return mcphttp.New(ctx, m.Name, m.URL, jsonStrMap(m.Env), m.Insecure)
	case "sse":
		if m.URL == "" {
			return nil, fmt.Errorf("sse 传输缺少 URL")
		}
		return mcphttp.NewSSE(ctx, m.Name, m.URL, jsonStrMap(m.Env), m.Insecure)
	default:
		return nil, fmt.Errorf("未知传输方式 %q", m.Transport)
	}
}

// mcpConnectTimeout 是**单次** MCP 握手（initialize）和单次 tools/list 的上限。
//
// 为什么必须有：MCP 握手是「写一个请求 → 等响应」，客户端只 select ctx.Done()。
// 装配 agent 时传进来的是这次运行的上下文——任务没配超时（timeout_seconds=0）时
// 它**没有 deadline**，于是一个不回应的 MCP server 会让整个 run 永久阻塞：手头的
// 意图永远停在 running（不再可被领取）、当轮 planner 规划也一起冻住，任务表现为
// 「跑着不动」而且没有任何错误日志。实测（2026-10-16 任务 581）：fofa_MCP 的 uv
// 子进程卡死在不回应的握手上，planner 第 8 轮与 work#2 的意图 #3811 一起冻结 7
// 小时；杀掉卡死的子进程（管道 EOF 让等待中的 initialize 立刻返回）后两者秒级恢复。
//
// 取 15s：覆盖 uvx/npx 冷启动拉包的正常慢握手，又让真卡死有确定边界。
// 超时后客户端 Close 会按进程树清理（见 mcpx 包），不会像旧的 SDK 那样只杀
// 直接子进程、把 uv/python 孙进程留在后台。
// 是变量而非常量：测试里可以缩短。
var mcpConnectTimeout = 15 * time.Second

// mcpStdioConnectTimeout 只用于 stdio 握手。stdio server 是一个真实的子进程
// （uv → python / npx → node），冷启动要过解释器启动 + 依赖导入 + 防病毒扫描；
// 实测正常 1–5s，但机器繁忙时偶发超过 15s（日志里 fofa 的 context deadline
// exceeded 就是这种）。HTTP/SSE 是纯网络握手，没有这个冷启动问题，保持 15s。
var mcpStdioConnectTimeout = 30 * time.Second

// mcpHandshakeTimeout 返回该 transport 单次握手的上限。
func mcpHandshakeTimeout(m *db.MCPServer) time.Duration {
	if m != nil && m.Transport == "stdio" {
		return mcpStdioConnectTimeout
	}
	return mcpConnectTimeout
}

// connectMCPWithRetry 在 connectMCP 外面加一次有界重试。
//
// 为什么需要：装配 agent 时每个 MCP server 只连一次，连不上就整批工具缺席。
// 这条链路上有两类**瞬时**故障真实出现过：本机桥（chrome-bridge 这种扩展桥，靠
// Chrome 的 native messaging 管道转发）在 Chrome/扩展忙时短暂不再 accept，表现为
// 拨号超时；远程/stdio server 冷启动（uvx/npx 首次拉包、子进程初始化）也会拖慢握手。
// 单次失败就判死，会让该次会话平白少一批工具。
//
// 只重试**非取消**错误：ctx 已取消说明是运行被取消（暂停任务、删除任务、会话
// 中断），重试没有意义，只会把取消误报成故障。
//
// stdio 的单次握手 DeadlineExceeded 例外：那是子进程冷启动慢过上限，不是"不回应"
// 的确定性证据（实测超时后服务器往往在几秒内才就绪）。第一次超时后再给一次机会，
// 且第二次通常能秒级完成（文件缓存已被预热）。HTTP/SSE 的拨号超时仍然不重试。
func connectMCPWithRetry(ctx context.Context, m *db.MCPServer) (mcpClient, error) {
	var lastErr error
	timeout := mcpHandshakeTimeout(m)
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(400 * time.Millisecond):
			}
		}
		// 单次握手单独限时：卡住的 server 只能拖住 timeout，不能拖住整次运行。
		actx, acancel := context.WithTimeout(ctx, timeout)
		cl, err := connectMCP(actx, m)
		acancel() // 握手已出结果；SSE 的长连接用独立 streamCtx，不受影响
		if err == nil {
			return cl, nil
		}
		lastErr = err
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return nil, err // 运行本身被取消：不重试
		}
		if errors.Is(err, context.DeadlineExceeded) {
			if m.Transport == "stdio" && attempt == 0 {
				continue // 冷启动超时：再给一次
			}
			return nil, err
		}
	}
	return nil, lastErr
}

// discoverAndCacheMCP connects to one MCP, lists its tools, and persists the tool
// names to mcp_tools_cache so the UI shows them without a live connection.
func (s *Server) discoverAndCacheMCP(ctx context.Context, m *db.MCPServer) error {
	cl, err := connectMCPWithRetry(ctx, m)
	if err != nil {
		return err
	}
	defer cl.Close()
	// tools/list 同样限时：握手成功但列表调用卡住的 server 一样会冻住调用方
	// （UI 的「测试连接」按钮、启动发现都走这里）。
	tctx, tcancel := context.WithTimeout(ctx, mcpConnectTimeout)
	ts, err := cl.Tools(tctx)
	tcancel()
	if err != nil {
		return err
	}
	tools := make([]db.MCPTool, 0, len(ts))
	for _, t := range ts {
		tools = append(tools, db.MCPTool{Name: t.Name(), Description: t.Description()})
	}
	if err := s.m.pg.SaveMCPTools(m.ID, tools); err != nil {
		return err
	}
	log.Printf("[mcp] %s 发现 %d 个工具并已缓存", m.Name, len(tools))
	return nil
}

// discoverEmptyMCPsOnStartup fills the tool cache for any enabled MCP that has none
// yet (notably the seeded browser MCP on first run). Runs sequentially in one
// goroutine so we never spawn many stdio servers (npx) at once, and never blocks
// startup. Best-effort: a failure leaves the cache empty to retry next start.
func (s *Server) discoverEmptyMCPsOnStartup() {
	servers, err := retryDB(s.m.pg.ListMCP)
	if err != nil {
		log.Printf("[mcp] 启动自动发现: 读取列表失败: %v", err)
		return
	}
	for _, m := range servers {
		if !m.Enabled || len(m.Tools) > 0 {
			continue
		}
		ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
		if err := s.discoverAndCacheMCP(ctx, m); err != nil {
			log.Printf("[mcp] 启动自动发现 %s 失败: %v", m.Name, err)
		}
		cancel()
	}
}
