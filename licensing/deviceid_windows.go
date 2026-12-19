//go:build windows

package licensing

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// deviceFingerprint 返回本机唯一标识的原始素材（Windows）。
//
// 取 MachineGuid：安装系统时生成、重装会变，但换硬件不变 —— 对授权绑定来说
// 这是合适的粒度（用户重装系统可以要求重新签发，但换个硬盘不该突然失效）。
//
// 多个来源拼起来，任一缺失也不至于全崩；全部拿不到就退化为空串，由调用方处理。
func deviceFingerprint() string {
	var parts []string

	if k, err := registry.OpenKey(registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY); err == nil {
		if v, _, err := k.GetStringValue("MachineGuid"); err == nil {
			parts = append(parts, strings.TrimSpace(v))
		}
		_ = k.Close()
	}

	// 兜底：机器名。虽然不唯一，但配合 MachineGuid 能避免"读不到就完全没指纹"。
	if host := hostName(); host != "" {
		parts = append(parts, host)
	}

	return strings.Join(parts, "|")
}

