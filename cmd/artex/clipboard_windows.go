//go:build windows

package main

import (
	"runtime"
	"syscall"
	"unsafe"
)

// Windows 剪贴板 API（user32 + kernel32），只用标准库 syscall，不引第三方。
var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procOpenClipboard   = user32.NewProc("OpenClipboard")
	procCloseClipboard  = user32.NewProc("CloseClipboard")
	procEmptyClipboard  = user32.NewProc("EmptyClipboard")
	procSetClipboard    = user32.NewProc("SetClipboardData")
	procGlobalAlloc     = kernel32.NewProc("GlobalAlloc")
	procGlobalLock      = kernel32.NewProc("GlobalLock")
	procGlobalUnlock    = kernel32.NewProc("GlobalUnlock")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// copyToClipboard 把文本放进系统剪贴板，成功返回 true。
//
// 用途：授权失败时把本机设备 ID 自动复制好，买家点开微信/QQ 直接 Ctrl+V 就能
// 发给分发者，不用手抄 16 位大写字符（手抄极易出错，错了要重新签发一轮）。
func copyToClipboard(text string) (ok bool) {
	if runtime.GOOS != "windows" || text == "" {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			ok = false
		}
	}()

	// UTF-16 编码 + 结尾的 NUL
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return false
	}

	if r, _, _ := procOpenClipboard.Call(0); r == 0 {
		return false
	}
	defer procCloseClipboard.Call()

	if r, _, _ := procEmptyClipboard.Call(); r == 0 {
		return false
	}

	size := uintptr(len(u16) * 2)
	h, _, _ := procGlobalAlloc.Call(gmemMoveable, size)
	if h == 0 {
		return false
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return false
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(p)), len(u16))
	copy(dst, u16)
	procGlobalUnlock.Call(h)

	// SetClipboardData 成功后内存所有权转移给系统，不能再 GlobalFree
	if r, _, _ := procSetClipboard.Call(cfUnicodeText, h); r == 0 {
		return false
	}
	return true
}
