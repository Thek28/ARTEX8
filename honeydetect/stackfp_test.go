package honeydetect

import (
	"encoding/binary"
	"testing"
)

// buildSYNACK 构造一个 IPv4 + TCP SYN-ACK 包（用于解析测试）。
func buildSYNACK(ttl int, df bool, window int, opts []byte) []byte {
	tcpLen := 20 + len(opts)
	total := 20 + tcpLen
	pkt := make([]byte, total)
	pkt[0] = 0x45
	binary.BigEndian.PutUint16(pkt[2:4], uint16(total))
	if df {
		binary.BigEndian.PutUint16(pkt[6:8], 0x4000)
	}
	pkt[8] = byte(ttl)
	pkt[9] = 6
	t := pkt[20:]
	binary.BigEndian.PutUint16(t[0:2], 22)
	binary.BigEndian.PutUint16(t[2:4], 40000)
	t[12] = byte(tcpLen/4) << 4
	t[13] = 0x12 // SYN+ACK
	binary.BigEndian.PutUint16(t[14:16], uint16(window))
	copy(t[20:], opts)
	return pkt
}

func TestParseStackRealKernel(t *testing.T) {
	// 真实 Linux 的典型 SYN-ACK：MSS 1460 + WS + SACK + TS，窗口 64240，DF 置位
	opts := []byte{2, 4, 0x05, 0xb4, 4, 2, 8, 10, 0, 0, 0, 1, 0, 0, 0, 0, 1, 3, 3, 7}
	f, ok, err := parseTCPSYNReply(buildSYNACK(64, true, 64240, opts))
	if err != nil || !ok {
		t.Fatalf("解析失败: %v ok=%v", err, ok)
	}
	if f.TTL != 64 || f.Window != 64240 || f.MSS != 1460 || f.WindowScale != 7 || !f.SackPerm || !f.Timestamps || !f.DF {
		t.Fatalf("字段解析错误: %+v", f)
	}
	if s, ev := ScoreStack(f); s != 0 {
		t.Fatalf("真实内核栈不应得分: %v %v", s, ev)
	}
}

func TestParseStackNoOptions(t *testing.T) {
	f, ok, err := parseTCPSYNReply(buildSYNACK(255, false, 0, nil))
	if err != nil || !ok {
		t.Fatalf("解析失败: %v", err)
	}
	s, ev := ScoreStack(f)
	if s < 0.4 || len(ev) < 2 {
		t.Fatalf("无 MSS/无选项/窗口 0/TTL255 应给较高分: %v %v", s, ev)
	}
}

func TestParseStackNotSYNACK(t *testing.T) {
	pkt := buildSYNACK(64, true, 64240, nil)
	pkt[20+13] = 0x10 // ACK only
	if _, ok, _ := parseTCPSYNReply(pkt); ok {
		t.Fatal("非 SYN-ACK 不应被接受")
	}
}

func TestParseStackShort(t *testing.T) {
	if _, ok, err := parseTCPSYNReply([]byte{0x45}); ok || err == nil {
		t.Fatal("过短包应报错")
	}
}
