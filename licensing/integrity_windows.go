//go:build windows

package licensing

import (
	"strings"
	"syscall"
	"unsafe"
)

const th32csSnapProcess = 0x00000002

type processEntry32 struct {
	Size            uint32
	CntUsage        uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	CntThreads      uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

var (
	procCreateToolhelp32Snapshot = kernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32First           = kernel32.NewProc("Process32FirstW")
	procProcess32Next            = kernel32.NewProc("Process32NextW")
	procCloseHandle              = kernel32.NewProc("CloseHandle")
)

// runningProcessNames 用 Toolhelp 快照枚举当前进程，返回小写可执行文件名。
//
// 用快照而不是 WMI：WMI 查询慢（几百毫秒）且会触发 WmiPrvSE 子进程，
// 反而更容易被察觉。快照是纯用户态遍历，几毫秒完成。
func runningProcessNames() []string {
	snap, _, _ := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == uintptr(syscall.InvalidHandle) {
		return nil
	}
	defer procCloseHandle.Call(snap)

	var e processEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	var out []string

	ok, _, _ := procProcess32First.Call(snap, uintptr(unsafe.Pointer(&e)))
	for ok != 0 {
		if name := syscall.UTF16ToString(e.ExeFile[:]); name != "" {
			out = append(out, strings.ToLower(name))
		}
		e.Size = uint32(unsafe.Sizeof(e))
		ok, _, _ = procProcess32Next.Call(snap, uintptr(unsafe.Pointer(&e)))
	}
	return out
}
