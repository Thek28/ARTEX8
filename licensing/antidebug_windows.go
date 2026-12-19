//go:build windows

package licensing

import (
	"syscall"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	ntdll    = syscall.NewLazyDLL("ntdll.dll")

	procIsDebuggerPresent          = kernel32.NewProc("IsDebuggerPresent")
	procCheckRemoteDebuggerPresent = kernel32.NewProc("CheckRemoteDebuggerPresent")
	procNtQueryInformationProcess  = ntdll.NewProc("NtQueryInformationProcess")
)

// debuggerPresentPlatform 检测本进程是否处于调试环境。
//
// 用三个独立信号，任一命中即判定为调试环境：
//
//  1. NtQueryInformationProcess(ProcessDebugPort) —— 最底层，绕过对
//     IsDebuggerPresent 的用户态钩子（很多人只 hook 这一个就以为能隐身）
//  2. IsDebuggerPresent —— 读 PEB.BeingDebugged
//  3. CheckRemoteDebuggerPresent —— 由内核判定，不依赖 PEB
//
// 三个都查是因为各自的绕过难度不同：x64dbg 默认会让 1 和 2 都为真，
// 但有人用 ScyllaHide 之类只清 PEB，此时 1 和 3 仍能兜住。
func debuggerPresentPlatform() bool {
	// 1) ProcessDebugPort
	var debugPort uintptr
	currentProcess := ^uintptr(0) // (HANDLE)-1 = 当前进程
	status, _, _ := procNtQueryInformationProcess.Call(
		currentProcess,
		7, // ProcessDebugPort
		uintptr(unsafe.Pointer(&debugPort)),
		unsafe.Sizeof(debugPort),
		0,
	)
	if status == 0 && debugPort != 0 {
		return true
	}

	// 2) PEB.BeingDebugged
	if r, _, _ := procIsDebuggerPresent.Call(); r != 0 {
		return true
	}

	// 3) 内核视角的远程调试器
	var remote uint32
	procCheckRemoteDebuggerPresent.Call(currentProcess, uintptr(unsafe.Pointer(&remote)))
	if remote != 0 {
		return true
	}

	return false
}
