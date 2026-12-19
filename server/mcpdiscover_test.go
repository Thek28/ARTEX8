package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

// runFakeMCPChild 是测试用的 stdio MCP server 子进程入口：TestMain 在子进程里按
// ARTEX_TEST_MCP_MODE 进入，不碰数据库、不进 m.Run()。
//
//	silent —— 活着、读 stdin，但永不回应（模拟卡死的真实 server：uv/npx 拉包卡住、
//	          server 自己卡在网络调用、扩展桥忙）。装配必须被 mcpConnectTimeout
//	          截断，绝不能永久阻塞。
//	echo   —— 正常应答 initialize / tools/list，保证限时改动没把正常路径改坏。
//
// 请求/响应都是按行分隔的 JSON-RPC（norma 的 conn 用 bufio.Scanner 逐行读）。
func runFakeMCPChild(mode string) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for in.Scan() {
		if mode != "echo" {
			continue // silent：读到什么都不答，像真卡住一样挂着
		}
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(in.Bytes(), &req); err != nil || req.ID == 0 {
			continue // 通知/非法帧
		}
		result := json.RawMessage(`{}`)
		if req.Method == "tools/list" {
			result = json.RawMessage(`{"tools":[]}`)
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		_, _ = os.Stdout.Write(append(resp, '\n')) // 不缓冲：管道另一头正等这一行
	}
}

// 回归（2026-10-16 任务 581 停滞事故）：不回应的 MCP server 只能被超时截断。
//
//	事故现场：fofa_MCP 的 uv 子进程卡在握手上没人应答，装配传进的运行上下文没有
//	deadline（任务 timeout_seconds=0）→ planner 当轮规划与 work#2 的意图 #3811
//	一起永久阻塞 7 小时：任务「跑着不动」、意图永远 running、没有任何错误日志。
func TestConnectMCPHandshakeTimesOutOnSilentServer(t *testing.T) {
	old := mcpConnectTimeout
	oldStdio := mcpStdioConnectTimeout
	mcpConnectTimeout = 400 * time.Millisecond
	mcpStdioConnectTimeout = 400 * time.Millisecond
	defer func() {
		mcpConnectTimeout = old
		mcpStdioConnectTimeout = oldStdio
	}()

	silent := &db.MCPServer{
		Name: "silent-test", Transport: "stdio",
		Command: os.Args[0], // 测试二进制自己，按 env 进入假 server 模式
		Env:     json.RawMessage(`{"ARTEX_TEST_MCP_MODE":"silent"}`),
	}
	start := time.Now()
	cl, err := connectMCPWithRetry(context.Background(), silent)
	if err == nil {
		cl.Close()
		t.Fatal("哑 MCP server 不应答握手，必须超时返回错误（否则整次运行会被永久冻住）")
	}
	d := time.Since(start)
	if d > 5*time.Second {
		t.Fatalf("握手必须被 mcpConnectTimeout 截断，实际耗时 %v", d)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应以 DeadlineExceeded 收场，实际 %v", err)
	}
}

// 正常路径回归：能应答的 stdio MCP 必须连得上、tools/list 拿得到 —— 保证限时
// 改动没有把装配改坏（尤其确认握手后 cancel 不影响已建立的连接）。
func TestConnectMCPNormalPathStillWorks(t *testing.T) {
	echo := &db.MCPServer{
		Name: "echo-test", Transport: "stdio",
		Command: os.Args[0],
		Env:     json.RawMessage(`{"ARTEX_TEST_MCP_MODE":"echo"}`),
	}
	cl, err := connectMCPWithRetry(context.Background(), echo)
	if err != nil {
		t.Fatalf("正常应答的 stdio MCP 必须连得上: %v", err)
	}
	defer cl.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ts, err := cl.Tools(ctx)
	if err != nil {
		t.Fatalf("tools/list 必须成功: %v", err)
	}
	if len(ts) != 0 {
		t.Fatalf("echo server 工具数应为 0，实际 %d", len(ts))
	}
}

// 装配 MCP 的重试语义：瞬时故障重试一次，取消/超时绝不重试也不拖时间。
// 这两条都是线上真实踩过的：任务一暂停，每个 MCP server 都刷一条红色
// 「连接失败: context canceled」；而本机桥偶发卡一下又会让整批工具缺席。
func TestConnectMCPWithRetryCancellationAndRetry(t *testing.T) {
	// 1) 已取消的 ctx：必须立刻返回、不重试、不挂住。
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	bad := &db.MCPServer{Name: "probe", Transport: "stdio", Command: "definitely-not-a-real-binary-xyz"}
	start := time.Now()
	if _, err := connectMCPWithRetry(cancelled, bad); err == nil {
		t.Fatal("取消的 ctx 必须返回错误")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("取消的 ctx 不该重试/阻塞，耗时 %v", d)
	}

	// 2) 正常 ctx + 必然失败的 spawn：应重试一次（≥400ms 退避），但仍快速返回。
	start = time.Now()
	if _, err := connectMCPWithRetry(context.Background(), bad); err == nil {
		t.Fatal("不存在的命令必须返回错误")
	}
	d := time.Since(start)
	if d < 350*time.Millisecond {
		t.Fatalf("非取消错误应重试一次（约 400ms 退避），实际耗时 %v —— 重试没生效", d)
	}
	if d > 20*time.Second {
		t.Fatalf("重试必须有边界，实际耗时 %v", d)
	}

	// 3) 传一个 ctx 超时：同样不重试。
	to, tcancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer tcancel()
	<-to.Done()
	start = time.Now()
	if _, err := connectMCPWithRetry(to, bad); err == nil {
		t.Fatal("超时的 ctx 必须返回错误")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("超时的 ctx 不该重试，耗时 %v", d)
	}
}
