package server

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// autoBindLocalTools 在首次启动时把随包、就地可用的工具登记进 tools 表。
//
// # 为什么必须由程序自己来做
//
// 安装脚本执行时 artex 数据库和 schema 都还不存在 —— 两者都是本程序启动时
// 由 db.Open → ensureDatabase / applySchema 创建的。脚本连不上库、更绑不了表，
// 只能静默失败。放在这里则是「表刚建好、第一个请求还没进来」的时机，天然正确。
//
// # 目录约定
//
//   - 程序数据目录（dataDir）= <exeDir>/data，工具链放在它的 tools 子目录下。
//     tunnel 等子系统硬编码按这个找，所以工具必须放这里。
//   - 红队工具箱放在部署根的 redteam/toolkit（不属于运行数据，不随 dataDir 走）。
//
// 分发包结构：<root>/app/artex.exe + <root>/app/data/tools + <root>/redteam/toolkit
//
// # 幂等与不覆盖
//
// tools 表里只要已有一条 kind='shell' 行就整体跳过 —— 既尊重用户自己加的，
// 也避免每次启动都重写一遍描述。
func (s *Server) autoBindLocalTools() {
	if s.m == nil || s.m.pg == nil {
		return
	}
	pg := s.m.pg

	var existing int
	if err := pg.QueryRow(`SELECT count(*) FROM tools WHERE kind='shell'`).Scan(&existing); err != nil {
		log.Printf("[autobind] 查询 tools 表失败，跳过工具绑定: %v", err)
		return
	}
	// 这里原来有一句 `if existing > 0 { return }` —— 只要有任何一个 shell 工具
	// 就整个跳过。后果：老库从旧版本升级上来（tools 表里早有 nuclei/ffuf），
	// 新版本加的 gogo / fscan / ligolo / httpx / katana 全都登记不上，
	// 表现就是「技能里让用 gogo，工具列表里却没有这个工具」。
	//
	// 现在改成每次都跑一遍。插入语句本来就是 ON CONFLICT (key) DO NOTHING，
	// 已有的工具不会重复插、也不会被覆盖，缺的会被补上。
	_ = existing

	root := deployRoot()

	// 程序数据目录下的 tools（tunnel 等按此约定查找）
	toolsDir := filepath.Join(s.m.dir, "tools")
	if !dirExists(toolsDir) {
		// 兼容整机搬迁布局：<root>/data/tools
		toolsDir = filepath.Join(root, "data", "tools")
	}
	kitDir := filepath.Join(root, "redteam", "toolkit")
	hasTools := dirExists(toolsDir)
	hasKit := dirExists(kitDir)
	if !hasTools && !hasKit {
		return
	}

	pyAbs := filepath.Join(toolsDir, "python313", "python.exe")
	hasPy := fileExistsAuto(pyAbs)
	// 包内没带 python313 时回退系统 Python（Linux/mac 分发包就是这个情况）。
	// 以前这块整段跳过，导致买家 apt/pip 装好的 sqlmap、impacket、nxc
	// 一个都登记不上 —— agent 永远不知道有这些工具，只能用降级方案。
	sysPy := ""
	if !hasPy {
		for _, cand := range []string{"python3", "python"} {
			if p, err := exec.LookPath(cand); err == nil {
				sysPy = p
				break
			}
		}
	}

	agents := `["worker","worker.intranet","pentest","exploit","cloud","avevasion","mainagent","auto"]`

	// inTools=true 表示相对 toolsDir，否则相对部署根
	type tool struct {
		key, rel, desc string
		inTools        bool
		viaPython      bool
		// isDir 表示 rel 指向目录而不是文件。fileExistsAuto 明确排除目录，
		// 所以这类「字典目录 / 工具组根目录」必须单独用 dirExists 判定，
		// 否则永远登记不上（这正是 wordlists / impacket 在全新库里缺失的原因）。
		isDir bool
	}
	catalog := []tool{
		{"nuclei", `nuclei`, "nuclei 模板化漏洞扫描（CVE/暴露面/默认口令）", true, false, false},
		{"ffuf", `ffuf`, "目录/参数 fuzz（可替代 dirb、wfuzz）", true, false, false},
		{"naabu", `naabu`, "ProjectDiscovery 快速端口扫描", true, false, false},
		{"subfinder", `subfinder`, "子域枚举（被动源聚合）", true, false, false},
		{"dnsx", `dnsx`, "DNS 批量解析与爆破", true, false, false},
		{"chisel", `chisel`, "HTTP/WebSocket 隧道；走平台 tunnel 子系统部署，不要裸跑", true, false, false},
		{"mimikatz", `mimikatz`, "Windows 凭据提取（目标侧投递执行）", true, false, false},
		{"lazagne", `laZagne`, "本机保存口令批量提取（目标侧投递执行）", true, false, false},
		{"ligolo", `ligolo-agent`, "ligolo-ng 目标侧 agent（TUN 组网）", true, false, false},
		// proxy 是控制端，在本机跑（建 TUN 网卡、给 agent 下发路由）。
		// 它不打目标，但没有它 agent 连不上来，所以也要登记。
		{"ligolo-proxy", `ligolo-proxy`, "ligolo-ng 控制端 proxy（本机建 TUN，接目标侧 agent）", true, false, false},
		// peass 包里的文件名各平台/各批次不一样（linpeas.sh、linpeas-linux-amd64.sh、
		// winPEASx64.exe…），写死任何一个都会在别的包上登记失败。
		// 这里按实际存在的文件挑，一个都没有时整条跳过。
		{"peass", peassRel(runtime.GOOS, toolsDir), "提权枚举脚本集（" + peassLabel(runtime.GOOS) + "）：linpeas / winPEAS", true, false, false},
		// gogo / fscan 走 data/tools（军火库），不再依赖 redteam/toolkit ——
		// 那个目录 1.2 GB，绝大多数是没人用的 GUI webshell 客户端，已清理。
		{"gogo", `gogo`, "gogo v2 内网自动化扫描（大网段首选）", true, false, false},
		{"fscan", `fscan`, "fscan 内网综合扫描（存活/端口/未授权）", true, false, false},
		{"suo5", `suo5`, "suo5 WebShell SOCKS5 隧道（内网突破首选）", true, false, false},
		{"httpx", `httpx`, "HTTP 探测：存活、标题、指纹、技术栈，适合批量处理 URL 与子域结果", true, false, false},
		{"katana", `katana`, "Web 爬虫：抓页面链接与 JS 里暴露的接口，配合 httpx 铺面", true, false, false},
		{"ksubdomain", `ksubdomain`, "无状态子域爆破（比 subfinder 更快的暴力枚举，可配合字典做 DNS 层铺面）", true, false, false},
		{"gospider", `gospider`, "轻量爬虫：URL/JS 收集，内置 LinkFinder 从 JS 提链接，小内存服务器的主力", true, false, false},
		{"frpc", `frpc`, "frp 隧道客户端；走平台 tunnel 子系统部署，不要裸跑", true, false, false},
		{"frps", `frps`, "frp 隧道服务端（自有 VPS 侧）", true, false, false},
		// 目录型条目：注册的是「一组东西在哪、怎么用」，本身不可执行。
		// impacket 不是单个二进制——它是一组 python 脚本，靠 python313 解释器跑；
		// 这条的作用是让 agent 知道"要用绝对路径的 python313，不要裸 python"。
		{"impacket", `python313`, "impacket：Windows 协议工具集。secretsdump/psexec/wmiexec/smbclient/GetNPUsers/GetUserSPNs/ntlmrelayx，全部走包内 python313 绝对路径调用。", true, false, true},
		{"wordlists", `wordlists`, "常用字典目录（不可执行，供爆破类命令引用）：dir-common-10769.txt 目录/文件爆破、subdomain-20024.txt 子域枚举、top_100.txt 端口。配合 ffuf / dirsearch / ksubdomain 使用。", true, false, true},
	}
	if hasPy {
		// Python 工具必须两段式调用：<python> <Scripts\xxx.py>。
		// 那些 105KB 的 .exe launcher 依赖 venv 里的解释器，换机器就废，所以不登记。
		pys := []tool{
			{"secretsdump", `Scripts\secretsdump.py`, "impacket：远程导出 SAM/LSA/NTDS（需域凭据或哈希）", true, true, false},
			{"psexec", `Scripts\psexec.py`, "impacket：PsExec 远程执行，拿 SYSTEM", true, true, false},
			{"wmiexec", `Scripts\wmiexec.py`, "impacket：WMI 远程执行（比 PsExec 隐蔽）", true, true, false},
			{"atexec", `Scripts\atexec.py`, "impacket：计划任务远程执行", true, true, false},
			{"smbclient", `Scripts\smbclient.py`, "impacket：SMB 文件浏览与上传下载", true, true, false},
			{"getnpusers", `Scripts\GetNPUsers.py`, "impacket：AS-REP roasting 取可爆破哈希", true, true, false},
			{"getuserspns", `Scripts\GetUserSPNs.py`, "impacket：Kerberoasting 取服务票据", true, true, false},
			{"nxc", `Scripts\_nxc-cli.py`, "NetExec：SMB/WinRM/LDAP/MSSQL 协议执行与口令喷洒", true, true, false},
			{"sqlmap", `Scripts\_sqlmap-cli.py`, "sqlmap：SQL 注入检测与利用", true, true, false},
			{"pypykatz", `Scripts\_pypykatz-cli.py`, "pypykatz：LSASS dump 离线解析", true, true, false},
			// 这两个 import 同目录模块，必须先 cd 再跑
			{"dirsearch", `dirsearch\dirsearch.py`, "目录/文件爆破（Python）。用法：先 cd 到该文件所在目录再执行", true, true, false},
			{"oneforall", `oneforall\oneforall.py`, "子域收集 OneForAll（Python）。用法：先 cd 到该文件所在目录再执行", true, true, false},
		}
		// 这批引用的是程序数据目录下 python313 的 Scripts，需以 python313 为基准；
		// 但 dirsearch / oneforall 是独立目录（data/tools/dirsearch 等），不加前缀。
		for _, t := range pys {
			if t.key != "dirsearch" && t.key != "oneforall" {
				t.rel = `python313\` + t.rel
			}
			catalog = append(catalog, t)
		}
	} else if sysPy != "" {
		// 没有包内 python313，但系统有 python3：包内的两个 Python 脚本
		// （dirsearch / oneforall）照样能用系统解释器跑。
		// 注意 pyAbs 这时要换成系统解释器，下面拼 usage 用的是 pyAbs。
		pyAbs = sysPy
		for _, t := range []tool{
			{"dirsearch", `dirsearch\dirsearch.py`, "目录/文件爆破（Python）。用法：先 cd 到该文件所在目录再执行", true, true, false},
			{"oneforall", `oneforall\oneforall.py`, "子域收集 OneForAll（Python）。用法：先 cd 到该文件所在目录再执行", true, true, false},
		} {
			catalog = append(catalog, t)
		}
	}

	// 系统 PATH 里的 Python 工具（Linux/mac 买家自行 apt/pip/pipx 安装的）。
	// 包内 python313 存在时不重复登记 —— 包内那份是配套的，优先。
	// 用 LookPath 探测命令行入口，找到哪个登记哪个，找不到静默跳过。
	//   apt install sqlmap        → sqlmap
	//   pip install impacket      → secretsdump.py / psexec.py / …（装到 ~/.local/bin）
	//   pipx install netexec      → nxc
	//   pip install pypykatz      → pypykatz
	if !hasPy {
		pathTools := []struct{ key, bin, desc string }{
			{"secretsdump", "secretsdump.py", "impacket：远程导出 SAM/LSA/NTDS（需域凭据或哈希）"},
			{"psexec", "psexec.py", "impacket：PsExec 远程执行，拿 SYSTEM"},
			{"wmiexec", "wmiexec.py", "impacket：WMI 远程执行（比 PsExec 隐蔽）"},
			{"atexec", "atexec.py", "impacket：计划任务远程执行"},
			{"smbclient", "smbclient.py", "impacket：SMB 文件浏览与上传下载"},
			{"getnpusers", "GetNPUsers.py", "impacket：AS-REP roasting 取可爆破哈希"},
			{"getuserspns", "GetUserSPNs.py", "impacket：Kerberoasting 取服务票据"},
			{"nxc", "nxc", "NetExec：SMB/WinRM/LDAP/MSSQL 协议执行与口令喷洒"},
			{"sqlmap", "sqlmap", "sqlmap：SQL 注入检测与利用"},
			{"pypykatz", "pypykatz", "pypykatz：LSASS dump 离线解析"},
			{"dirsearch", "dirsearch", "目录/文件爆破（Python，系统 PATH）"},
			// impacket 在 Linux 上是 pip 包，没有单一入口二进制；secretsdump 等
			// 单独登记后，这条只作为「impacket 套件在哪、怎么调」的说明项存在。
			{"impacket", "python3", "impacket：Windows 协议工具集（pip 安装，走系统 python3）。封装命令 secretsdump/psexec/wmiexec/atexec/smbclient/GetNPUsers/GetUserSPNs 见 data/tools 下的同名软链"},
		}
		for _, pt := range pathTools {
			if p, err := exec.LookPath(pt.bin); err == nil {
				catalog = append(catalog, tool{pt.key, p, pt.desc, false, false, false})
			}
		}
	}

	bound := 0
	for _, t := range catalog {
		base := root
		if t.inTools {
			base = toolsDir
		}
		// rel 现在不带可执行扩展名（catalog 里写 nuclei，而不是 nuclei.exe），
		// 因为 macOS/Linux 的二进制没有后缀。这里按平台补候选：
		//   Windows 先试 .exe，再试原名；其它平台先试原名，再试 .exe。
		relSlash := strings.ReplaceAll(t.rel, `\`, "/")
		// PATH 探测到的工具（exec.LookPath）给的是绝对路径，不能再拼 base，
		// 否则会变成 <root>/usr/bin/sqlmap 这种不存在的组合。
		var abs string
		if strings.HasPrefix(relSlash, "/") || (len(relSlash) > 1 && relSlash[1] == ':') {
			abs = filepath.FromSlash(relSlash)
		} else {
			abs = filepath.Join(base, filepath.FromSlash(relSlash))
		}
		if !t.isDir {
			var cands []string
			if runtime.GOOS == "windows" {
				cands = []string{abs + ".exe", abs}
			} else {
				cands = []string{abs, abs + ".exe"}
			}
			found := ""
			for _, c := range cands {
				if fileExistsAuto(c) {
					found = c
					break
				}
			}
			if found == "" {
				continue
			}
			abs = found
		} else if !dirExists(abs) {
			continue
		}
		var usage string
		if t.viaPython {
			if t.key == "dirsearch" || t.key == "oneforall" {
				usage = t.desc + `  用法: cd "` + filepath.Dir(abs) + `" ; "` + pyAbs + `" "` + filepath.Base(abs) + `" <参数>`
			} else {
				usage = t.desc + `  用法: "` + pyAbs + `" "` + abs + `" <参数>`
			}
		} else if t.isDir {
			usage = t.desc + `  目录: "` + abs + `"`
		} else {
			usage = t.desc + `  用法: "` + abs + `" <参数>  (直接用绝对路径，不要用裸命令名)`
		}
		// upsert 策略：默认只在缺失时插入（用户可能改过描述），
		// 但当库里那条描述里的绝对路径在本机不存在时，说明它是从别的机器
		// （另一套部署目录、或 Windows 侧的 D:\ARTEX\data\tools）带过来的死路径，
		// 这台机器上照它根本跑不起来 —— 这种情况用本机解析出的 usage 覆盖掉。
		// 典型场景：把本机库导出/复制到 Linux 服务器后，工具全指着 D:\ 而识别不到。
		if strings.Contains(t.key, " ") {
			continue
		}
		existing := ""
		_ = pg.QueryRow(`SELECT description FROM tools WHERE key=$1`, t.key).Scan(&existing)
		if existing != "" && hasLivePath(existing) {
			continue
		}
		if _, err := pg.Exec(`
			INSERT INTO tools (key, system, description, schema, agents, enabled, kind, exec)
			VALUES ($1, false, $2, '{}'::jsonb, $3::jsonb, true, 'shell', '{}'::jsonb)
			ON CONFLICT (key) DO UPDATE SET description = EXCLUDED.description`, t.key, usage, agents); err == nil {
			bound++
		}
	}

	if hasPy {
		// 覆盖策略：包内带了 python313 就用它 —— 只有这个解释器装了 impacket/nxc 等
		// 工具依赖的包。但要保留用户自己显式配过的路径，所以只覆盖「空的」或
		// 「指向系统 Python」的值（ARTEX 启动时会自动探测系统 Python 并写进来）。
		if _, err := pg.Exec(`
			INSERT INTO settings (key, value) VALUES ('python_interpreter', $1)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value
			WHERE COALESCE(settings.value,'') = ''
			   OR settings.value ILIKE '%PyShims%'
			   OR settings.value ILIKE '%WindowsApps%'
			   OR settings.value ILIKE '%Program Files%'`, pyAbs); err == nil {
			var cur string
			if err := pg.QueryRow(`SELECT value FROM settings WHERE key='python_interpreter'`).Scan(&cur); err == nil {
				log.Printf("[autobind] python_interpreter = %s", cur)
			}
		}
	}
	if bound > 0 {
		log.Printf("[autobind] 已登记 %d 个随包工具（部署根 %s）", bound, root)
	}
}

// deployRoot 返回部署根目录。
//
// 分发包结构是 <root>/app/artex.exe，开发/整机搬迁则是 <root>/artex.exe。
// 两种都认：目录名是 app 就上一级，否则就是 exe 所在目录。
func deployRoot() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(exe)
	if strings.EqualFold(filepath.Base(dir), "app") {
		return filepath.Dir(dir)
	}
	return dir
}

func fileExistsAuto(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func dirExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// hasLivePath 判断一段描述里出现的绝对路径在本机是否真的存在。
// 描述形如:  目录/文件说明  用法: "/opt/artex/data/tools/nuclei" <参数>
// 提取所有双引号里的路径，只要有一个存在就认为它不是"死链接"（保守，避免误覆盖）。
// 没有任何引号路径（纯文字描述）时返回 true —— 那不算路径问题，保持原样。
func hasLivePath(desc string) bool {
	quoted := regexp.MustCompile(`"([^"]{2,})"`).FindAllStringSubmatch(desc, -1)
	if len(quoted) == 0 {
		return true
	}
	for _, m := range quoted {
		cand := m[1]
		if !strings.ContainsAny(cand, `\\/`) {
			continue
		}
		if fileExistsAuto(cand) || dirExists(cand) {
			return true
		}
	}
	return false
}

// peassRel 返回当前平台上实际存在的 peass 脚本相对路径（相对 data/tools）。
//
// 不写死文件名：发布包里 Linux 侧叫 linpeas-linux-amd64.sh，Windows 侧叫
// winPEASx64.exe，早期包还用过 linpeas.sh —— 任何一个名字对不上，
// autobind 就会静默跳过、工具表里也就永远没有 peass。
func peassRel(goos string, toolsDir string) string {
	cands := []string{`peass/linpeas.sh`, `peass/linpeas-linux-amd64.sh`, `peass/linpeas-macos.sh`, `peass/winPEASx64`}
	if goos == "windows" {
		cands = []string{`peass/winPEASx64`, `peass/winPEASx64.exe`, `peass/linpeas.sh`}
	}
	for _, rel := range cands {
		if st, err := os.Stat(filepath.Join(toolsDir, filepath.FromSlash(rel))); err == nil && !st.IsDir() {
			return rel
		}
	}
	// 兜底：peass 目录下随便一个脚本/可执行文件
	entries, err := os.ReadDir(filepath.Join(toolsDir, "peass"))
	if err == nil {
		for _, e := range entries {
			if !e.IsDir() && e.Name() != "" {
				return "peass/" + e.Name()
			}
		}
	}
	return ""
}

// peassLabel 给描述用的平台名。
func peassLabel(goos string) string {
	if goos == "windows" {
		return "Windows"
	}
	return "Linux/macOS"
}
