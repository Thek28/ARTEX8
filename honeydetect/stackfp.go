package honeydetect

// L1.5「网络栈指纹层」：只看 TCP SYN-ACK 的 IP/TCP 头与选项，判断对端是不是
// 真实内核协议栈。
//
// 为什么有效：
//   蜜罐（honeyd / 各类用户态仿真、容器里的假服务）通常由用户态程序构造回包，
//   它们的 SYN-ACK 在 MSS、窗口、时间戳、DF 位、TTL 上与真实内核栈有明显差异；
//   而真实内核的输出由同一套算法生成，很难逐台伪造得一模一样。
//
// 只发一个 SYN，不建连接、不发应用层数据——对目标日志的可见度等同于一次端口探测。

import (
	"encoding/binary"
	"fmt"
)

// StackFP 是一次 SYN-ACK 的结构化指纹。
type StackFP struct {
	TTL         int      `json:"ttl"`
	Window      int      `json:"window"`
	MSS         int      `json:"mss"`          // 0 = 未提供 MSS 选项
	WindowScale int      `json:"window_scale"` // -1 = 未提供窗口缩放
	SackPerm    bool     `json:"sack_permitted"`
	Timestamps  bool     `json:"timestamps"`
	DF          bool     `json:"df"`      // IP 头 Don't Fragment
	Options     []string `json:"options"` // TCP 选项名序列，便于人工核对
	RTTms       int      `json:"rtt_ms"`
}

// ScoreStack 把栈指纹映射成置信度与证据（宁松不严：单条最多 0.2）。
func ScoreStack(f StackFP) (score float64, evidence []string) {
	if f.Window == 0 && len(f.Options) == 0 {
		return 0, nil // 没采到有效回包，不下结论
	}
	add := func(s float64, why string) {
		score += s
		evidence = append(evidence, why)
	}

	// 真实内核栈在 SYN-ACK 里一定带 MSS；缺 MSS 基本只能是用户态构造的包。
	if f.MSS == 0 {
		add(0.20, "stack_no_mss: SYN-ACK 未携带 MSS 选项（真实内核栈必有）")
	}

	// 完全没有任何 TCP 选项，同样是用户态仿真的常见形态。
	if len(f.Options) == 0 && f.MSS == 0 {
		add(0.15, "stack_no_tcp_options: SYN-ACK 无任何 TCP 选项")
	}

	// 窗口为 0 却完成三次握手的前半段：用户态实现忘了填窗口。
	if f.Window == 0 {
		add(0.15, "stack_zero_window: SYN-ACK 通告窗口为 0")
	}

	// TTL 恰好 255：部分仿真器/隧道端点固定写 255，真实主机少见。
	if f.TTL == 255 {
		add(0.10, "stack_ttl_255: TTL 恰为 255（仿真器常见默认值）")
	}

	// 现代内核默认置 DF；不置 DF 且没有 MSS 时更可疑。
	if !f.DF && f.MSS == 0 {
		add(0.10, "stack_no_df_no_mss: 未置 DF 且无 MSS")
	}

	if score > 1 {
		score = 1
	}
	return score, evidence
}

// parseTCPSYNReply 解析一个完整的 IPv4 包（IP 头 + TCP 头），仅接受 SYN-ACK。
func parseTCPSYNReply(pkt []byte) (StackFP, bool, error) {
	var f StackFP
	f.WindowScale = -1
	if len(pkt) < 20 {
		return f, false, fmt.Errorf("包过短: %d", len(pkt))
	}
	if pkt[0]>>4 != 4 {
		return f, false, fmt.Errorf("非 IPv4")
	}
	ihl := int(pkt[0]&0x0f) * 4
	if ihl < 20 || len(pkt) < ihl+20 {
		return f, false, fmt.Errorf("IP 头长度异常: %d", ihl)
	}
	f.TTL = int(pkt[8])
	// flags+fragment offset：bit 14 = DF
	f.DF = binary.BigEndian.Uint16(pkt[6:8])&0x4000 != 0
	if pkt[9] != 6 {
		return f, false, fmt.Errorf("非 TCP")
	}
	tcp := pkt[ihl:]
	f.Window = int(binary.BigEndian.Uint16(tcp[14:16]))
	off := int(tcp[12]>>4) * 4
	flags := tcp[13]
	if flags&0x12 != 0x12 { // SYN+ACK
		return f, false, fmt.Errorf("非 SYN-ACK (flags=0x%02x)", flags)
	}
	if off < 20 || len(tcp) < off {
		return f, false, fmt.Errorf("TCP 头长度异常: %d", off)
	}
	f.Options = parseTCPOptions(tcp[20:off], &f)
	if f.MSS == 0 {
		f.Options = append(f.Options, "MSS-missing")
	}
	return f, true, nil
}

// parseTCPOptions 解析 TCP 选项，返回选项名序列并按需填充 MSS/WS/SACK/TS。
func parseTCPOptions(b []byte, f *StackFP) []string {
	var names []string
	for i := 0; i < len(b); {
		kind := b[i]
		if kind == 0 { // EOL
			names = append(names, "EOL")
			break
		}
		if kind == 1 { // NOP
			names = append(names, "NOP")
			i++
			continue
		}
		if i+1 >= len(b) {
			break
		}
		l := int(b[i+1])
		if l < 2 || i+l > len(b) {
			break
		}
		val := b[i+2 : i+l]
		switch kind {
		case 2: // MSS
			if len(val) == 2 {
				f.MSS = int(binary.BigEndian.Uint16(val))
			}
			names = append(names, "MSS")
		case 3: // Window Scale
			if len(val) == 1 {
				f.WindowScale = int(val[0])
			}
			names = append(names, "WS")
		case 4: // SACK permitted
			f.SackPerm = true
			names = append(names, "SACK")
		case 8: // Timestamps
			f.Timestamps = true
			names = append(names, "TS")
		default:
			names = append(names, fmt.Sprintf("OPT%d", kind))
		}
		i += l
	}
	return names
}

func ipChecksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(b[i : i+2]))
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func tcpChecksum(src, dst [4]byte, tcp []byte) uint16 {
	var sum uint32
	sum += uint32(binary.BigEndian.Uint16(src[0:2]))
	sum += uint32(binary.BigEndian.Uint16(src[2:4]))
	sum += uint32(binary.BigEndian.Uint16(dst[0:2]))
	sum += uint32(binary.BigEndian.Uint16(dst[2:4]))
	sum += 6 // protocol
	sum += uint32(len(tcp))
	for i := 0; i+1 < len(tcp); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(tcp[i : i+2]))
	}
	if len(tcp)%2 == 1 {
		sum += uint32(tcp[len(tcp)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}
