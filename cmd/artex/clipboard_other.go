//go:build !windows

package main

// copyToClipboard 在非 Windows 上是空实现（授权闸的提示仍然打印 + 落盘）。
func copyToClipboard(text string) bool { return false }
