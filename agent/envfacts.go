package agent

import (
	"fmt"
	"runtime"
	"strings"
)

// 运行环境事实块 —— 按平台生成，随内置提示词一起播种进 agent_prompts。
//
// ## 为什么放在代码里而不是靠部署脚本
//
// 之前这块是 scripts/inject-env-facts.py 手工往库里注入的。三个问题：
//  1. 脚本注入的是**执行它的那台机器**的平台事实，打包机在 Windows 上，
//     客户在 Linux 装完就被告知「你的命令在 Windows 上，没有 /tmp」；
//  2. 脚本不在发布包里、启动脚本也不调它，新装默认没有块；
//  3. 换平台要记得重跑一次，忘了就错。
//
// 放到 BuiltinPromptSeeds() 里按 runtime.GOOS 追加，首次建库就带对的那份。
//
// ## 这块解决什么
//
// 不交代平台时 agent 会按 Linux 假设干活：反复 `ls -la /usr/bin/`、
// `find / -name ffuf`、`apt install ffuf`，然后宣布「下一步安装 ffuf」——
// 在错误的平台上永远走不通，整轮空转（实测某任务 488 次模型调用、
// 1470 万输入 token，产出 0 条已验证发现）。
//
// 已有的库不会被覆盖（SeedPromptIfEmpty 只在没有版本时播种），
// 所以老部署要继续用 inject-env-facts.py 或手工改。

// envFactsAgents 是**会真正执行命令**的 agent，只有它们需要平台事实。
//
// 排除：
//
//	planner / goals / kb_curator  纯文本工作（读态势、拆目标、知识入库）
//	mainagent                     提示词明写「不亲自执行渗透动作、不跑工具」
//	pentest / auto                走 chat 页独立执行，命令由它们自己发 —— 需要
var envFactsAgents = map[string]bool{
	"worker":          true,
	"worker.intranet": true,
	"pentest":         true,
	"auto":            true,
}

const envFactsStart = "━━ 运行环境事实（每次动手前先读一遍，别猜）━━"
const envFactsEnd = "━━ 运行环境事实结束 ━━"

// 三块共用的部分：反空转 + WAF 六变体。与平台无关。
const envFactsCommon = `- **工具缺失时的正确动作**：先查系统有没有（见上），再查上面工具箱路径；找不到就用**等价替代**
  （ffuf 代 dirb、nuclei 代 nikto、httpx 代自写探针、目标语言的解释器代 perl）。
  **禁止连续两次以上尝试安装同一个工具**，也禁止把"下一步安装 xx"当成结论输出。
- **反空转约束**：同一个动作（同一条命令 / 同一组参数）连续两次没有获得新信息 →
  必须换方法（换工具、换路径、换参数位置、换目标入口），并在 fact 里写清"换了什么、为什么"。
`

const envFactsWAF = `- 遇到 WAF 拦截（400 / 403 / 拦截页 / 超时）：**降速到 ≥3 秒/请求**，并至少换满 5 种变体
  （编码绕过 / 参数换位置 query→body→header→cookie / 换入口 源站 IP+Host 或 staging 子域 /
  换信道 代理池 / 换时序 分块或 HTTP2）之后才允许标记 blocked。
`

const envFactsWindows = `
- 你的命令执行在 **Windows** 上，shell 是 PowerShell 与 cmd.exe。
  **不是 Linux**：没有 /usr/bin、/etc、/tmp、apt、yum、systemd、procfs。
- 需要 Linux 风格命令时：用 ` + "`bash -c \"<命令>\"`" + `（Git Bash），或直接写 Windows 原生命令。
- 本机已装工具（**直接用绝对路径，不要尝试安装**；若路径不存在说明部署位置不同，
  用 ` + "`where <名字>`" + ` / ` + "`Get-ChildItem -Recurse -Filter <名字>`" + ` 在部署根目录下找）：
  * 军火库 ` + "`<部署根>\\data\\tools\\`" + `：nuclei.exe、naabu.exe、httpx、katana、ffuf.exe、
    fscan.exe、subfinder、dnsx.exe、gogo、suo5、chisel.exe、mimikatz.exe、
    laZagne.exe、ligolo-proxy、peass
  * 红队工具链 ` + "`<部署根>\\redteam\\toolkit\\`" + `：gogo.exe、fscan\\fscan_windows_x64.exe、
    suo5-windows-amd64.exe、dirsearch\\、oneforall\\、wordlists\\
  * Python（含 impacket / nxc / pypykatz / requests）：` + "`<部署根>\\data\\tools\\postx-venv\\Scripts\\python.exe`" + `
  * 字典：` + "`<部署根>\\data\\tools\\wordlists\\`" + `（dir-common-10769.txt / subdomain-20024.txt / top_100.txt）
- 路径与命令写法：
  * 路径用 ` + "`D:\\path\\to\\file`" + ` 或相对路径；**不要用** ` + "`/usr/...`、`/etc/...`、`/tmp/...`" + `
    （会报 "cannot find path"）。
  * 列目录：` + "`dir` 或 `Get-ChildItem`" + `；找文件：` + "`where` 或 `Get-Command`" + `。
    不要 ` + "`ls /`、`find / -name ...`" + `。
  * 管道/重定向按 PowerShell 语法写；复杂脚本先落盘成 .ps1 / .py 再执行。
`

