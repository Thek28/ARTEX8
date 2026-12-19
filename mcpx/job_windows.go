//go:build windows

package mcpx

import (
	"os/exec"
	"strconv"
	"syscall"
	"unsafe"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32.NewProc("TerminateJobObject")
	procOpenProcess              = kernel32.NewProc("OpenProcess")
	procCloseHandle              = kernel32.NewProc("CloseHandle")
)

const (
	jobObjectExtendedLimitInfoClass = 9
	jobObjectLimitKillOnJobClose    = 0x2000
	processSetQuota                 = 0x0100
	processTerminate                = 0x0001
)

type jobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// jobHandle is a Job Object holding the spawned process and every descendant it
// creates. KILL_ON_JOB_CLOSE means even a hard crash of ARTEX (handle closed by
// the OS) takes the server tree down with it.
type jobHandle struct {
	h   uintptr
	pid int
}

// setProcessGroup is a no-op on Windows: containment comes from the Job Object.
func setProcessGroup(*exec.Cmd) {}

// attachJobTree creates a kill-on-close job and assigns pid to it. If any step
// fails (e.g. the process already belongs to a non-breakaway job), the returned
// handle is empty and kill falls back to `taskkill /T`.
func attachJobTree(pid int) jobHandle {
	h, _, _ := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return jobHandle{pid: pid}
	}
	var info jobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	ok, _, _ := procSetInformationJobObject.Call(h, jobObjectExtendedLimitInfoClass,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
	if ok == 0 {
		procCloseHandle.Call(h)
		return jobHandle{pid: pid}
	}
	ph, _, _ := procOpenProcess.Call(processSetQuota|processTerminate, 0, uintptr(pid))
	if ph == 0 {
		procCloseHandle.Call(h)
		return jobHandle{pid: pid}
	}
	ok, _, _ = procAssignProcessToJobObject.Call(h, ph)
	procCloseHandle.Call(ph)
	if ok == 0 {
		procCloseHandle.Call(h)
		return jobHandle{pid: pid}
	}
	return jobHandle{h: h, pid: pid}
}

func (j jobHandle) kill() {
	if j.h != 0 {
		procTerminateJobObject.Call(j.h, 1)
		procCloseHandle.Call(j.h)
		return
	}
	if j.pid != 0 {
		_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(j.pid)).Run()
	}
}
