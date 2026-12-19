package honeydetect

import "testing"

func TestLeadsFromPage(t *testing.T) {
	body := `<a href="/admin">后台</a>
<script src="https://cdn.realcorp.com/app.js"></script>
<img src="https://realcorp.com:8443/logo.png">
<a href="https://mail.realcorp.com/owa">邮箱</a>
<link href="/static/app.css" rel="stylesheet">
<a href="javascript:void(0)">x</a>
<a href="https://cdn.realcorp.com/other.js">dup</a>`
	leads := LeadsFromPage("http://10.0.0.5:8080/", body)
	got := map[string]bool{}
	for _, l := range leads {
		got[l.Value] = true
	}
	for _, want := range []string{"cdn.realcorp.com", "realcorp.com", "mail.realcorp.com"} {
		if !got[want] {
			t.Errorf("缺少候选 %s (got %v)", want, got)
		}
	}
	if len(leads) != 3 {
		t.Errorf("应去重同域, got %d: %v", len(leads), leads)
	}
}

func TestLeadsFromCertSAN(t *testing.T) {
	leads := LeadsFromCertSAN([]string{"*.realcorp.com", "realcorp.com", "oa.realcorp.com", "localhost"}, "honeypot.realcorp.com")
	// *.realcorp.com 与 realcorp.com 归一后去重；localhost 不是域名被丢掉 → 2 条
	if len(leads) != 2 {
		t.Fatalf("SAN 展开数量不对: %v", leads)
	}
	if leads[0].Weight < 0.6 {
		t.Errorf("证书 SAN 权重应最高: %v", leads[0])
	}
}

func TestSubnetCandidates(t *testing.T) {
	got := SubnetCandidates("10.0.0.5", 3)
	if len(got) != 3 {
		t.Fatalf("应返回 3 个: %v", got)
	}
	for _, ip := range got {
		if ip == "10.0.0.5" {
			t.Error("不应包含自身")
		}
	}
	if len(SubnetCandidates("not-an-ip", 3)) != 0 {
		t.Error("非法 IP 应返回空")
	}
}

func TestRankLeads(t *testing.T) {
	in := []Lead{
		{Value: "a.com", Kind: "domain", Source: "page_ref", Weight: 0.55},
		{Value: "b.com", Kind: "domain", Source: "cert_san", Weight: 0.7},
		{Value: "a.com", Kind: "domain", Source: "cert_san", Weight: 0.7},
	}
	out := RankLeads(in, 10)
	if len(out) != 2 {
		t.Fatalf("应去重到 2 条: %v", out)
	}
	if out[0].Value != "a.com" && out[0].Value != "b.com" {
		t.Fatalf("排序异常: %v", out)
	}
	if len(RankLeads(in, 1)) != 1 {
		t.Error("limit 未生效")
	}
}
