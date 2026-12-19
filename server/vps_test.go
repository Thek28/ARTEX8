package server

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/pem"
	"net/url"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/notify"
	"golang.org/x/crypto/ssh"
)

// 私钥只以掩码出接口：原文绝不出现在 DTO 里；掩码用公钥指纹（SHA256:xxxx）便于认钥匙。
func TestVPSDTOMasksKey(t *testing.T) {
	// 生成一把真钥匙，走"可解析"的分支（假 PEM 会落到尾 6 位兜底，那是另一条路径）。
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(block))

	v := &db.VPSHost{ID: 7, Label: "vps-hk", Host: "1.2.3.4", Port: 22, User: "root", SSHKey: keyPEM, Enabled: true}
	dto := vpsDTO(v)
	if dto["has_key"] != true {
		t.Fatal("应报告 has_key=true")
	}
	masked, _ := dto["ssh_key_masked"].(string)
	if !strings.HasPrefix(masked, notify.MaskedPrefix) || !strings.Contains(masked, "SHA256:") {
		t.Fatalf("掩码应为 %q + 公钥指纹，得到 %q", notify.MaskedPrefix, masked)
	}
	// 指纹与 ssh-keygen -lf 的口径一致（公钥 marshal 后 sha256 的 base64 前 12 位）
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(signer.PublicKey().Marshal())
	fp := base64.RawStdEncoding.EncodeToString(sum[:])[:12]
	if !strings.Contains(masked, fp) {
		t.Fatalf("指纹应与公钥一致：期望含 %s，得到 %q", fp, masked)
	}
	// 私钥正文（PEM 中间那一大段 base64）不得出现在任何回传字段里
	start := strings.IndexByte(keyPEM, 10) + 1 // 10 = LF
	end := strings.LastIndexByte(keyPEM, 10)
	body := keyPEM[start:end]
	for k, val := range dto {
		if s, ok := val.(string); ok && strings.Contains(s, body) {
			t.Fatalf("字段 %s 泄漏了私钥原文", k)
		}
	}
}

// 掩码值回传 = 保留原私钥（不能被"保存编辑表单"顺手清空）；显式新值才覆盖。
func TestVPSBuildKeepsKeyOnMaskedOrEmpty(t *testing.T) {
	cur := &db.VPSHost{ID: 1, Label: "vps", Host: "1.2.3.4", Port: 22, User: "root",
		SSHKey: "OLDKEY", Enabled: true, PreferCallback: true}

	// buildVPSFromRequest 的契约：req 是【调用方已合并过 cur 的完整值】（pgUpdateVPS 负责合并），
	// 它只做归一化+校验，不负责"未提供的字段保持原样"。
	got, err := buildVPSFromRequest(cur, vpsReq{Label: "vps", Host: "1.2.3.4", Port: 22, User: "root",
		PreferCallback: true, Enabled: &cur.Enabled, SSHKey: notify.MaskedPrefix + ":…abc123"})
	if err != nil {
		t.Fatal(err)
	}
	// 不变式：掩码值绝不能变成新私钥（既不能是掩码串本身，也不能把原值改坏）。
	if vpsKeyIsMasked(got.SSHKey) {
		t.Fatalf("掩码被当成新私钥写进去了：%q", got.SSHKey)
	}
	if got.SSHKey != "" && got.SSHKey != "OLDKEY" {
		t.Fatalf("掩码回传不该改动私钥，得到 %q", got.SSHKey)
	}
	if got.PreferCallback != true || got.Host != "1.2.3.4" {
		t.Fatal("其余字段应原样保留")
	}

	// 显式新私钥：覆盖。
	got2, _ := buildVPSFromRequest(cur, vpsReq{Host: "1.2.3.4", Port: 22, SSHKey: "NEWKEY"})
	if got2.SSHKey != "NEWKEY" {
		t.Fatalf("显式新私钥应覆盖，得到 %q", got2.SSHKey)
	}
}

