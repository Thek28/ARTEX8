// Package licensing 实现「启动授权码」：没有有效授权文件的部署无法启动 ARTEX。
//
// 分发方式：分发者用自己的 licgen 工具签发一个 license.dat，买家把它复制到
// 解压目录（包根，或 app\ 下与 artex.exe 同级），程序启动时读它。
//
// 双重绑定：
//   - machine：设备指纹（系统安装标识 + 机器名，重装系统会变）；
//   - mac：网卡硬件标识（重装不变，换网卡会变）。
//
// 两者都非空时才强制校验，留空表示该维度不绑定（兼容旧授权码）。
//
// 签名方案：Ed25519（非对称）。
//
//	签发 → 私钥（licensing/priv.key，只在本机，绝不进包）
//	验证 → 公钥（//go:embed pub.key，编进 artex.exe）
//
// 这样买家反编译 artex.exe 只能拿到公钥，签不出新授权 —— 这是与旧版
// HMAC-SHA256（签发/验证同一把密钥，两边程序里都有）的关键差别。
//
// 授权码里带客户标识与到期日，便于追责到具体买家，也能做过期控制。
package licensing

import (
	"crypto/ed25519"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Prefix 是所有授权码的固定前缀。
const Prefix = "ARTEX"

// LicenseFileName 是授权文件名。买家把它复制到解压目录即可。
const LicenseFileName = "license.dat"

var (
	b32  = base32.StdEncoding.WithPadding(base32.NoPadding)
	b64u = base64.RawURLEncoding // 签名用 url-safe 无填充，避免和分隔符 - 冲突
)

// Claims 是授权码解码后的内容。
type Claims struct {
	Client  string    // 客户标识（签发时填，例如 laozhang / 公司名拼音）
	Expires time.Time // 到期日（当天 23:59:59 之前有效）
	Machine string    // 设备指纹（16 位 base32）；空 = 不绑定设备
	MAC     string    // 网卡标识（12 位 hex）；空 = 不绑定网卡
}

// ExpiresText 返回人类可读的到期描述。零值表示永久授权。
func (c *Claims) ExpiresText() string {
	if c.Expires.IsZero() {
		return "永久"
	}
	return c.Expires.Format("2006-01-02")
}

// MatchesDevice 判断设备 ID 是否在授权绑定的设备列表里。
//
// machine 字段允许是逗号分隔的多个 ID —— 一个授权码可以放行多台机器
// （签发时填几个就锁几台）。空串表示不绑定，此时一律返回 true，
// 由调用方决定是否接受（签发端已强制必填，正常不会出现空值）。
func (c *Claims) MatchesDevice(id string) bool {
	return matchesBound(c.Machine, id)
}

// MatchesMAC 同 MatchesDevice，用于网卡标识。
func (c *Claims) MatchesMAC(id string) bool {
	return matchesBound(c.MAC, id)
}

// matchesBound 把 bound 按逗号拆开逐个比对（大小写无关）。
func matchesBound(bound, actual string) bool {
	bound = strings.TrimSpace(bound)
	if bound == "" {
		return true // 不绑定
	}
	actual = strings.TrimSpace(actual)
	if actual == "" {
		return false // 绑了但本机取不到指纹 → 拒绝
	}
	for _, part := range strings.Split(bound, ",") {
		if strings.EqualFold(strings.TrimSpace(part), actual) {
			return true
		}
	}
	return false
}

// MaxDevices 是一个授权码最多能绑定的设备台数。
const MaxDevices = 10

// NormalizeIDs 解析签发者输入的设备 ID：按逗号/分号/空白（含中文全角标点）
// 拆分，转大写、去空、去重，顺序保持输入顺序。
//
// 一个授权码可以放行多台机器 —— 填几个 ID 就锁几台。
func NormalizeIDs(s string) []string {
	var out []string
	seen := map[string]bool{}
	fields := strings.FieldsFunc(s, func(r rune) bool {
		switch r {
		case ',', ';', ' ', '\n', '\r', '\t', '、', '，':
			return true
		}
		return false
	})
	for _, p := range fields {
		p = strings.ToUpper(strings.TrimSpace(p))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// payloadOf 把声明拼成被签名的字节串。
//
//	client|expiry(YYYYMMDD)|machine|mac
//
// 任何一个字段被改动，签名都会失配 —— 这就是「内容不可篡改」的来源。
func payloadOf(client string, expires time.Time, machine, mac string) string {
	// 零值 time.Time 表示永久授权，编码成 00000000；Verify 见到它跳过过期检查。
	exp := "00000000"
	if !expires.IsZero() {
		exp = expires.Format("20060102")
	}
	return fmt.Sprintf("%s|%s|%s|%s",
		client, exp,
		strings.ToUpper(strings.TrimSpace(machine)),
		strings.ToUpper(strings.TrimSpace(mac)))
}

// Generate 按客户、到期日、设备指纹、网卡标识签发一个授权码。
//
// 格式：ARTEX-<base32(payload)>-<base64url(sig)>
//
//	payload = client|expiry(YYYYMMDD)|machine|mac
//	sig     = Ed25519.Sign(priv, payload)   （64 字节 → 86 个 base64url 字符）
//
// priv 必须是签发者的私钥；传 nil 会直接报错（验证端没有私钥，签不出来）。
// machine / mac 传空表示该维度不绑定。
func Generate(client string, expires time.Time, machine, mac string, priv ed25519.PrivateKey) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", errors.New("签发需要 Ed25519 私钥（验证端只有公钥，签不出来）")
	}
	client = strings.TrimSpace(client)
	if client == "" {
		return "", errors.New("客户标识不能为空")
	}
	if strings.ContainsAny(client, "|-") {
		return "", errors.New("客户标识不能包含 - 或 |")
	}
	payload := payloadOf(client, expires, machine, mac)
	sig := ed25519.Sign(priv, []byte(payload))
	return fmt.Sprintf("%s-%s-%s", Prefix, b32.EncodeToString([]byte(payload)), b64u.EncodeToString(sig)), nil
}

// Verify 校验授权码，返回其中声明的客户、到期日与绑定信息。
//
// 用嵌入的公钥验证，不需要私钥 —— 所以 artex.exe 里没有任何签发能力。
//
// 兼容两代格式：
//
//	client|expiry|machine|mac   （当前，4 段）
//	client|expiry|machine       （早期，3 段；MAC 为空）
func Verify(code string) (*Claims, error) {
	code = strings.TrimSpace(code)
	if code == "" {
		return nil, errors.New("授权码为空")
	}
	pub := PublicKey()
	if pub == nil {
		return nil, ErrNoPublicKey
	}

	// 签名是 base64url（可能含 - 和 _），payload 是 base32（只含 A-Z2-7），
	// 所以按「第一个 - 之后、最后一个 - 之前」切不稳妥 —— 改成切两刀：
	//   前缀 ARTEX，中间 base32，最后 base64url 签名
	if !strings.HasPrefix(code, Prefix+"-") {
		return nil, errors.New("授权码格式不正确（应以 ARTEX- 开头）")
	}
	rest := code[len(Prefix)+1:]
	sep := strings.Index(rest, "-")
	if sep <= 0 || sep == len(rest)-1 {
		return nil, errors.New("授权码格式不正确（应为 ARTEX-<主体>-<签名>）")
	}
	bodyB32, sigB64 := rest[:sep], rest[sep+1:]

	raw, err := b32.DecodeString(strings.ToUpper(bodyB32))
	if err != nil {
		return nil, errors.New("授权码主体无法解码（可能复制时缺字符）")
	}
	sig, err := b64u.DecodeString(sigB64)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("授权码签名段损坏（可能复制不完整）")
	}
	payload := string(raw)

	if !ed25519.Verify(pub, []byte(payload), sig) {
		return nil, errors.New("授权码签名校验失败（码被改过，或不是本机签发的）")
	}

	fields := strings.Split(payload, "|")
	if len(fields) < 3 || len(fields) > 4 {
		return nil, errors.New("授权码内容损坏")
	}

	var exp time.Time
	if fields[1] != "00000000" { // 00000000 = 永久授权，跳过过期检查
		exp, err = time.ParseInLocation("20060102", fields[1], time.Local)
		if err != nil {
			return nil, errors.New("授权码里的到期日无法解析")
		}
		exp = exp.AddDate(0, 0, 1).Add(-time.Second) // 到期当天全天有效
		if time.Now().After(exp) {
			return nil, fmt.Errorf("授权已过期（到期日 %s）", fields[1])
		}
	}

	c := &Claims{Client: fields[0], Expires: exp, Machine: fields[2]}
	if len(fields) == 4 {
		c.MAC = fields[3]
	}
	return c, nil
}