const envFactsUnix = `
- 你的命令执行在 **Linux / macOS** 上，shell 是 bash 或 zsh。有 /usr/bin、/tmp、procfs 这些标准结构。
- 本机已装工具（**直接用绝对路径，不要尝试装**；若路径不存在说明部署根不同，
  用 ` + "`command -v <名字>`" + ` / ` + "`find <部署根>/data/tools -maxdepth 2 -name '<名字>*'`" + ` 去找）：
  * 军火库 ` + "`<部署根>/data/tools/`" + `：nuclei、naabu、httpx、katana、ffuf、fscan、gogo、
    subfinder、dnsx、gospider、ksubdomain、chisel、frpc、frps、ligolo-agent、
    ligolo-proxy、peass、dirsearch/、oneforall/（**没有 .exe 后缀**）
  * Python（含 impacket / nxc / pypykatz / requests）：
    ` + "`<部署根>/data/tools/postx-venv/bin/python3`" + `；没有这个 venv 就用系统 ` + "`python3`" + `
  * 字典：` + "`<部署根>/data/tools/wordlists/`" + `（dir-common-10769.txt / subdomain-20024.txt / top_100.txt）
- 路径与命令写法：
  * 路径用 ` + "`<部署根>/...`" + ` 或相对路径；**不要用** Windows 的 ` + "`C:\\`、`\\data\\tools\\`" + `、
    ` + "`Get-ChildItem`、`where`" + `（这套系统上没有）。
  * 列目录：` + "`ls -la`" + `；找文件：` + "`which` / `command -v` / `find <部署根> -maxdepth 3 -name ...`" + `。
    不要全盘 ` + "`find / -name ...`" + `（慢且没意义，工具都在部署根下）。
  * 管道/重定向按 bash/zsh 语法；复杂脚本先落盘成 .sh / .py 再执行（` + "`chmod +x`" + ` 后跑）。
- 缺依赖时的正确动作：**优先用打包好的**（工具都是静态二进制，可直接跑）；
  ` + "`pip install` / `apt install` / `brew install`" + ` 在离线部署里多半失败，试一次不通就不要再试，
  改用等价替代或已有的二进制。
`

const envFactsMacExtra = `- **Gatekeeper 提醒**：从外部拷进来的二进制第一次执行可能被拦（"cannot be opened
  because the developer cannot be verified"）。遇到时用 ` + "`xattr -d com.apple.quarantine <路径>`" + `
  解一次即可，不要反复重试同一个命令。
`

const envFactsWinTail = `- 打远程 Linux 服务的漏洞时：命令仍在**本机 Windows** 执行，通过网络协议（HTTP / SMB 客户端 /
  ssh.exe）去打，不要在本地找 Linux 二进制。
`

const envFactsUnixTail = `- 打远程 Windows 服务的漏洞时：命令仍在**本机**执行，通过网络协议（HTTP / SMB 客户端 /
  impacket 脚本 / ssh）去打，不要在本地找 Windows 二进制。
`

// EnvFactsBlock 返回当前平台的环境事实块（含首尾标记）。
func EnvFactsBlock() string {
	var b strings.Builder
	b.WriteString(envFactsStart)
	b.WriteString("\n")
	switch runtime.GOOS {
	case "windows":
		b.WriteString(envFactsWindows)
		b.WriteString(envFactsCommon)
		b.WriteString(envFactsWinTail)
	case "darwin":
		b.WriteString(envFactsUnix)
		b.WriteString(envFactsMacExtra)
		b.WriteString(envFactsCommon)
		b.WriteString(envFactsUnixTail)
	default: // linux 及其它 unix
		b.WriteString(envFactsUnix)
		b.WriteString(envFactsCommon)
		b.WriteString(envFactsUnixTail)
	}
	b.WriteString(envFactsWAF)
	b.WriteString(envFactsEnd)
	b.WriteString("\n")
	return b.String()
}

// EnvFactsPlatform 返回可读的平台名（日志/状态页用）。
func EnvFactsPlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "Windows"
	case "darwin":
		return "macOS"
	default:
		return "Linux"
	}
}

// platformSeedLine 是日志里那句「平台：Linux」。
var platformSeedLine = fmt.Sprintf("平台：%s", EnvFactsPlatform())
