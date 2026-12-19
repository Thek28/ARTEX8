package licensing

// 本文件承载 Ed25519 密钥对的两半：
//
//   - 公钥：编译进 exe（//go:embed pub.key），用于「验证」授权码。
//     买家反编译 artex.exe 只能拿到公钥，签不出新授权。
//
//   - 私钥：绝不进 exe、不进发布包。由 cmd/licgen 在签发时从本地文件读取
//     （默认 licensing/priv.key，可用 -key 指定）。丢失后只能重新生成密钥对，
//     那会作废所有已签发授权。
//
// 与旧版 HMAC-SHA256 的差别：HMAC 的密钥签发和验证是同一把，两边的程序里都有；
// 拿到 artex.exe 逆向就能自己签。Ed25519 把「能签」和「能验」拆开了。

import (
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// pubKeyB64 是公钥（32 字节 Ed25519，base64）。改它会作废此前签发的所有授权码。
//
//go:embed pub.key
var pubKeyB64 string

// DefaultPrivKeyPath 是签发时私钥的默认位置（相对仓库根，仅供 cmd/licgen 使用）。
const DefaultPrivKeyPath = "licensing/priv.key"

// PublicKey 返回嵌入的公钥。
func PublicKey() ed25519.PublicKey {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubKeyB64))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil
	}
	return ed25519.PublicKey(raw)
}

// findPrivKey 按优先级找一个存在的私钥文件，返回它的路径。
//
// 为什么需要这个：原实现只有 DefaultPrivKeyPath 一个相对路径 "licensing/priv.key"，
// 它相对的是**当前工作目录**。在仓库里跑 cmd/licgen 没问题，但把 licgenui.exe 单独
// 拷给别人之后：
//   - 双击 exe，工作目录可能就是桌面，桌面\licensing\priv.key 不存在
//   - 用快捷方式启动，工作目录是快捷方式里写的那一项，多半也不对
//
// 结果就是"读不到私钥文件 licensing/priv.key"，而用户根本不知道该把文件放哪。
//
// 现在先看 exe 自己所在目录（这才是用户直观会放的位置），再退回工作目录。
func findPrivKey() string {
	const name = "priv.key"

	var candidates []string
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		// 解析软链：mac 的 .app bundle、linux 的 /usr/local/bin/xxx -> 实际文件
		if real, err2 := filepath.EvalSymlinks(exe); err2 == nil {
			dir = filepath.Dir(real)
		}
		candidates = append(candidates,
			filepath.Join(dir, name),              // exe 旁边放 priv.key
			filepath.Join(dir, "licensing", name), // exe 旁边建 licensing 子目录
		)
	}
	candidates = append(candidates,
		filepath.Join("licensing", name), // 仓库里跑 licgen 的老习惯
		name,                             // 当前目录直接放
	)

	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	// 一个都没有：返回默认值，让报错信息里出现一个用户认识的路径
	return DefaultPrivKeyPath
}

// LoadPrivateKey 从文件读私钥（base64 单行，64 字节）。
//
// 只由签发工具调用；artex.exe 从不读它 —— 那里只需要公钥。
func LoadPrivateKey(path string) (ed25519.PrivateKey, error) {
	if path == "" {
		// 环境变量优先，便于 GUI 版签发工具从任意目录启动。
		if v := strings.TrimSpace(os.Getenv("ARTEX_PRIV_KEY")); v != "" {
			path = v
		} else {
			path = findPrivKey()
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读不到私钥文件 %s: %w", path, err)
	}
	b64 := strings.TrimSpace(string(raw))
	bin, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("私钥文件 %s 不是合法 base64: %w", path, err)
	}
	if len(bin) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("私钥文件 %s 长度不对（%d，应为 %d）", path, len(bin), ed25519.PrivateKeySize)
	}
	return ed25519.PrivateKey(bin), nil
}

// ErrNoPublicKey 表示 exe 里嵌入的公钥缺失或损坏。
var ErrNoPublicKey = errors.New("嵌入的公钥无效（exe 构建有问题）")
