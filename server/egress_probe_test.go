package server

import (
	"context"
	"testing"
	"time"
)

// 直连探测：能跑通并拿到出口 IP（或明确失败原因），不该 panic。
func TestProbeEgress_Direct(t *testing.T) {
	if testing.Short() {
		t.Skip("跳过网络测试")
	}
	rep := probeEgress(context.Background(), "", "", defaultEgressProbes, 10*time.Second)
	t.Logf("直连: ok=%v exitIP=%q via=%s latency=%dms err=%q",
		rep.OK, rep.ExitIP, rep.Via, rep.LatencyMS, rep.Error)
	for _, p := range rep.Probes {
		t.Logf("  probe: %s -> ip=%q err=%q", p.URL, p.IP, p.Error)
	}
	if !rep.OK && rep.Error == "" && len(rep.Probes) == 0 {
		t.Fatal("既没成功也没错误也没探测记录，实现有问题")
	}
}

// 数字主机名 SSRF 防护（出口探测同样依赖这套判定）
func TestRepeaterLegacyIPv4(t *testing.T) {
	cases := []struct {
		host string
		ok   bool
	}{
		{"2130706433", true}, // 127.0.0.1
		{"0x7f000001", true}, // 十六进制
		{"0177.0.0.1", true}, // 八进制
		{"127.1", true},      // 2 段写法
		{"127.0.0.1", true},
		{"example.com", false},
		{"", false},
		{"256.0.0.1", false}, // 越界
	}
	for _, c := range cases {
		ip, ok := repeaterParseLegacyIPv4(c.host)
		if ok != c.ok {
			t.Errorf("%q: 期望 ok=%v，实际 ok=%v (ip=%v)", c.host, c.ok, ok, ip)
		}
	}
	if !repeaterLooksNumericHost("2130706433") {
		t.Error("2130706433 应该被识别为数字主机")
	}
	if repeaterLooksNumericHost("example.com") {
		t.Error("example.com 不该被识别为数字主机")
	}
}
