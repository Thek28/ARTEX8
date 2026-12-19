package server

// 出口探测的两个方向都钉住：代理坏时必须报错（否则封禁换节点会静默失败），
// 代理正常时必须放行（否则好节点会被当成坏的，一路换到池子耗尽）。
//
// 只测 probePoolEgress 的判定逻辑：它只依赖"代理地址 + 目标 URL"，
// 把代理地址换成测试用的假代理即可，不碰 mihomo、不碰 PG。

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// fakeProxy 起一个假 HTTP 代理：按 status 回包，不真的转发。
func fakeProxy(t *testing.T, status int) (port int, stop func()) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
	}))
	_, portStr, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	p, _ := strconv.Atoi(portStr)
	return p, srv.Close
}

func TestProbePoolEgressAcceptsHealthy(t *testing.T) {
	port, stop := fakeProxy(t, http.StatusNoContent)
	defer stop()
	prev := poolProbePortOverride
	poolProbePortOverride = port
	defer func() { poolProbePortOverride = prev }()

	if err := probePoolEgress(context.Background()); err != nil {
		t.Fatalf("代理返回 204 时应判定可用，实际 %v", err)
	}
}

func TestProbePoolEgressRejectsBroken(t *testing.T) {
	port, stop := fakeProxy(t, http.StatusBadGateway)
	defer stop()
	prev := poolProbePortOverride
	poolProbePortOverride = port
	defer func() { poolProbePortOverride = prev }()

	if err := probePoolEgress(context.Background()); err == nil {
		t.Fatal("代理返回 502 时必须判定不可用，否则封禁换节点会以为成功了")
	}
}
