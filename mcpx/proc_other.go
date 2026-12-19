//go:build !windows

package mcpx

import "os/exec"

// hideWindow 在非 Windows 上是空操作：没有"控制台窗口"这个概念。
func hideWindow(cmd *exec.Cmd) {}
