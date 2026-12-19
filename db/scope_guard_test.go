package db

import "testing"

// 归属判定是这次修复的核心 —— 它决定"哪些自动发现的资产能进任务范围"。
// 这几个用例都来自真实事故现场：
//   607 的基线只有 cc.v6x8.com 一条，混进了 play.min.io
//   614/616 的基线 1-4 条，auto 涨到 150+ 条
func TestScopeBelongs(t *testing.T) {
	bases := loadScopeBases([]TaskScope{
		{Kind: "subdomain", Domain: "cc.v6x8.com", Source: "agent"},
		{Kind: "ip", Net: "154.219.121.53/32", Source: "agent"},
	})

	cases := []struct {
		name   string
		domain string
		ip     string
		want   bool
	}{
		// ✅ 同根域的子域 —— 正常横向，必须放行
		{"同根子域", "admin.v6x8.com", "", true},
		{"同根子域2", "api.v6x8.com", "", true},
		{"基线本身", "cc.v6x8.com", "", true},
		{"根域", "v6x8.com", "", true},
		// ✅ 基线 IP 网段内
		{"同 IP", "", "154.219.121.53", true},
		// ❌ 第三方基础设施
		{"min.io", "play.min.io", "", false},
		{"github", "raw.githubusercontent.com", "", false},
		{"cloudflare", "cdnjs.cloudflare.com", "", false},
		// ❌ 完全无关的域名
		{"无关站", "evil.com", "", false},
		{"无关菠菜", "2f743j.com", "", false},
		{"morph", "morph.network", "", false},
		// ❌ 无关 IP
		{"无关 IP", "", "8.8.8.8", false},
	}

	for _, c := range cases {
		got := bases.belongs(c.domain, c.ip)
		if got != c.want {
			t.Errorf("[%s] belongs(%q,%q) = %v, want %v", c.name, c.domain, c.ip, got, c.want)
		}
	}
}

// 根域提取要能处理两级后缀（co.uk / com.cn 等），否则会把
// a.example.co.uk 判成跟 example.co.uk 不同根域。
func TestRootDomainOf(t *testing.T) {
	cases := map[string]string{
		"cc.v6x8.com":          "v6x8.com",
		"a.b.example.com":      "example.com",
		"example.com":          "example.com",
		"shop.example.co.uk":   "example.co.uk",
		"www.example.com.cn":   "example.com.cn",
		"154.219.121.53":       "", // IP 没有根域
		"":                     "",
	}
	for in, want := range cases {
		if got := rootDomainOf(in); got != want {
			t.Errorf("rootDomainOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// 公共域名判定
func TestIsPublicHost(t *testing.T) {
	yes := []string{"min.io", "play.min.io", "github.com", "raw.githubusercontent.com", "cdnjs.cloudflare.com"}
	no := []string{"v6x8.com", "cc.v6x8.com", "mycompany.cn", "evil.com"}
	for _, d := range yes {
		if !isPublicHost(d) {
			t.Errorf("isPublicHost(%q) 应为 true", d)
		}
	}
	for _, d := range no {
		if isPublicHost(d) {
			t.Errorf("isPublicHost(%q) 应为 false", d)
		}
	}
}
