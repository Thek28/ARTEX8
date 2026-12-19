package honeydetect

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 统一的"万能响应"蜜罐:任何路径都 200 + 同一模板 + 冻结的 Date。
func newMimicHoneypot(t *testing.T) *httptest.Server {
	t.Helper()
	frozen := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(http.TimeFormat)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", frozen)
		w.Header().Set("Server", "nginx")
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><head><title>企业门户</title></head><body>欢迎访问</body></html>")
	}))
}

// 真实站点的样子:404 有独立页面、title 稳定、Date 正常推进。
func newRealisticSite(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<html><head><title>Acme 官网</title></head><body>产品介绍</body></html>")
			return
		}
		http.NotFound(w, r)
	}))
}

func TestProbeHTTPDetectsUniformMimic(t *testing.T) {
	srv := newMimicHoneypot(t)
	defer srv.Close()
	sigs, err := ProbeHTTP(context.Background(), srv.URL, ProbeConfig{})
	if err != nil {
		t.Fatalf("ProbeHTTP: %v", err)
	}
	names := map[string]bool{}
	for _, s := range sigs {
		names[s.Name] = true
	}
	if !names["uniform_response"] {
		t.Fatalf("万能响应未被识别: %v", SignalNames(sigs))
	}
	if !names["frozen_clock"] {
		t.Fatalf("冻结时钟未被识别: %v", SignalNames(sigs))
	}
	if score := ScoreSignals(sigs); score < 0.5 {
		t.Fatalf("行为分过低: %.2f", score)
	}
}

func TestProbeHTTPLeavesRealisticSiteAlone(t *testing.T) {
	srv := newRealisticSite(t)
	defer srv.Close()
	sigs, err := ProbeHTTP(context.Background(), srv.URL, ProbeConfig{})
	if err != nil {
		t.Fatalf("ProbeHTTP: %v", err)
	}
	for _, s := range sigs {
		if s.Name == "uniform_response" || s.Name == "fuzz_hit_rate" {
			t.Fatalf("真实站点被误判: %v", SignalNames(sigs))
		}
	}
	if score := ScoreSignals(sigs); score >= 0.5 {
		t.Fatalf("真实站点行为分过高: %.2f (%v)", score, SignalNames(sigs))
	}
}

func TestProbeHTTPDetectsIdentityRotation(t *testing.T) {
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Server", "nginx")
		title := "OA 系统"
		if n%2 == 0 {
			title = "CRM 系统"
		}
		fmt.Fprintf(w, "<html><head><title>%s</title></head><body>body</body></html>", title)
	}))
	defer srv.Close()
	sigs, err := ProbeHTTP(context.Background(), srv.URL, ProbeConfig{Repeats: 4})
	if err != nil {
		t.Fatalf("ProbeHTTP: %v", err)
	}
	found := false
	for _, s := range sigs {
		if s.Name == "identity_rotation" {
			found = true
		}
	}
	if !found {
		t.Fatalf("身份轮替未被识别: %v", SignalNames(sigs))
	}
}

func TestStateMatrix(t *testing.T) {
	cases := []struct {
		static, behavior float64
		want             string
	}{
		{0, 0, ""},
		{0.7, 0, "suspected"},
		{0, 0.55, "suspected"},
		{0.99, 0, "confirmed"},
		{0.7, 0.6, "confirmed"},
		{0.3, 0.86, "confirmed"},
	}
	for _, c := range cases {
		if got := State(c.static, c.behavior); got != c.want {
			t.Errorf("State(%.2f,%.2f)=%q want %q", c.static, c.behavior, got, c.want)
		}
	}
}

func TestScoreSignalsCategoryAggregation(t *testing.T) {
	// 同类两条弱信号不该叠加(取最高):0.5 而不是 0.75。
	same := []Signal{{Name: "a", Category: "uniformity", Weight: 0.5}, {Name: "b", Category: "uniformity", Weight: 0.5}}
	if got := ScoreSignals(same); got < 0.49 || got > 0.51 {
		t.Fatalf("同类应取最高, got %.2f", got)
	}
	// 跨类才累加。
	multi := []Signal{{Name: "a", Category: "uniformity", Weight: 0.5}, {Name: "b", Category: "clock", Weight: 0.5}}
	if got := ScoreSignals(multi); got < 0.7 || got > 0.8 {
		t.Fatalf("跨类应概率或, got %.2f", got)
	}
}

func TestProbeSSHDetectsTwistedError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("无法监听本地端口")
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 256)
				_, _ = c.Read(buf)
				_, _ = c.Write([]byte("bad version 2.0\r\n"))
			}(conn)
		}
	}()
	sigs, err := ProbeSSH(context.Background(), ln.Addr().String(), ProbeConfig{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("ProbeSSH: %v", err)
	}
	found := false
	for _, s := range sigs {
		if strings.Contains(s.Name, "twisted") {
			found = true
		}
	}
	if !found {
		t.Fatalf("twisted 错误未被识别: %v", SignalNames(sigs))
	}
}

func TestEvaluateCategoryAggregation(t *testing.T) {
	// 同一产品两条签名(ssh 类)只取最高;跨类(ai_trap + http)才叠加。
	v := ServiceView{Port: 22, Banner: "SSH-2.0-OpenSSH_6.0p1 Debian-4+deb7u2"}
	score, ev := Evaluate(v)
	if score != 0.99 {
		t.Fatalf("Cowrie 默认 banner 应得 0.99, got %.2f (%v)", score, ev)
	}
	v2 := ServiceView{Body: "attestation required, CLIENT_UNCLASSIFIED"}
	score2, _ := Evaluate(v2)
	if score2 < 0.9 {
		t.Fatalf("AI 陷阱双签名应达 0.9+, got %.2f", score2)
	}
}

func TestIsStaleSubset(t *testing.T) {
	emb := parseSignatures(embeddedSignatures)
	if len(emb) < 5 {
		t.Skip("内嵌签名库过小")
	}
	// 旧子集(只留前 3 条)应被判为陈旧
	subset := append([]Signature{}, emb[:3]...)
	if !isStaleSubset(subset) {
		t.Fatal("旧子集未被识别，升级后会被静默回退")
	}
	// 自定义新签名(名字不在内嵌库)不算陈旧
	custom := []Signature{{Name: "my_custom_sig", Product: "X", Category: "http", Confidence: 0.8,
		Source: "local", Match: MatchRule{HTTPBodySubstr: "x"}}}
	if isStaleSubset(custom) {
		t.Fatal("自定义签名被误判为陈旧")
	}
	// 完整库也不算
	if isStaleSubset(emb) {
		t.Fatal("完整库被误判为陈旧")
	}
}
