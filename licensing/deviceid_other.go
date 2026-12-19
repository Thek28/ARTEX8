//go:build !windows

package licensing

import (
	"os"
	"strings"
)

// deviceFingerprint 返回本机唯一标识的原始素材（Linux / macOS）。
//
// Linux 用 /etc/machine-id（systemd 装机时生成，重装会变）；
// macOS 没有等价文件，退化为 hostname + 首个网卡 MAC（由 hostName 提供）。
func deviceFingerprint() string {
	var parts []string

	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil {
			if v := strings.TrimSpace(string(b)); v != "" {
				parts = append(parts, v)
				break
			}
		}
	}

	if host := hostName(); host != "" {
		parts = append(parts, host)
	}

	return strings.Join(parts, "|")
}

