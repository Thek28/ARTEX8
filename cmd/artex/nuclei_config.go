package main

// nuclei 模板路径自配。
//
// 问题：nuclei 默认在 ~/.config/nuclei/config.yaml 的 templates 字段（或
// ~/nuclei-templates）找模板，而包里把 14035 个 yaml 放在**包根目录**
// 的 nuclei-templates/ 下。两边对不上，agent 照着 skill 生成
// `nuclei -u http://target -severity high` 这类命令时会报「找不到模板」。
//
// 为什么不在命令行加 -t：agent 是自由生成命令的（skill 文档给的是示例），
// ARTEX 代码里并不拼 nuclei 的命令行，所以没法统一注入参数。
//
// 为什么不软链：Windows 建 junction 要管理员权限，os.Symlink 普通用户直接
// 失败。写 config 只需要写自己家目录，零权限、五平台一致。
//
// 和 Linux 的 install-deps.sh 关系：那个脚本也会写同一份 config（+ 额外
// 软链 ~/nuclei-templates）。这里是幂等的 —— 已经指向正确路径就跳过，
// 两边谁先跑都一样。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const nucleiConfigRel = ".config/nuclei/config.yaml"

// ensureNucleiConfig 让 nuclei 能找到包内的模板目录。
//
// 返回 (状态, 说明)。状态用于界面上那个「已就绪 / 未配置 / 缺失」指示灯：
//
//	"ok"       模板在，config 已指向它（或本来就是对的）
//	"missing"  包里没有 nuclei-templates 目录，什么都不做
//	"fixed"    原来没配或配错了，这次修好了
//	"error"    写文件失败（权限/只读家目录等），模板在但用不上
func ensureNucleiConfig(baseDir string) (status string, detail string) {
	// 找模板库：先在 exe 同目录找，再往上一级（发布包布局）。
	//
	// 为什么两级：发布包里 artex.exe 位于 <包根>/app/，而 nuclei-templates 按惯例
	// 放在 <包根>/（跟 redteam、pg 同级）。只查 baseDir 的话，所有发布包都会
	// 报 "包里没有 nuclei-templates 目录" —— 0.4.5 发出去就是这个状态，用户
	// 那边 nuclei 一直跑不了模板。
	tplDir := filepath.Join(baseDir, "nuclei-templates")
	if st, err := os.Stat(tplDir); err != nil || !st.IsDir() {
		alt := filepath.Join(filepath.Dir(baseDir), "nuclei-templates")
		if st2, err2 := os.Stat(alt); err2 == nil && st2.IsDir() {
			tplDir = alt
		} else {
			return "missing", "包里没有 nuclei-templates 目录（已查 " + baseDir + " 与 " + filepath.Dir(baseDir) + "）"
		}
	}
	abs, err := filepath.Abs(tplDir)
	if err != nil {
		abs = tplDir
	}

	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "error", "拿不到用户主目录"
	}
	cfgPath := filepath.Join(home, filepath.FromSlash(nucleiConfigRel))

	// 已有配置：看看 templates 是否已经指向我们这份
	if raw, err := os.ReadFile(cfgPath); err == nil {
		if configPointsAt(string(raw), abs) {
			return "ok", "config 已指向 " + abs
		}
		// 指向别处：备份再覆盖，别把用户自己配的模板库弄丢
		_ = os.WriteFile(cfgPath+".bak", raw, 0o600)
	}

	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		return "error", "建目录失败: " + err.Error()
	}
	body := fmt.Sprintf(`# 由 ARTEX 启动时生成 —— 指向包内自带的模板库。
# 想换成自己的模板库：改下面的 templates 路径即可，ARTEX 检测到已指向
# 别的目录就不会再覆盖（原文件会先备份成 config.yaml.bak）。
templates:
  - %s
update-check: false
disable-update-check: true
`, filepath.ToSlash(abs))
	if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
		return "error", "写 config 失败: " + err.Error()
	}
	return "fixed", "已写入 " + cfgPath
}

// configPointsAt 判断已有 config 的 templates 里有没有这一份路径。
// 只做粗糙的行级匹配 —— nuclei 的 yaml 结构很简单，够用。
func configPointsAt(raw, want string) bool {
	want = normalizePath(want)
	for _, line := range strings.Split(raw, "\n") {
		l := strings.TrimSpace(line)
		if !strings.HasPrefix(l, "- ") {
			continue
		}
		v := strings.TrimSpace(strings.TrimPrefix(l, "- "))
		v = strings.Trim(v, `"'`)
		if normalizePath(v) == want {
			return true
		}
	}
	return false
}

// normalizePath 把路径统一成「小写 + 正斜杠」再比较。
//
// 不能只用 filepath.ToSlash：它只转当前系统的分隔符，在 Linux 上跑时
// Windows 反斜杠路径原样留着，比较永远不相等。这里直接暴力替换。
func normalizePath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return strings.ToLower(strings.TrimSpace(p))
}
