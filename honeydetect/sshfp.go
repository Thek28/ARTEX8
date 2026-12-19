// Package honeydetect —— L1.5「协议指纹层」：SSH 算法表 + host key 指纹。
//
// 为什么需要这一层：
//   L1 静态签名只能匹配「默认 banner」，改一行 banner 就失效；
//   L2 行为探针要发几十个请求，成本高且容易被限速。
//   SSH 握手的第一包（KEXINIT）是无法伪造的——蜜罐要么照抄某个开源实现
//   （算法表就是那个实现的指纹），要么自研（算法表通常残缺、顺序异常），
//   加上 host key：一个蜜罐池常常几十台「不同主机」共用同一把 host key。
//
// 本层只做「一次 TCP + 一次握手」，不发认证、不触发登录日志。

package honeydetect

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// SSHFP 是一台主机 SSH 层的结构化指纹。
type SSHFP struct {
	Banner string `json:"banner"` // 服务端版本行，如 SSH-2.0-OpenSSH_8.9p1 Ubuntu-3ubuntu0.6

	Kex          []string `json:"kex"`            // 密钥交换算法（顺序即服务端偏好）
	HostKeyAlgs  []string `json:"hostkey_algs"`   // 主机密钥算法
	CiphersC2S   []string `json:"ciphers_c2s"`    // 客户端→服务端加密
	CiphersS2C   []string `json:"ciphers_s2c"`    // 服务端→客户端加密
	MACsC2S      []string `json:"macs_c2s"`       // 客户端→服务端 MAC
	MACsS2C      []string `json:"macs_s2c"`       // 服务端→客户端 MAC
	CompC2S      []string `json:"comp_c2s"`       // 压缩
	FirstKexFllw bool     `json:"first_kex_follows"` // 首包跟随标志（异常实现常见 true）

	HostKeyType   string `json:"hostkey_type,omitempty"`   // ssh-ed25519 / ssh-rsa / ecdsa-...
	HostKeySHA256 string `json:"hostkey_sha256,omitempty"` // SHA256:base64，跨主机复用检测用
	HostKeyBits   int    `json:"hostkey_bits,omitempty"`
	HostKeyErr    string `json:"hostkey_err,omitempty"` // 拿不到 host key 的原因（握手被拦/超时）
}

// ProbeSSHFingerprint 对 addr 做一次 SSH 指纹采集：
//  1. 读服务端版本行；
//  2. 读第一包 KEXINIT，解出八张算法表；
//  3. 再做一次握手，仅为了拿到 host key（不认证、不登录）。
//
// 任何一步失败都返回已采集到的部分 + 错误，由调用方决定是否降级。
func ProbeSSHFingerprint(addr string, timeout time.Duration) (*SSHFP, error) {
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	fp := &SSHFP{}

	// ---- 1+2：版本行与 KEXINIT ----
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return fp, fmt.Errorf("拨号失败: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if fp.Banner, err = readSSHVersion(conn); err != nil {
		conn.Close()
		return fp, fmt.Errorf("读版本行失败: %w", err)
	}
	// 关键：服务端发完 banner 会等客户端的版本行，不回就永远收不到 KEXINIT。
	if _, err := conn.Write([]byte("SSH-2.0-ARTEXFP_1.0\r\n")); err != nil {
		conn.Close()
		return fp, fmt.Errorf("发送版本行失败: %w", err)
	}
	pkt, err := readSSHPacket(conn)
	conn.Close()
	if err != nil {
		return fp, fmt.Errorf("读 KEXINIT 失败: %w", err)
	}
	if len(pkt) == 0 || pkt[0] != msgKexInit {
		return fp, fmt.Errorf("首包不是 KEXINIT (type=%v)", firstByte(pkt))
	}
	if err := parseKexInit(pkt, fp); err != nil {
		return fp, fmt.Errorf("解析 KEXINIT 失败: %w", err)
	}

	// ---- 3：host key ----
	fp.HostKeyType, fp.HostKeySHA256, fp.HostKeyBits, fp.HostKeyErr = probeHostKey(addr, timeout)

	return fp, nil
}

const msgKexInit = 20

func firstByte(b []byte) any {
	if len(b) == 0 {
		return "empty"
	}
	return b[0]
}

// readSSHVersion 读服务端版本行（允许前面有若干非 SSH- 前缀的杂行）。
func readSSHVersion(r io.Reader) (string, error) {
	buf := make([]byte, 0, 256)
	one := make([]byte, 1)
	for len(buf) < 1024 {
		if _, err := io.ReadFull(r, one); err != nil {
			return "", err
		}
		if one[0] == '\n' {
			line := strings.TrimRight(string(buf), "\r")
			if strings.HasPrefix(line, "SSH-") {
				return line, nil
			}
			buf = buf[:0]
			continue
		}
		buf = append(buf, one[0])
	}
	return "", fmt.Errorf("未找到版本行")
}

// readSSHPacket 读一个 SSH 二进制包（4 字节长度 + 填充长度 + 载荷）。
func readSSHPacket(r io.Reader) ([]byte, error) {
	hdr := make([]byte, 5)
	if _, err := io.ReadFull(r, hdr); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:4])
	if n == 0 || n > 1<<16 {
		return nil, fmt.Errorf("包长度异常: %d", n)
	}
	pad := int(hdr[4])
	rest := make([]byte, int(n)-1)
	if _, err := io.ReadFull(r, rest); err != nil {
		return nil, err
	}
	if pad >= len(rest) {
		return nil, fmt.Errorf("填充长度异常: pad=%d len=%d", pad, len(rest))
	}
	return rest[:len(rest)-pad], nil
}

