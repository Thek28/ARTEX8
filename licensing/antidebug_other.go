//go:build !windows && !linux

package licensing

// debuggerPresentPlatform 在 Windows / Linux 之外的平台返回 false。
//
// macOS 的 P_TRACED 判定要读 kinfo_proc，纯 Go 需要手工解析 sysctl 返回的原始
// 字节，而 p_flag 的偏移随系统版本浮动；改用 cgo 又与发布侧的 CGO_ENABLED=0
// 冲突（交叉编译不了）。权衡后 macOS 不实现 —— 该平台的逆向工具链本就弱于
// Windows，且用户占比低。接口保留，以后要补只需改这一个函数。
func debuggerPresentPlatform() bool { return false }
