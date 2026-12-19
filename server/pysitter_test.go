package server

import (
	"os"
	"strings"
	"testing"
	"time"
)

// TestPythonSitterToggle 验证开关只认那几种"关"的写法，其它一律算开。
func TestPythonSitterToggle(t *testing.T) {
	old := os.Getenv("ARTEX_PY_SITTER")
	t.Cleanup(func() { os.Setenv("ARTEX_PY_SITTER", old) })

	cases := []struct {
		v    string
		want bool
	}{
		{"", true},
		{"on", true},
		{"1", true},
		{"true", true},
		{"off", false},
		{"0", false},
		{"false", false},
		{"OFF", false},
		{"  off  ", false},
		{"False", false},
	}
	for _, c := range cases {
		os.Setenv("ARTEX_PY_SITTER", c.v)
		if got := pySitterEnabled(); got != c.want {
			t.Fatalf("ARTEX_PY_SITTER=%q → %v，期望 %v", c.v, got, c.want)
		}
	}
}

// TestShortDur 验证时长格式化，日志里读得舒服。
func TestShortDur(t *testing.T) {
	cases := map[string]string{
		"0s":    "?",
		"-5s":   "?",
		"3s":    "3s",
		"59s":   "59s",
		"60s":   "1m0s",
		"90s":   "1m30s",
		"3600s": "60m0s",
	}
	for in, want := range cases {
		d, _ := time.ParseDuration(in)
		if got := shortDur(d); got != want {
			t.Fatalf("shortDur(%s) = %q，期望 %q", in, got, want)
		}
	}
}

// TestClipCmd 验证命令行截断不会切坏多字节字符（只做长度保护）。
func TestClipCmd(t *testing.T) {
	short := "python impacket-secretsdump.py -dc-ip 10.0.0.1"
	if got := clipCmd(short); got != short {
		t.Fatalf("短命令不该改: %q", got)
	}
	long := ""
	for i := 0; i < 300; i++ {
		long += "x"
	}
	got := clipCmd(long)
	if len(got) > 200 {
		t.Fatalf("截断后仍过长: %d", len(got))
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("截断应加省略号: %q", got[len(got)-6:])
	}
}

// TestKillTreeRejectsBadPID 验证非法 PID 不会真的去执行命令。
func TestKillTreeRejectsBadPID(t *testing.T) {
	// 0 / 负数直接返回，不做任何事（不能因为算错就杀整个进程组）
	killTree(0)
	killTree(-1)
	// 能走到这里说明没有 panic
}

// TestListPythonProcsRuns 验证在当前平台能跑通（拿不到就返回 nil, err，不算失败）。
func TestListPythonProcsRuns(t *testing.T) {
	procs, err := listPythonProcs()
	if err != nil {
		t.Skipf("本机取不到进程列表: %v", err)
	}
	// 不校验内容——本机可能一个 python 都没有
	_ = procs
}

// TestLivePIDsContainsSelf 验证进程表里至少能看见自己。
func TestLivePIDsContainsSelf(t *testing.T) {
	alive := livePIDs()
	if len(alive) == 0 {
		t.Skip("取不到进程表")
	}
	if !alive[os.Getpid()] {
		t.Fatalf("进程表里没有自己（PID=%d），livePIDs 实现有问题", os.Getpid())
	}
}
