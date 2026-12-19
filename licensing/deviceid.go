package licensing

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"net"
	"os"
	"sort"
	"strings"
)

// DeviceID 返回本机的授权绑定标识（16 位大写 base32）。
//
// 用途：
//   - 买家首次启动（还没授权）时，程序把 DeviceID 显示出来，买家发给分发者；
//   - 分发者签发时把它写进授权码（Generate 的 machine 参数）；
//   - 每次启动校验：授权码里的 machine 非空且与当前 DeviceID 不符 → 拒绝启动。
//
// 取不到指纹时返回空串，此时"绑定设备"的授权码无法通过校验（这是有意的：
// 宁可拒绝，也不让一台识别不出身份的机器蒙混过关）。
func DeviceID() string {
	return deviceIDFrom(deviceFingerprint())
}

// hostName 是 platform 无关的补充素材来源。
func hostName() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	return h
}

// MACID 返回本机的物理网卡标识（12 位大写十六进制）。
//
// 与 DeviceID 的区别：DeviceID 来自系统安装标识（重装系统会变），MACID 来自硬件
// 网卡（重装不变，换网卡会变）。两者一起绑定，跨机器复制授权文件的成本高得多。
//
// 实现要点：
//   - 只取物理网卡（排除 loopback / 虚拟网卡 / 隧道 / 未启用）；
//   - 多网卡时排序后拼接再哈希，保证同一台机器每次算出来一致
//     （网卡枚举顺序在 Windows 上不保证稳定）；
//   - 拿不到任何 MAC 时返回空串，由调用方决定是拒绝还是放行。
func MACID() string {
	macs := physicalMACs()
	if len(macs) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte("artex-mac-v1|" + strings.Join(macs, ",")))
	return strings.ToUpper(hex.EncodeToString(sum[:6]))
}

// physicalMACs 收集本机物理网卡的 MAC（小写、去分隔符、去重、排序）。
func physicalMACs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}

	seen := make(map[string]bool, len(ifaces))
	out := make([]string, 0, len(ifaces))

	for _, ifc := range ifaces {
		// 未启用 / 无 MAC / 回环 → 跳过
		if ifc.Flags&net.FlagUp == 0 || len(ifc.HardwareAddr) == 0 {
			continue
		}
		if ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		// 虚拟网卡（VMware / VirtualBox / Hyper-V / WSL / Docker / Tailscale 等）名字有明显特征
		name := strings.ToLower(ifc.Name + " " + ifc.HardwareAddr.String())
		if isVirtualIface(name) {
			continue
		}
		mac := strings.ToLower(strings.ReplaceAll(ifc.HardwareAddr.String(), ":", ""))
		if len(mac) != 12 || seen[mac] {
			continue
		}
		seen[mac] = true
		out = append(out, mac)
	}

	sort.Strings(out) // 枚举顺序不稳定，排序后才能稳定哈希
	return out
}

// isVirtualIface 判断是否虚拟网卡（用名称特征，够用且不引依赖）。
func isVirtualIface(name string) bool {
	markers := []string{
		"vmware", "virtualbox", "vbox", "hyper-v", "vethernet",
		"docker", "wsl", "br-", "veth", "tap", "tun", "tailscale",
		"zerotier", "wireguard", "loopback", "npcap", "bluetooth",
		"teredo", "isatap", "pseudo", "miniport",
	}
	for _, m := range markers {
		if strings.Contains(name, m) {
			return true
		}
	}
	return false
}

// deviceIDFrom 把指纹素材压成一个 16 字符的大写 base32 短码。
//
// 16 字符 base32 = 80 bit 熵，做"区分两台机器"足够，且长度适合人工抄写/核对。
func deviceIDFrom(raw string) string {
	if raw == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("artex-device-v1|" + raw))
	enc := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:])
	return strings.ToUpper(enc[:16])
}
