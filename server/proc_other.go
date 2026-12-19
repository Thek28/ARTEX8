//go:build !windows

package server

// proc_other.go — 非 Windows 平台没有"控制台窗口"这个概念，
// hideWindow 保留同签名做空操作，让调用点跨平台一致。

import (
	"os/exec"
	"syscall"
)

func hideWindow(cmd *exec.Cmd) *exec.Cmd {
	if cmd == nil {
		return cmd
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	// 脱离进程组：父进程退出时子进程不被连带杀掉。
	cmd.SysProcAttr.Setpgid = true
	return cmd
}