// 校验：主机必填、端口范围、用户名/名称兜底。
func TestVPSBuildValidation(t *testing.T) {
	if _, err := buildVPSFromRequest(nil, vpsReq{Host: "  "}); err == nil {
		t.Fatal("空主机应报错")
	}
	if _, err := buildVPSFromRequest(nil, vpsReq{Host: "h", Port: 70000}); err == nil {
		t.Fatal("端口越界应报错")
	}
	v, err := buildVPSFromRequest(nil, vpsReq{Host: "1.2.3.4"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Port != 22 || v.User != "root" {
		t.Fatalf("默认值应为 22/root，得到 %d/%s", v.Port, v.User)
	}
	if v.Label != "1.2.3.4" {
		t.Fatalf("名称留空应兜底成主机名，得到 %q", v.Label)
	}
	if !v.Enabled {
		t.Fatal("新建默认启用")
	}
}

// vpsLabel 兜底显示名。
func TestVPSLabelFallback(t *testing.T) {
	if got := vpsLabel(&db.VPSHost{Host: "1.2.3.4"}); got != "1.2.3.4" {
		t.Fatalf("空名称应回落到 host，得到 %q", got)
	}
	if got := vpsLabel(&db.VPSHost{Label: "vps-hk", Host: "1.2.3.4"}); got != "vps-hk" {
		t.Fatalf("有名称应用名称，得到 %q", got)
	}
}

// 口令凭据同样只回掩码，且【不给任何尾位提示】——口令不像公钥指纹那样可公开辨识，
// 回一个字符都是泄漏。
func TestVPSDTOMasksPassword(t *testing.T) {
	const pw = "test-P@ssw0rd-not-real"
	v := &db.VPSHost{ID: 1, Host: "1.2.3.4", Port: 22, User: "root", SSHPassword: pw, Enabled: true}
	dto := vpsDTO(v)
	if dto["has_password"] != true {
		t.Fatal("应报告 has_password=true")
	}
	masked, _ := dto["password_masked"].(string)
	if masked == "" || !strings.HasPrefix(masked, notify.MaskedPrefix) {
		t.Fatalf("口令掩码异常：%q", masked)
	}
	for _, frag := range []string{"Q!", "qw12", "12x@", "qw12x"} {
		if strings.Contains(masked, frag) {
			t.Fatalf("口令掩码泄漏片段 %q：%q", frag, masked)
		}
	}
	for k, val := range dto {
		if s, ok := val.(string); ok && strings.Contains(s, pw) {
			t.Fatalf("字段 %s 泄漏了口令原文", k)
		}
	}
}

// 认证方式：只有口令也能登；两样都没有时给出可操作的报错；私钥+口令都填 → 两个方法（私钥在前）。
func TestVPSAuthMethods(t *testing.T) {
	s := &Server{}
	if ms, err := s.vpsAuthMethods(&db.VPSHost{SSHPassword: "pw"}); err != nil || len(ms) != 1 {
		t.Fatalf("只有口令时应产生 1 个认证方法：%v %d", err, len(ms))
	}
	if _, err := s.vpsAuthMethods(&db.VPSHost{}); err == nil ||
		!strings.Contains(err.Error(), "VPS") {
		t.Fatalf("无凭据应报错且提示去哪配，得到 %v", err)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := s.vpsAuthMethods(&db.VPSHost{SSHKey: string(pem.EncodeToMemory(block)), SSHPassword: "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 {
		t.Fatalf("私钥+口令应产生两个认证方法（私钥优先、口令兜底），得到 %d", len(ms))
	}
}

// SOCKS5 类型：账号必填、端口默认 1080、出口 URL 里口令必须 URL 编码（否则 @ : 会把 URL 串位）。
func TestVPSSocks5BuildAndEgressURL(t *testing.T) {
	if _, err := buildVPSFromRequest(nil, vpsReq{Kind: "socks5", Host: "1.2.3.4"}); err == nil {
		t.Fatal("SOCKS5 缺账号应报错")
	}
	v, err := buildVPSFromRequest(nil, vpsReq{Kind: "socks5", Host: "1.2.3.4", SocksUser: "dga02", SocksPassword: "p@ss:w0rd"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Kind != "socks5" || v.Port != 1080 {
		t.Fatalf("SOCKS5 默认端口应为 1080，得到 %d", v.Port)
	}
	if v.User != "" {
		t.Fatal("SOCKS5 不该写 SSH 用户名")
	}
	u := vpsEgressURL(v)
	pu, err := url.Parse(u)
	if err != nil {
		t.Fatalf("真实出口 URL 不可解析: %v (%q)", err, u)
	}
	if pw, _ := pu.User.Password(); pw != "p@ss:w0rd" {
		t.Fatalf("解析回来的口令不一致: %q（说明没做 URL 编码）", pw)
	}
	if pu.Host != "1.2.3.4:1080" {
		t.Fatalf("出口 URL 主机端口不对: %q", pu.Host)
	}
	// ssh 类型没有出口 URL
	if got := vpsEgressURL(&db.VPSHost{Kind: "ssh", Host: "1.2.3.4", Port: 22}); got != "" {
		t.Fatalf("ssh 类型不该有出口 URL: %q", got)
	}
	// 回显版必须掩码口令
	m := vpsEgressURLMasked(v)
	if strings.Contains(m, "p@ss") || strings.Contains(m, "w0rd") {
		t.Fatalf("回显的出口 URL 泄漏了口令: %q", m)
	}
	if !strings.Contains(m, notify.MaskedPrefix) || !strings.Contains(m, "dga02") {
		t.Fatalf("回显的出口 URL 应为「账号明文 + 口令掩码」: %q", m)
	}
}

// SOCKS5 口令同样只回掩码；DTO 里除 egress_url（掩码版）外不得出现真口令。
func TestVPSSocksPasswordMasked(t *testing.T) {
	const pw = "Rp4$wN81zT"
	v := &db.VPSHost{ID: 2, Kind: "socks5", Host: "1.2.3.4", Port: 1080,
		SocksUser: "dga02", SocksPassword: pw, Enabled: true, PreferEgress: true}
	dto := vpsDTO(v)
	if dto["has_socks_password"] != true || dto["kind"] != "socks5" || dto["prefer_egress"] != true {
		t.Fatalf("DTO 缺少类型/口令标记: %+v", dto)
	}
	for k, val := range dto {
		if s, ok := val.(string); ok && strings.Contains(s, pw) {
			t.Fatalf("字段 %s 泄漏了 SOCKS5 口令", k)
		}
	}
}