// parseKexInit 解析 KEXINIT 载荷（SSH_MSG_KEXINIT，RFC 4253 §7.1）。
func parseKexInit(p []byte, fp *SSHFP) error {
	if len(p) < 17 {
		return fmt.Errorf("载荷过短: %d", len(p))
	}
	pos := 17 // type(1) + cookie(16)
	lists := make([][]string, 10)
	for i := 0; i < 10; i++ {
		l, n, err := readNameList(p[pos:])
		if err != nil {
			return fmt.Errorf("第 %d 张算法表: %w", i, err)
		}
		lists[i] = l
		pos += n
	}
	if pos < len(p) {
		fp.FirstKexFllw = p[pos] != 0
	}
	fp.Kex = lists[0]
	fp.HostKeyAlgs = lists[1]
	fp.CiphersC2S = lists[2]
	fp.CiphersS2C = lists[3]
	fp.MACsC2S = lists[4]
	fp.MACsS2C = lists[5]
	fp.CompC2S = lists[6]
	return nil
}

// readNameList 读一个 name-list（4 字节长度 + 逗号分隔的字符串）。
func readNameList(b []byte) ([]string, int, error) {
	if len(b) < 4 {
		return nil, 0, fmt.Errorf("长度字段不全")
	}
	n := int(binary.BigEndian.Uint32(b[:4]))
	if n < 0 || 4+n > len(b) {
		return nil, 0, fmt.Errorf("声明长度 %d 超出剩余 %d", n, len(b)-4)
	}
	if n == 0 {
		return nil, 4, nil
	}
	raw := string(b[4 : 4+n])
	return strings.Split(raw, ","), 4 + n, nil
}

// ScoreSSH 把 SSH 指纹映射成蜜罐置信度与证据。
//
// 判据都来自「蜜罐实现与真实 OpenSSH 的客观差异」，每条都在 Evidence 里写清依据，
// 便于复核与误报回收；不做"猜"。
func ScoreSSH(fp *SSHFP) (score float64, evidence []string) {
	if fp == nil {
		return 0, nil
	}
	add := func(s float64, why string) {
		score += s
		evidence = append(evidence, why)
	}

	// 判据 1：算法表残缺。真实 OpenSSH 每个版本都会给出十几到二十几条 kex；
	// 只有个位数通常是自研/简化实现的蜜罐（如 Paramiko 老版本、自制 socket 服务）。
	if n := len(fp.Kex); n > 0 && n <= 4 {
		add(0.25, fmt.Sprintf("ssh_kex_table_short: 仅 %d 条 kex 算法（真实 OpenSSH 通常 >10 条）", n))
	}

	// 判据 2：出现早已废弃的算法组合。现代 OpenSSH 默认已移除 group1-sha1；
	// 蜜罐为了兼容老客户端常常全量放开，形成"老算法 + 新算法"并存。
	if contains(fp.Kex, "diffie-hellman-group1-sha1") {
		modern := contains(fp.Kex, "curve25519-sha256") || contains(fp.Kex, "sntrup761x25519-sha512@openssh.com")
		if modern {
			add(0.3, "ssh_legacy_kex_with_modern: 同时提供 group1-sha1 与现代 kex（真实 OpenSSH 不会这样配）")
		} else {
			add(0.15, "ssh_legacy_kex_only: 只提供已废弃的 kex 算法")
		}
	}

	// 判据 3：banner 与 host key 算法矛盾。
	// OpenSSH ≥ 8.8 默认不再提供 ssh-rsa（SHA-1）主机密钥；若 banner 声称 9.x
	// 而 hostkey_algs 只有 ssh-rsa，说明是伪装的（Cowrie 类实现常见）。
	if strings.Contains(fp.Banner, "OpenSSH_9") && len(fp.HostKeyAlgs) > 0 && !hasNonRSASSH(fp.HostKeyAlgs) {
		add(0.35, "ssh_banner_hostkey_mismatch: banner 声称 OpenSSH 9.x，但只提供 ssh-rsa 主机密钥")
	}

	// 判据 4：host key 类型不在其声明的算法表里——握手实现与 KEXINIT 不一致。
	if fp.HostKeyType != "" && len(fp.HostKeyAlgs) > 0 && !contains(fp.HostKeyAlgs, fp.HostKeyType) {
		add(0.3, fmt.Sprintf("ssh_hostkey_not_advertised: 实际 %s 未出现在 hostkey_algs 中", fp.HostKeyType))
	}

	// 判据 5：握手能拿到 host key，但 KEXINIT 之后就没有下文（拿不到 host key）
	// 且不是网络原因——多见于只会发固定首包的"假服务"。
	if fp.HostKeyType == "" && fp.HostKeyErr != "" && len(fp.Kex) > 0 {
		add(0.1, "ssh_hostkey_unavailable: 能出 KEXINIT 但握手拿不到 host key（"+fp.HostKeyErr+"）")
	}

	if score > 1 {
		score = 1
	}
	return score, evidence
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// hasNonRSASSH 判断主机密钥算法表里是否有 ssh-rsa 之外的现代算法。
func hasNonRSASSH(algs []string) bool {
	for _, a := range algs {
		switch {
		case strings.HasPrefix(a, "ssh-ed25519"),
			strings.HasPrefix(a, "ecdsa-sha2-"),
			strings.HasPrefix(a, "rsa-sha2-"),
			strings.HasPrefix(a, "sk-ssh-ed25519"),
			strings.HasPrefix(a, "sk-ecdsa-"):
			return true
		}
	}
	return false
}

// HostKeyFingerprint 计算 SHA256 指纹字符串（与 ssh-keygen -lf 一致）。
func HostKeyFingerprint(key []byte) string {
	sum := sha256.Sum256(key)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}
