package db

import (
	"testing"
)

// 端到端验证闸门的三条判据在真实数据形态下的行为。
//
// 这些用例不走 DB（AssetStore 的 SQL 部分需要连接），直接对着
// loadScopeBases + belongs 这两个纯函数跑，用的都是事故现场的真实数据：
//   607 基线 cc.v6x8.com，混进 play.min.io
//   614 基线 4 个根域，混进 winners.club / 2f743j.com
//   616 基线 ecloudstore.com，混进 morph.network / sktime.cn
func TestGateRealWorldCases(t *testing.T) {
	cases := []struct {
		name  string
		bases []TaskScope
		host  string
		ip    string
		want  bool
	}{
		{
			name:  "607 主域子域放行",
			bases: []TaskScope{{Kind: "subdomain", Domain: "cc.v6x8.com"}},
			host:  "admin.v6x8.com", want: true,
		},
		{
			name:  "607 MinIO 公共 demo 站拦截",
			bases: []TaskScope{{Kind: "subdomain", Domain: "cc.v6x8.com"}},
			host:  "play.min.io", want: false,
		},
		{
			name:  "614 随机菠菜站拦截",
			bases: []TaskScope{{Kind: "root_domain", Domain: "fpoker.fun"}},
			host:  "winners.club", want: false,
		},
		{
			name:  "614 另一个随机站拦截",
			bases: []TaskScope{{Kind: "root_domain", Domain: "fpoker.fun"}},
			host:  "2f743j.com", want: false,
		},
		{
			name:  "616 区块链项目拦截",
			bases: []TaskScope{{Kind: "root_domain", Domain: "ecloudstore.com"}},
			host:  "morph.network", want: false,
		},
		{
			name:  "616 主域子域放行",
			bases: []TaskScope{{Kind: "root_domain", Domain: "ecloudstore.com"}},
			host:  "account.ecloudstore.com", want: true,
		},
		{
			name:  "IP 基线内放行",
			bases: []TaskScope{{Kind: "ip", Net: "10.0.0.0/8"}},
			ip:    "10.1.2.3", want: true,
		},
		{
			name:  "IP 基线外拦截",
			bases: []TaskScope{{Kind: "ip", Net: "10.0.0.0/8"}},
			ip:    "8.8.8.8", want: false,
		},
	}

	for _, c := range cases {
		sb := loadScopeBases(c.bases)
		if got := sb.belongs(c.host, c.ip); got != c.want {
			t.Errorf("[%s] belongs(%q,%q) = %v, want %v", c.name, c.host, c.ip, got, c.want)
		}
	}
}

// 公共基础设施黑名单必须全覆盖事故现场出现过的域名。
func TestPublicHostFromIncidents(t *testing.T) {
	incidents := []string{
		"play.min.io",              // 607
		"min.io",                   // 607
		"d2vn6in56mu9he.cloudfront.net", // 614
		"storage.googleapis.com",   // 614
	}
	for _, h := range incidents {
		if !isPublicHost(h) {
			t.Errorf("isPublicHost(%q) 应为 true（事故现场出现过）", h)
		}
	}
	// 目标自己的域不能误判
	for _, h := range []string{"v6x8.com", "ecloudstore.com", "fpoker.fun"} {
		if isPublicHost(h) {
			t.Errorf("isPublicHost(%q) 应为 false（这是目标自己的域）", h)
		}
	}
}
