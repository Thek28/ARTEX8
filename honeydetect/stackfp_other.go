//go:build !linux

package honeydetect

// 非 Linux 平台（Windows / macOS 构建）的栈指纹占位实现：
// 返回 ErrStackFPUnsupported，调用方据此跳过该维度，不影响其它检测层。

import (
	"errors"
	"time"
)

// ErrStackFPUnsupported 表示当前平台不支持原始套接字栈指纹。
var ErrStackFPUnsupported = errors.New("栈指纹仅在 Linux 上可用")

// ProbeStack 在非 Linux 平台直接返回不支持。
func ProbeStack(addr string, timeout time.Duration) (StackFP, error) {
	var f StackFP
	f.WindowScale = -1
	return f, ErrStackFPUnsupported
}
