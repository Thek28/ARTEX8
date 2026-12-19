package honeydetect

import (
	"encoding/binary"
	"testing"
)

// buildKexInit 构造一个 KEXINIT 载荷用于测试解析。
func buildKexInit(lists [][]string, follow bool) []byte {
	buf := make([]byte, 0, 256)
	buf = append(buf, msgKexInit)
	buf = append(buf, make([]byte, 16)...) // cookie
	for _, l := range lists {
		s := joinComma(l)
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(s)))
		buf = append(buf, n[:]...)
		buf = append(buf, s...)
	}
	for len(lists) < 10 {
		var zero [4]byte
		buf = append(buf, zero[:]...)
		lists = append(lists, nil)
	}
	if follow {
		buf = append(buf, 1)
	} else {
		buf = append(buf, 0)
	}
	return buf
}

func joinComma(l []string) string {
	out := ""
	for i, s := range l {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

func TestParseKexInit(t *testing.T) {
	lists := [][]string{
		{"curve25519-sha256", "ecdh-sha2-nistp256"},
		{"ssh-ed25519", "rsa-sha2-512"},
		{"chacha20-poly1305@openssh.com"},
		{"chacha20-poly1305@openssh.com"},
		{"hmac-sha2-256"},
		{"hmac-sha2-256"},
		{"none"},
		{"none"},
		{},
		{},
	}
	pkt := buildKexInit(lists, false)
	fp := &SSHFP{}
	if err := parseKexInit(pkt, fp); err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(fp.Kex) != 2 || fp.Kex[0] != "curve25519-sha256" {
		t.Fatalf("kex 解析错误: %v", fp.Kex)
	}
	if len(fp.HostKeyAlgs) != 2 || fp.HostKeyAlgs[1] != "rsa-sha2-512" {
		t.Fatalf("hostkey 解析错误: %v", fp.HostKeyAlgs)
	}
	if fp.FirstKexFllw {
		t.Fatal("first_kex_follows 应为 false")
	}
}

func TestParseKexInitTruncated(t *testing.T) {
	fp := &SSHFP{}
	if err := parseKexInit([]byte{20, 1, 2, 3}, fp); err == nil {
		t.Fatal("截断包应报错")
	}
}

func TestScoreSSHShortKex(t *testing.T) {
	fp := &SSHFP{
		Banner:      "SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.6",
		Kex:         []string{"curve25519-sha256", "diffie-hellman-group14-sha1"},
		HostKeyAlgs: []string{"ssh-ed25519"},
	}
	score, ev := ScoreSSH(fp)
	if score <= 0 || len(ev) == 0 {
		t.Fatalf("短 kex 表应命中，score=%v ev=%v", score, ev)
	}
}

func TestScoreSSHRealOpenSSHClean(t *testing.T) {
	// 真实 OpenSSH 9.6 的典型算法表：不应产生任何蜜罐分。
	fp := &SSHFP{
		Banner: "SSH-2.0-OpenSSH_9.6p1 Ubuntu-3ubuntu13.20",
		Kex: []string{"sntrup761x25519-sha512@openssh.com", "curve25519-sha256", "curve25519-sha256@libssh.org",
			"ecdh-sha2-nistp256", "ecdh-sha2-nistp384", "ecdh-sha2-nistp521",
			"diffie-hellman-group-exchange-sha256", "diffie-hellman-group16-sha512",
			"diffie-hellman-group18-sha512", "diffie-hellman-group14-sha256"},
		HostKeyAlgs: []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "rsa-sha2-512", "rsa-sha2-256"},
	}
	score, ev := ScoreSSH(fp)
	if score != 0 {
		t.Fatalf("真实 OpenSSH 不应命中，score=%v ev=%v", score, ev)
	}
}

func TestScoreSSHBannerHostkeyMismatch(t *testing.T) {
	fp := &SSHFP{
		Banner:      "SSH-2.0-OpenSSH_9.6",
		Kex:         []string{"curve25519-sha256", "ecdh-sha2-nistp256", "diffie-hellman-group14-sha256"},
		HostKeyAlgs: []string{"ssh-rsa"},
	}
	score, ev := ScoreSSH(fp)
	if score < 0.3 {
		t.Fatalf("banner 与 hostkey 矛盾应给出较高分，score=%v ev=%v", score, ev)
	}
}

func TestScoreHostKeyReuse(t *testing.T) {
	if s, _ := ScoreHostKeyReuse(HostKeyReuse{HostCount: 1}); s != 0 {
		t.Fatal("单台不应命中")
	}
	if s, _ := ScoreHostKeyReuse(HostKeyReuse{HostCount: 3}); s < 0.2 {
		t.Fatal("3 台复用应命中")
	}
}
