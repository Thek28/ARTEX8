package honeydetect

import (
	"context"
	"testing"
	"time"
)

func TestScoreAuthenticityTiers(t *testing.T) {
	cases := []struct {
		name string
		in   AuthenticityInput
		min  float64
		max  float64
	}{
		{"老域名+证书史+老快照+收录", AuthenticityInput{
			Domain: "acme.com", WhoisAgeDays: 4000, CTCertCount: 50, CTFirstYear: 2015,
			WaybackFirstYear: 2014, SearchHits: 500}, 0.9, 1.0},
		{"新域名什么都没有", AuthenticityInput{
			Domain: "drill-2026.xyz", WhoisAgeDays: 12, CTCertCount: 1, WaybackFirstYear: 0, SearchHits: 0}, 0, 0.1},
		{"只有注册时间", AuthenticityInput{
			Domain: "old-but-quiet.cn", WhoisAgeDays: 800, CTCertCount: 0, SearchHits: -1}, 0.3, 0.31},
		{"IP 目标", AuthenticityInput{Domain: ""}, 0, 0},
	}
	for _, c := range cases {
		got, ev := ScoreAuthenticity(c.in)
		if got < c.min || got > c.max {
			t.Errorf("%s: score=%.2f 期望 [%.2f,%.2f] (%v)", c.name, got, c.min, c.max, ev)
		}
	}
}

func TestAuthenticityVerdict(t *testing.T) {
	if v := AuthenticityVerdict(0.8, false); v == "" {
		t.Fatal("高分应有建议")
	}
	if v := AuthenticityVerdict(0.1, true); v == "" {
		t.Fatal("低分应有建议")
	}
}

func TestDomainFromURL(t *testing.T) {
	cases := map[string]string{
		"https://www.acme.com/path":   "acme.com",
		"http://10.0.0.1:8080/":       "",
		"https://127.0.0.1/":          "",
		"http://intranet.local/x":     "",
		"https://sub.acme.com.cn/a":   "sub.acme.com.cn",
		"http://[::1]:8080/":          "",
		"https://example.co.uk/a?b=1": "example.co.uk",
	}
	for in, want := range cases {
		if got := DomainFromURL(in); got != want {
			t.Errorf("DomainFromURL(%q)=%q want %q", in, got, want)
		}
	}
}

// 采集器只验证"失败不 panic、返回零值"——真实网络查询不适合做单测。
func TestCollectAuthenticityDegradesQuietly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	in := CollectAuthenticity(ctx, "nonexistent-domain-for-test.invalid", time.Second)
	if in.Domain == "" {
		t.Fatal("域名应回填")
	}
	if in.WhoisAgeDays != -1 && in.WhoisAgeDays < 0 {
		t.Fatalf("whois 年龄口径异常: %d", in.WhoisAgeDays)
	}
}
