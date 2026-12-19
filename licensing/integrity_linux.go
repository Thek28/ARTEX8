//go:build linux

package licensing

import (
	"os"
	"path/filepath"
	"strings"
)

// runningProcessNames 遍历 /proc/<pid>/comm 收集进程名。
//
// 用 comm（≤15 字节的短名）而不是 cmdline：comm 由内核维护，不含参数，
// 匹配工具名更稳；cmdline 会把 "python ghidra.py" 这类也带进来，误报高。
func runningProcessNames() []string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(entries))
	for _, ent := range entries {
		name := ent.Name()
		if name == "" || name[0] < '0' || name[0] > '9' {
			continue // 只看 PID 目录
		}
		b, err := os.ReadFile(filepath.Join("/proc", name, "comm"))
		if err != nil {
			continue
		}
		if s := strings.ToLower(strings.TrimSpace(string(b))); s != "" {
			out = append(out, s)
		}
	}
	return out
}
