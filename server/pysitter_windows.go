//go:build windows

package server

import (
	"os/exec"
	"strconv"
	"syscall"
	"unsafe"
)

// listPythonProcs 用 Toolhelp32 快照枚举 python 进程。
//
// 为什么不用 wmic：Windows 11 已经移除 wmic，Windows Server 2022 及以后也逐步下线。
// 之前用 wmic 的实现到买家机器上会直接拿不到进程列表，看门狗等于没装。
//
// Toolhelp32 是 Win32 原生 API，全版本可用，快（几毫秒），不依赖任何外部程序。
// 拿不到命令行和内存（那要 NtQueryInformationProcess 或 WMI），但判孤儿（PPID）
// 和限数量（PID）只需要这两样，够用。
func listPythonProcs() ([]pyProc, error) {
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(snap)

	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))

	var out []pyProc
	for {
		if err := syscall.Process32First(snap, &e); err != nil {
			return out, nil // 拿不到第一个就直接返回空
		}
		break
	}
	for {
		name := syscall.UTF16ToString(e.ExeFile[:])
		if isPythonName(name) {
			out = append(out, pyProc{
				PID:  int(e.ProcessID),
				PPID: int(e.ParentProcessID),
			})
		}
		if err := syscall.Process32Next(snap, &e); err != nil {
			break
		}
	}
	return out, nil
}

// livePIDs 用同一套快照拿全部 PID，比 tasklist 快一个数量级。
func livePIDs() map[int]bool {
	out := map[int]bool{}
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer syscall.CloseHandle(snap)

	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	if err := syscall.Process32First(snap, &e); err != nil {
		return out
	}
	for {
		out[int(e.ProcessID)] = true
		if err := syscall.Process32Next(snap, &e); err != nil {
			break
		}
	}
	return out
}

// isPythonName 只认 python.exe / python3.exe / pythonw.exe，
// 不认 pythond.exe 这类可能存在的调试器。
func isPythonName(name string) bool {
	switch lowerASCII(name) {
	case "python.exe", "python3.exe", "pythonw.exe":
		return true
	}
	return false
}

// lowerASCII 只处理 ASCII 大小写，避免为一个比较引入 strings 依赖。
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// killTree 杀进程及其全部子孙。
//
// Windows 上必须用 taskkill /T：python 常常是 cmd.exe 的子进程，
// 只杀 cmd 会把 python 留在后台继续吃 CPU —— 这正是这次要解决的问题本身。
func killTree(pid int) {
	if pid <= 0 {
		return
	}
	c := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	c.Run()
}
