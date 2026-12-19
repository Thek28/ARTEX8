//go:build windows

package mcpx

// proc_windows.go — MCP 子进程不弹控制台窗口。
//
// MCP server 通常是 node / python 这类控制台程序。ARTEX 以隐藏方式启动时，
// 每次拉起 MCP 都会新建一个黑框窗口，界面上看着像"莫名其妙弹窗"。
// CREATE_NO_WINDOW 让系统分配一个无窗口的控制台。

import (
	"os/exec"
	"syscall"
)

const createNoWindowFlag = 0x08000000 // CREATE_NO_WINDOW

func hideWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindowFlag
	cmd.SysProcAttr.HideWindow = true
}
