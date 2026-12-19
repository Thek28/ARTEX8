//go:build linux

package honeydetect

// Linux 侧实现：AF_INET + IPPROTO_TCP 原始套接字，自己构造 SYN，
// 读回 SYN-ACK 解析栈指纹。需要 CAP_NET_RAW（ARTEX 以 root 运行，默认满足；
// 客户机若降权运行会返回权限错误，调用方按"不可用"处理，不据此下结论）。

import (
	"encoding/binary"
	"encoding/hex"
	"os"
	"fmt"
	"math/rand"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

// ProbeStack 对 addr(host:port) 发一个 SYN 并解析 SYN-ACK。
func ProbeStack(addr string, timeout time.Duration) (StackFP, error) {
	var f StackFP
	f.WindowScale = -1
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return f, fmt.Errorf("地址格式错误: %w", err)
	}
	port, err := net.LookupPort("tcp", portStr)
	if err != nil {
		return f, fmt.Errorf("端口错误: %w", err)
	}
	ips, err := net.LookupIP(host)
	if err != nil || len(ips) == 0 {
		return f, fmt.Errorf("解析失败: %v", err)
	}
	var dst [4]byte
	ok := false
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			copy(dst[:], v4)
			ok = true
			break
		}
	}
	if !ok {
		return f, fmt.Errorf("仅支持 IPv4")
	}

	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_TCP)
	if err != nil {
		return f, fmt.Errorf("原始套接字不可用: %w", err)
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_HDRINCL, 1); err != nil {
		return f, fmt.Errorf("IP_HDRINCL 失败: %w", err)
	}
	tv := unix.NsecToTimeval(timeout.Nanoseconds())
	_ = unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)

	// 源 IP 必须是真的本机出口地址：SOCK_RAW + IP_HDRINCL 下内核不会帮我们填，
	// 填 0.0.0.0 会导致对端把 SYN-ACK 发到 0.0.0.0（我们永远收不到）。
	var src [4]byte
	if u, err := net.Dial("udp", net.JoinHostPort(host, portStr)); err == nil {
		if a, ok := u.LocalAddr().(*net.UDPAddr); ok {
			if v4 := a.IP.To4(); v4 != nil {
				copy(src[:], v4)
			}
		}
		u.Close()
	}

	srcPort := 30000 + rand.Intn(20000)
	seq := rand.Uint32()
	pkt := buildSYN(src, dst, port, srcPort, seq)
	if os.Getenv("ARTEX_STACKFP_DUMP") != "" {
		fmt.Fprintf(os.Stderr, "syn_hex=%s\n", hex.EncodeToString(pkt))
	}
	start := time.Now()
	if err := unix.Sendto(fd, pkt, 0, &unix.SockaddrInet4{Addr: dst}); err != nil {
		return f, fmt.Errorf("发送 SYN 失败: %w", err)
	}

	buf := make([]byte, 2048)
	deadline := time.Now().Add(timeout)
	dbg := os.Getenv("ARTEX_STACKFP_DUMP") != ""
	pkts := 0
	for time.Now().Before(deadline) {
		n, _, err := unix.Recvfrom(fd, buf, 0)
		if err != nil {
			if dbg {
				fmt.Fprintf(os.Stderr, "recv_err=%v after %d pkts\n", err, pkts)
			}
			break
		}
		pkts++
		if dbg && pkts <= 5 {
			ihl := int(buf[0]&0x0f) * 4
			if buf[9] == 6 && n >= ihl+4 {
				fmt.Fprintf(os.Stderr, "pkt%d proto=6 sport=%d dport=%d flags=0x%02x n=%d\n",
					pkts, binary.BigEndian.Uint16(buf[ihl:ihl+2]), binary.BigEndian.Uint16(buf[ihl+2:ihl+4]), buf[ihl+13], n)
			} else {
				fmt.Fprintf(os.Stderr, "pkt%d proto=%d n=%d\n", pkts, buf[9], n)
			}
		}
		if n < 40 {
			continue
		}
		ihl := int(buf[0]&0x0f) * 4
		if buf[9] != 6 || n < ihl+20 {
			continue
		}
		tcp := buf[ihl:n]
		// 回包的源端口 = 我们探测的目标端口；目的端口 = 我们伪造的源端口
		// （之前这两条写反了，导致真正的 SYN-ACK 全被过滤掉）
		if int(binary.BigEndian.Uint16(tcp[0:2])) != port {
			continue
		}
		if int(binary.BigEndian.Uint16(tcp[2:4])) != srcPort {
			continue
		}
		parsed, isSYN, perr := parseTCPSYNReply(buf[:n])
		if perr != nil || !isSYN {
			if dbg {
				fmt.Fprintf(os.Stderr, "parse_skip n=%d err=%v isSYN=%v hex=%x\n", n, perr, isSYN, buf[:n])
			}
			continue
		}
		parsed.RTTms = int(time.Since(start).Milliseconds())
		return parsed, nil
	}
	return f, fmt.Errorf("未收到 SYN-ACK（超时或被过滤）")
}

// buildSYN 构造 IPv4 + TCP SYN 包（选项：MSS/WS/SACK/TS，贴近真实内核）。
func buildSYN(src, dst [4]byte, dstPort, srcPort int, seq uint32) []byte {
	opts := []byte{
		2, 4, 0x05, 0xb4, // MSS 1460
		1, 1, 3, 3, 7, // NOP NOP WS=7
		1, 1, 4, 2, // NOP NOP SACK permitted
		8, 10, 0, 0, 0, 0, 0, 0, 0, 0, // TS（值随意）
	}
	// TCP 选项必须补齐到 4 字节边界：否则数据偏移字段与实际头长度不一致，
	// 对端会按错误的头长解析并把包丢掉（表现为"永远收不到 SYN-ACK"）。
	for len(opts)%4 != 0 {
		opts = append(opts, 1) // NOP 填充
	}
	tcpLen := 20 + len(opts)
	total := 20 + tcpLen
	pkt := make([]byte, total)

	// IPv4
	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:4], uint16(total))
	binary.BigEndian.PutUint16(pkt[4:6], uint16(rand.Intn(65535)))
	binary.BigEndian.PutUint16(pkt[6:8], 0x4000) // DF
	pkt[8] = 64
	pkt[9] = 6
	copy(pkt[12:16], src[:])
	copy(pkt[16:20], dst[:])
	binary.BigEndian.PutUint16(pkt[10:12], ipChecksum(pkt[:20]))

	// TCP
	t := pkt[20:]
	binary.BigEndian.PutUint16(t[0:2], uint16(srcPort))
	binary.BigEndian.PutUint16(t[2:4], uint16(dstPort))
	binary.BigEndian.PutUint32(t[4:8], seq)
	t[12] = byte(tcpLen/4) << 4
	t[13] = 0x02 // SYN
	binary.BigEndian.PutUint16(t[14:16], 64240)
	copy(t[20:], opts)
	binary.BigEndian.PutUint16(t[16:18], tcpChecksum(src, dst, t))
	return pkt
}
