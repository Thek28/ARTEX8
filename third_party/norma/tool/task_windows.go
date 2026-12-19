//go:build windows

package tool

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// createNewProcessGroup isolates the child from our console so it survives the
// per-turn context.
const createNewProcessGroup = 0x00000200 // CREATE_NEW_PROCESS_GROUP

// createNoWindow 让子进程不要创建控制台窗口。
//
// 为什么必须补这一条：只设 CREATE_NEW_PROCESS_GROUP 时，子进程被脱离父控制台，
// 而 Windows 对"没有控制台又要跑控制台程序"的处理是**新建一个控制台窗口** ——
// ARTEX 里每跑一条命令就闪一个黑框，任务密集时整屏都在弹。
// CREATE_NO_WINDOW 明确告诉系统"给个无窗口的控制台"，命令照跑，窗口不显示。
//
// 0x08000000 与 CREATE_NEW_PROCESS_GROUP 不冲突，两者按位或即可。
const createNoWindow = 0x08000000 // CREATE_NO_WINDOW

func setDetached(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNewProcessGroup | createNoWindow
	// HideWindow 是另一层保险：某些启动方式（如从服务/计划任务拉起）下
	// CreationFlags 的 NO_WINDOW 不总是够，配合 HideWindow 更稳。
	cmd.SysProcAttr.HideWindow = true
}

// treeKill terminates the process and its descendants via taskkill.
func treeKill(p *os.Process) {
	_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid)).Run()
}