// ParseLicenseFile 从授权文件内容里取授权码。
//
// 文件允许带注释：以 # 开头的行、以及空行都会被跳过，取第一个有效行。
// 这样签发的文件既能只放一行裸码，也能带上客户/到期日的说明。
func ParseLicenseFile(content string) (string, error) {
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		return line, nil
	}
	return "", errors.New("授权文件里没有找到授权码")
}

// LoadFrom 依次在给定目录里找 license.dat，读出并校验。
//
// 返回 (claims, 命中的文件路径, error)。找不到文件时 error 里会列出搜过哪些位置，
// 方便买家直接把提示发给你。
func LoadFrom(dirs ...string) (*Claims, string, error) {
	var tried []string
	for _, d := range dirs {
		if d == "" {
			continue
		}
		path := filepath.Join(d, LicenseFileName)
		tried = append(tried, path)
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		code, err := ParseLicenseFile(string(raw))
		if err != nil {
			return nil, path, fmt.Errorf("%s: %w", path, err)
		}
		claims, err := Verify(code)
		if err != nil {
			return nil, path, fmt.Errorf("%s: %w", path, err)
		}
		return claims, path, nil
	}
	return nil, "", fmt.Errorf("找不到授权文件 %s（已查找: %s）",
		LicenseFileName, strings.Join(tried, " / "))
}

// RenderLicenseFile 生成给买家的授权文件内容（带说明注释，便于人工核对）。
func RenderLicenseFile(code string, claims *Claims) string {
	machine := claims.Machine
	if machine == "" {
		machine = "（不绑定）"
	}
	mac := claims.MAC
	if mac == "" {
		mac = "（不绑定）"
	}
	return fmt.Sprintf(`# ARTEX 授权文件
# 客户: %s
# 到期: %s
# 设备: %s   网卡: %s
# 用法: 把本文件复制到 ARTEX 解压目录（与 start.bat 同级），然后运行 start.bat
#
# 请勿修改下面这一行
%s
`, claims.Client, claims.ExpiresText(), machine, mac, code)
}
