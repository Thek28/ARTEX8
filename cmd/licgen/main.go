// Command licgen 签发 ARTEX 授权文件（分发者自用，不进发布包）。
//
// 用法：
//
//	licgen -client laozhang -days 365                    # 打印授权码 + 文件内容
//	licgen -client laozhang -days 365 -out 老张.dat       # 直接写文件
//	licgen -verify license.dat                           # 校验一个授权码或文件
//	licgen -keys                                         # 生成一对新密钥
//
// 私钥默认从 licensing/priv.key 读（-key 可改）。它绝不进发布包 ——
// 买家手上的 artex.exe 里只有公钥，签不出授权。
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autumn-27/artex/licensing"
)

func main() {
	client := flag.String("client", "", "客户标识（例如 laozhang、acme-corp）")
	days := flag.Int("days", 365, "有效期天数（从今天算）")
	expire := flag.String("expire", "", "到期日 YYYY-MM-DD（给了就忽略 -days）；填 never 表示永久")
	out := flag.String("out", "", "把授权文件写到这个路径（不给则只打印）")
	verify := flag.String("verify", "", "校验一个授权码，或一个 license.dat 文件路径")
	machine := flag.String("machine", "", "绑定设备 ID（买家把 ARTEX 显示的设备 ID 发给你，填这里；空 = 不绑定）")
	mac := flag.String("mac", "", "绑定网卡标识（12 位 hex；空 = 不绑定）")
	keyPath := flag.String("key", "", "私钥文件路径（默认查环境变量 ARTEX_PRIV_KEY，再回退到 licensing/priv.key）")
	genKeys := flag.Bool("keys", false, "生成一对新密钥（会覆盖 -key 与 licensing/pub.key，并作废所有旧授权）")
	flag.Parse()

	// ── 生成密钥对 ──────────────────────────────────────────────
	if *genKeys {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			fmt.Printf("✗ 生成密钥失败: %v\n", err)
			os.Exit(1)
		}
		keyDir := filepath.Dir(*keyPath)
		if *keyPath == "" {
			keyDir = filepath.Dir(licensing.DefaultPrivKeyPath)
			*keyPath = licensing.DefaultPrivKeyPath
		}
		pubPath := filepath.Join(keyDir, "pub.key")
		if err := os.WriteFile(*keyPath, []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0o600); err != nil {
			fmt.Printf("✗ 写私钥失败: %v\n", err)
			os.Exit(1)
		}
		if err := os.WriteFile(pubPath, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644); err != nil {
			fmt.Printf("✗ 写公钥失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("  ✓ 私钥: %s（保密，别提交、别打包）\n", *keyPath)
		fmt.Printf("  ✓ 公钥: %s（会 embed 进 artex.exe）\n", pubPath)
		fmt.Println("  注意: 旧授权全部作废，需要重新签发。")
		return
	}

	// ── 校验模式 ────────────────────────────────────────────────
	if *verify != "" {
		code := *verify
		// 如果给的是文件路径，先读出里面的码
		if st, err := os.Stat(code); err == nil && !st.IsDir() {
			raw, err := os.ReadFile(code)
			if err != nil {
				fmt.Printf("✗ 读文件失败: %v\n", err)
				os.Exit(1)
			}
			c, err := licensing.ParseLicenseFile(string(raw))
			if err != nil {
				fmt.Printf("✗ %v\n", err)
				os.Exit(1)
			}
			code = c
			fmt.Printf("  文件: %s\n", *verify)
		}
		claims, err := licensing.Verify(code)
		if err != nil {
			fmt.Printf("✗ %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("✓ 有效\n  客户: %s\n  到期: %s\n  机器码: %s\n",
			claims.Client, claims.ExpiresText(), orNone(claims.Machine))
		return
	}

	// ── 签发模式 ────────────────────────────────────────────────
	if *client == "" {
		fmt.Println("用法:")
		fmt.Println("  licgen -client <客户标识> -machine <设备ID[,设备ID...]> [-expire never | -expire 2027-12-31 | -days 365] [-mac 网卡] [-out 文件名]")
		fmt.Println("  设备 ID 必填，最多 5 台；-expire never 表示永久")
		fmt.Println("  licgen -verify <授权码 或 license.dat 路径>")
		fmt.Println("  licgen -keys [-key 私钥路径]     生成新密钥对（作废旧授权）")
		os.Exit(1)
	}

	priv, err := licensing.LoadPrivateKey(*keyPath)
	if err != nil {
		fmt.Printf("✗ %v\n", err)
		fmt.Println("  提示: 用 licgen -keys 生成密钥对，或 -key 指向正确的私钥文件。")
		os.Exit(1)
	}

	var exp time.Time
	if *expire == "never" {
		// 永久授权：零值 time.Time，licensing 编码成 00000000，Verify 跳过过期检查
	} else if *expire != "" {
		t, err := time.ParseInLocation("2006-01-02", *expire, time.Local)
		if err != nil {
			fmt.Printf("✗ 到期日格式错误（要 YYYY-MM-DD，或 never 表示永久）: %v\n", err)
			os.Exit(1)
		}
		exp = t
	} else {
		exp = time.Now().AddDate(0, 0, *days)
	}

	// 设备 ID 必填：不绑设备的授权码谁拿到都能用，闸等于没装。
	ids := licensing.NormalizeIDs(*machine)
	if len(ids) == 0 {
		fmt.Println("✗ 设备 ID 必填。")
		fmt.Println("  把买家机器码填进 -machine（ARTEX 激活页上显示的那 16 位）。")
		fmt.Printf("  多个设备用逗号分隔，最多 %d 台。\n", licensing.MaxDevices)
		os.Exit(1)
	}
	if len(ids) > licensing.MaxDevices {
		fmt.Printf("✗ 设备数量 %d 台超过上限 %d 台。\n", len(ids), licensing.MaxDevices)
		os.Exit(1)
	}
	*machine = strings.Join(ids, ",")

	code, err := licensing.Generate(*client, exp, *machine, *mac, priv)
	if err != nil {
		fmt.Printf("✗ %v\n", err)
		os.Exit(1)
	}
	claims, err := licensing.Verify(code)
	if err != nil {
		fmt.Printf("✗ 自检失败: %v\n", err)
		os.Exit(1)
	}

	content := licensing.RenderLicenseFile(code, claims)

	fmt.Println("────────────────────────────────────────────────────")
	fmt.Printf("  客户: %s\n", claims.Client)
	fmt.Printf("  到期: %s\n", claims.ExpiresText())
	fmt.Println("────────────────────────────────────────────────────")

	if *out != "" {
		// 写到指定路径；没有扩展名就补 .dat
		path := *out
		if filepath.Ext(path) == "" {
			path += ".dat"
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			fmt.Printf("✗ 写文件失败: %v\n", err)
			os.Exit(1)
		}
		abs, _ := filepath.Abs(path)
		fmt.Printf("  ✓ 已生成: %s\n", abs)
		fmt.Println("────────────────────────────────────────────────────")
		fmt.Println("  把这个文件发给客户，让他复制到 ARTEX 解压目录（与 start.bat 同级）。")
	} else {
		fmt.Println("  授权文件内容（保存为 license.dat 发给客户）:")
		fmt.Println()
		fmt.Println(content)
	}

	fmt.Println("────────────────────────────────────────────────────")
	fmt.Printf("  ✓ 自检通过（客户 %s，到期 %s）\n", claims.Client, claims.ExpiresText())
}

func orNone(s string) string {
	if s == "" {
		return "（不绑定）"
	}
	return s
}
