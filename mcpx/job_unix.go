//go:build !windows

package mcpx

import (
	"os/exec"
	"syscall"
)

// jobHandle is the spawned process's process group. Killing the group takes the
// launcher (uv/npx) and the real server down together.
type jobHandle struct{ pid int }

func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func attachJobTree(pid int) jobHandle { return jobHandle{pid: pid} }

func (j jobHandle) kill() {
	// pid<=1 必须挡死：syscall.Kill(-1, SIGKILL) 会把这台机器上所有进程杀光。
	if j.pid <= 1 {
		return
	}
	// The leader has not been reaped yet (cmd.Wait comes after kill), so the pid
	// cannot have been reused; -pid addresses the whole group.
	_ = syscall.Kill(-j.pid, syscall.SIGKILL)
	_ = syscall.Kill(j.pid, syscall.SIGKILL)
}
