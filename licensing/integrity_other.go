//go:build !windows && !linux

package licensing

// runningProcessNames 在 Windows / Linux 之外的平台返回 nil。
//
// macOS 枚举进程需要 libproc（cgo）或手工解析 sysctl 的 kinfo_proc 链表，
// 两者都和发布侧的 CGO_ENABLED=0 冲突。与 antidebug_other.go 同一取舍。
func runningProcessNames() []string { return nil }
