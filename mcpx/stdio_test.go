package mcpx

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as a fake stdio MCP server:
//
//	echo          — answers initialize / tools/list (one tool: ping)
//	launcher      — spawns a grandchild (mode=grandchild), records its pid, then echoes
//	grandchild    — sleeps until killed (used to prove Close kills descendants)
//	silent        — reads stdin, never answers (handshake timeout)
//	stderr-exit   — writes a diagnostic to stderr and exits
func TestMain(m *testing.M) {
	switch os.Getenv("ARTEX_TEST_MCPX_MODE") {
	case "echo", "launcher", "silent":
		serve(os.Getenv("ARTEX_TEST_MCPX_MODE"))
		return
	case "grandchild":
		time.Sleep(10 * time.Minute)
		return
	case "stderr-exit":
		fmt.Fprintln(os.Stderr, "boom: cannot load config")
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func serve(mode string) {
	if mode == "launcher" {
		child := exec.Command(os.Args[0])
		child.Env = append(os.Environ(), "ARTEX_TEST_MCPX_MODE=grandchild")
		if err := child.Start(); err == nil {
			if pf := os.Getenv("ARTEX_TEST_MCPX_PIDFILE"); pf != "" {
				_ = os.WriteFile(pf, []byte(strconv.Itoa(child.Process.Pid)), 0o644)
			}
		}
	}
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for in.Scan() {
		if mode == "silent" {
			continue
		}
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(in.Bytes(), &req); err != nil || req.ID == 0 {
			continue // notifications / malformed frames
		}
		result := json.RawMessage(`{}`)
		if req.Method == "tools/list" {
			result = json.RawMessage(`{"tools":[{"name":"ping","description":"ping tool","inputSchema":{"type":"object"}}]}`)
		}
		resp, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		_, _ = os.Stdout.Write(append(resp, '\n'))
	}
}

func TestStdioHandshakeAndTools(t *testing.T) {
	cl, err := NewStdio(context.Background(), "echo", os.Args[0], map[string]string{"ARTEX_TEST_MCPX_MODE": "echo"})
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	defer cl.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tools, err := cl.Tools(ctx)
	if err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	if len(tools) != 1 {
		t.Fatalf("want 1 tool, got %d", len(tools))
	}
	if got := tools[0].Name(); got != "mcp__echo__ping" {
		t.Fatalf("tool name = %q, want mcp__echo__ping", got)
	}
}

func TestStdioHandshakeTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := NewStdio(ctx, "silent", os.Args[0], map[string]string{"ARTEX_TEST_MCPX_MODE": "silent"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("timeout took %v", d)
	}
}

func TestStdioErrorIncludesStderr(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := NewStdio(ctx, "bad", os.Args[0], map[string]string{"ARTEX_TEST_MCPX_MODE": "stderr-exit"})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "boom: cannot load config") {
		t.Fatalf("error should include server stderr, got: %v", err)
	}
}

// The regression this package exists for: on Windows the old client killed only
// the launcher (uv/npx), leaving the real server alive forever.
func TestCloseKillsDescendants(t *testing.T) {
	pidfile := filepath.Join(t.TempDir(), "grandchild.pid")
	cl, err := NewStdio(context.Background(), "tree", os.Args[0], map[string]string{
		"ARTEX_TEST_MCPX_MODE":    "launcher",
		"ARTEX_TEST_MCPX_PIDFILE": pidfile,
	})
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}

	var pid int
	for i := 0; i < 50; i++ { // the launcher writes the pid before serving
		if b, err := os.ReadFile(pidfile); err == nil && len(b) > 0 {
			pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			if pid > 0 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid <= 0 {
		cl.Close()
		t.Fatal("grandchild pid was not recorded")
	}
	if !processAlive(pid) {
		cl.Close()
		t.Fatalf("grandchild %d was not running", pid)
	}

	cl.Close()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("grandchild %d survived Close: process tree was not killed", pid)
}
