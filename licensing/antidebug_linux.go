//go:build linux

package licensing

import (
	"os"
	"strconv"
	"strings"
)

// debuggerPresentPlatform 读 /proc/self/status 的 TracerPid。
//
// 任何 ptrace 附着（gdb、strace、lldb）都会让这个值非 0，且这是内核记录的事实，
// 用户态无法伪造。反过来说，如果对方用 LD_PRELOAD 拦掉 read，这里就看不到 ——
// 所以它是"一个信号"而不是"绝对防护"。
func debuggerPresentPlatform() bool {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "TracerPid:") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(line, "TracerPid:"))
		pid, err := strconv.Atoi(v)
		if err != nil {
			return false
		}
		return pid != 0
	}
	return false
}
