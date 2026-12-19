package honeydetect

// SSH host key 采集：只为了拿公钥，不做认证、不建会话。
//
// 说明：一次真实 SSH 握手在认证前就会交换 host key，所以这里用一个必然失败的
// 认证方式（假口令）走到「握手完成、认证失败」，HostKeyCallback 已在握手阶段
// 把公钥记下来——不会在目标上留下登录失败之外的痕迹。

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// probeHostKey 返回 host key 类型、SHA256 指纹、位长与失败原因。
func probeHostKey(addr string, timeout time.Duration) (ktype, fingerprint string, bits int, errMsg string) {
	var got ssh.PublicKey
	cfg := &ssh.ClientConfig{
		User: "artex-fp",
		Auth: []ssh.AuthMethod{ssh.Password("artex-fp-probe")}, // 必然失败，只为推进握手
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			got = key
			return nil
		},
		Timeout: timeout,
	}

	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return "", "", 0, "拨号失败"
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	client, _, _, hsErr := ssh.NewClientConn(conn, addr, cfg)
	if client != nil {
		_ = client.Close()
	}

	if got != nil {
		return got.Type(), HostKeyFingerprint(got.Marshal()), publicKeyBits(got), ""
	}
	if hsErr != nil {
		return "", "", 0, shortErr(hsErr)
	}
	return "", "", 0, "握手未返回 host key"
}

// publicKeyBits 估算密钥位长（用于识别 1024 位 RSA 这类老实现）。
func publicKeyBits(k ssh.PublicKey) int {
	cpk, ok := k.(ssh.CryptoPublicKey)
	if !ok {
		return 0
	}
	switch v := cpk.CryptoPublicKey().(type) {
	case *rsa.PublicKey:
		return v.N.BitLen()
	case *ecdsa.PublicKey:
		return v.Curve.Params().BitSize
	case ed25519.PublicKey:
		return 256
	}
	return 0
}

func shortErr(err error) string {
	s := err.Error()
	if len(s) > 80 {
		s = s[:80] + "…"
	}
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// HostKeyReuse 描述「同一把 host key 出现在多少台不同主机上」。
type HostKeyReuse struct {
	Fingerprint string `json:"fingerprint"`
	HostCount   int    `json:"host_count"`
	Hosts       []string `json:"hosts,omitempty"`
}

// ScoreHostKeyReuse 把复用情况折算成置信度：蜜罐池/克隆集群最硬的破绽。
//
// 口径（宁松不严，避免把 CDN/负载均衡误判）：
//   - 2 台复用：+0.10（可能是同一主机的多 IP/备份机）
//   - 3 台及以上：+0.25（同一 host key 出现在 3+ 台"独立"主机上，绝大多数是蜜罐场）
func ScoreHostKeyReuse(r HostKeyReuse) (float64, string) {
	switch {
	case r.HostCount >= 3:
		return 0.25, fmt.Sprintf("ssh_hostkey_reused: 同一 host key (%s) 出现在 %d 台主机上（蜜罐池特征）", short(fp(r.Fingerprint)), r.HostCount)
	case r.HostCount == 2:
		return 0.10, fmt.Sprintf("ssh_hostkey_shared: 同一 host key (%s) 出现在 2 台主机上（可能是同机多 IP）", short(fp(r.Fingerprint)))
	}
	return 0, ""
}

func fp(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func short(s string) string {
	if len(s) <= 24 {
		return s
	}
	return s[:24] + "…"
}
