package honeydetect

import (
	"encoding/hex"
	"testing"
)

// IP 头校验和：与 Python 参考实现逐字节对齐（固定向量）。
func TestIPChecksumKnownVector(t *testing.T) {
	b, _ := hex.DecodeString("45000040d431400040060000c0eeefd2b2621f5a")
	if got := ipChecksum(b); got != 0xe408 {
		t.Fatalf("ipChecksum = 0x%04x, want 0xe408", got)
	}
}

// TCP 校验和：对一段"校验和字段已正确填写"的报文再算一次，结果必须为 0
// （校验和的自洽性：sum(全部字段，含校验和) 取反 == 0）。
func TestTCPChecksumSelfConsistent(t *testing.T) {
	src := [4]byte{192, 238, 239, 210}
	dst := [4]byte{178, 98, 31, 90}
	b, _ := hex.DecodeString("a11200160012d68700000000b002faf03acf0000020405b4010103030701010402080a000000000000000001")
	if got := tcpChecksum(src, dst, b); got != 0 {
		t.Fatalf("tcpChecksum = 0x%04x, want 0 (校验和字段已正确填写)", got)
	}
}

// 反例：把校验和字段清零后重新计算，必须得到一个非 0 的校验和。
func TestTCPChecksumComputesNonZero(t *testing.T) {
	src := [4]byte{192, 238, 239, 210}
	dst := [4]byte{178, 98, 31, 90}
	b, _ := hex.DecodeString("a11200160012d68700000000b002faf000000000020405b4010103030701010402080a000000000000000001")
	if got := tcpChecksum(src, dst, b); got == 0 {
		t.Fatal("校验和字段为 0 时应算出非 0 值")
	}
}
