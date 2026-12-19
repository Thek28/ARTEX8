//go:build windows

package server

// proc_windows.go — 统一给 ARTEX 启动的子进程关掉控制台窗口。
//
// 为什么需要：Windows 上父进程没有控制台时，跑控制台程序会**新建一个黑框窗口**。
// ARTEX 通常以隐藏方式启动（start.bat -WindowStyle Hidden / nohup），所以每跑一条
// 命令就闪一下 cmd，任务密集时整屏都在弹。
//
// norma 的 tool 层已经补过（third_party/norma/tool/task_windows.go），但 ARTEX 自己
// 也有若干 exec.Command 调用点（自定义工具、反弹 shell、MCP 启动、mihomo 等），
// 这里统一收口，后续新增的子进程都走 hideWindow。
//
// 注意：CREATE_NO_WINDOW(0x08000000) 可以和 CREATE_NEW_PROCESS_GROUP(0x200) 按位或，
// 两者不冲突。

import (
	"os/exec"
	"syscall"
)

const (
	createNewProcessGroupFlag = 0x00000200 // CREATE_NEW_PROCESS_GROUP
	createNoWindowFlag        = 0x08000000 // CREATE_NO_WINDOW
)

// hideWindow 让子进程不创建控制台窗口，同时脱离当前进程组
// （脱离是为了 Ctrl+C / 父进程退出时不被连带杀掉）。
func hideWindow(cmd *exec.Cmd) *exec.Cmd {
	if cmd == nil {
		return cmd
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNewProcessGroupFlag | createNoWindowFlag
	cmd.SysProcAttr.HideWindow = true
	return cmd
}
