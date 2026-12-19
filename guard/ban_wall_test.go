package guard

import (
	"sync"
	"testing"

	"github.com/Autumn-27/norma/hook"
)

// 被墙检测的完整行为：连续 2 次才切、成功清零、代理挂了不切。
func TestBanCheck_WallDetection(t *testing.T) {
	type step struct {
		name   string
		out    string
		isErr  bool
		wantCh bool // 期望这次触发切换
	}
	wallOut := "curl: (56) Recv failure: Connection reset by peer"

	cases := []struct {
		name  string
		steps []step
	}{
		{
			name: "单次被墙不切",
			steps: []step{
				{"第 1 次", wallOut, true, false},
			},
		},
		{
			name: "连续 2 次才切",
			steps: []step{
				{"第 1 次", wallOut, true, false},
				{"第 2 次", wallOut, true, true},
			},
		},
		{
			name: "成功响应清零计数",
			steps: []step{
				{"失败1", wallOut, true, false},
				{"正常", "200 OK hello", false, false}, // 清零
				{"失败1", wallOut, true, false},        // 重新计数第 1 次
				{"失败2", wallOut, true, true},         // 第 2 次才切
			},
		},
		{
			name: "明确的封禁立刻切（不等连续）",
			steps: []step{
				{"403", "HTTP/1.1 403 Forbidden", false, true},
			},
		},
		{
			name: "代理挂了不切节点",
			steps: []step{
				{"代理拒连", "curl: (7) Failed to connect to 127.0.0.1 port 17890: Connection refused", true, false},
				{"再来一次", "curl: (7) Failed to connect to 127.0.0.1 port 17890: Connection refused", true, false},
			},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var mu sync.Mutex
			called := 0
			g := newGuard(nil)
			g.SetBanHandler(func(reason string) (string, error) {
				mu.Lock()
				called++
				mu.Unlock()
				return "GW-99", nil
			})
			// 去掉冷却，专测计数逻辑
			g.ban.cooldown = 0

			before := 0
			for i, st := range c.steps {
				g.banCheck(hook.Event{Result: []byte(st.out), IsError: st.isErr})
				mu.Lock()
				got := called - before
				mu.Unlock()
				before = called
				if (got > 0) != st.wantCh {
					t.Errorf("步骤%d(%s): 触发=%v, want %v", i+1, st.name, got > 0, st.wantCh)
				}
			}
		})
	}
}

func TestDetectWall_Signals(t *testing.T) {
	yes := []string{
		"curl: (56) Recv failure: Connection reset by peer",
		"curl: (35) OpenSSL SSL_connect: SSL_ERROR_SYSCALL",
		"curl: (52) Empty reply from server",
		"curl: (7) Failed to connect: Connection timed out",
		"dial tcp 1.2.3.4:443: i/o timeout",
	}
	for _, o := range yes {
		if _, hit := detectWall(o); !hit {
			t.Errorf("应该识别为连接失败: %q", o)
		}
	}
	no := []string{
		"<html>hello</html>",
		"HTTP/1.1 200 OK",
		"{\"status\":\"ok\"}",
		"",
	}
	for _, o := range no {
		if _, hit := detectWall(o); hit {
			t.Errorf("不该识别为连接失败: %q", o)
		}
	}
}

func TestLooksLikeProxyDown(t *testing.T) {
	yes := []string{
		"curl: (7) Failed to connect to 127.0.0.1 port 17890: Connection refused",
		"dial tcp 127.0.0.1:17891: connectex: No connection could be made",
		"localhost:17890 connection refused",
	}
	for _, o := range yes {
		if !looksLikeProxyDown(o) {
			t.Errorf("应该判定为代理挂了: %q", o)
		}
	}
	no := []string{
		"Connection reset by peer", // 没有本地端口信息
		"curl: (7) Failed to connect to example.com port 443",
		"127.0.0.1 上没有代理端口",
	}
	for _, o := range no {
		if looksLikeProxyDown(o) {
			t.Errorf("不该判定为代理挂了: %q", o)
		}
	}
}
