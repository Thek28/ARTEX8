package main

import (
	"context"
	"testing"

	"github.com/Autumn-27/artex/agent"
)

func TestShutdownContextPreservesNamedCause(t *testing.T) {
	signalCtx, signalCancel := context.WithCancel(context.Background())
	ctx, shutdown := shutdownContext(signalCtx)
	defer shutdown(nil)
	signalCancel()
	<-ctx.Done()
	if code, _, _, ok := agent.AbortReason(ctx); !ok || code != "shutdown" {
		t.Fatalf("code=%q ok=%v, want shutdown", code, ok)
	}
}

// 只给"IPv4 回环"补 IPv6 回环监听：其它地址(显式放开/具体网卡)一律不动。
func TestIsIPv4LoopbackListen(t *testing.T) {
	yes := []string{"127.0.0.1:8787", "127.0.0.1", "127.5.5.5:80"}
	no := []string{"0.0.0.0:8787", ":8787", "192.168.0.139:8787", "[::1]:8787", "localhost:8787"}
	for _, a := range yes {
		if !isIPv4LoopbackListen(a) {
			t.Fatalf("%q 应判定为 IPv4 回环", a)
		}
	}
	for _, a := range no {
		if isIPv4LoopbackListen(a) {
			t.Fatalf("%q 不该判定为 IPv4 回环（那属于显式放开，不能偷偷加监听）", a)
		}
	}
}

func TestPortOfListen(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:8787": "8787", ":8787": "8787", "0.0.0.0:9000": "9000",
		// 裸主机（没写端口）不是合法监听地址，退回应用默认端口，避免拼出 "[::1]:" 这种非法地址
		"127.0.0.1": "8787",
	} {
		if got := portOfListen(in); got != want {
			t.Fatalf("portOfListen(%q) = %q，期望 %q", in, got, want)
		}
	}
}
