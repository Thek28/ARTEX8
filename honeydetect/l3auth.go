package honeydetect

// L3 真实性("这个系统在目标机上到底活了多久"):L2 的 authenticity 看的是域名/证书/
// 快照这类"外部生态",而登录之后能拿到另一类证据——**目标自己身上的时间痕迹**:
// machine-id 的创建时间、包管理器的历史、日志跨度、启动记录、home 目录内容。
//
// 蜜罐(尤其批量部署的演练环境)的共同特征是"新":机器刚建好、只重启过一两次、
// 没装过几个包、没有历史日志、没有真实用户留下的东西。真实业务主机恰恰相反。
//
// 判据全部来自本地文件与 /proc,只读、零外网、不依赖任何 key。

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	reLSDate = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}`)
	reLSTail = regexp.MustCompile(`[^ \t]+[ \t]*$`)
)

// L3AuthScript 追加到 L3 检查包末尾的"环境年龄"采集段。
func L3AuthScript() string {
	var b strings.Builder
	b.WriteString("echo '###NOW'; date +%s 2>/dev/null; ")
	b.WriteString("echo '###MTIME'; stat -c '%n %Y' /etc/machine-id /etc/hostname /etc/os-release /etc/passwd 2>/dev/null; ")
	b.WriteString("echo '###BOOT'; cat /proc/uptime 2>/dev/null; ")
	b.WriteString("echo '###PKG'; dpkg -l 2>/dev/null | wc -l; rpm -qa 2>/dev/null | wc -l; ls /var/lib/apt/lists 2>/dev/null | wc -l; ")
	b.WriteString("echo '###LOGS'; ls -la --time-style=long-iso /var/log 2>/dev/null | head -15; ")
	b.WriteString("echo '###BOOTS'; journalctl --list-boots 2>/dev/null | tail -3; ")
	b.WriteString("echo '###HOME'; ls -la /home 2>/dev/null | head -12; ls -A /root 2>/dev/null | head -8; ")
	b.WriteString("echo '###AUTHEND'")
	return b.String()
}

// L3AuthInput 是一次"目标自身时间痕迹"采集的结果。
type L3AuthInput struct {
	NowUnix        int64
	MachineIDMTime int64 // /etc/machine-id 的 mtime(0=拿不到)
	HostnameMTime  int64
	UptimeSec      int64 // /proc/uptime 第一列
	PkgCount       int   // dpkg/rpm 包数量(取较大值)
	AptListCount   int   // /var/lib/apt/lists 条目数
	BootRecords    int   // journalctl --list-boots 行数
	LogEntries     int   // /var/log 顶层条目数
	OldestLogDays  int   // /var/log 里最老条目距今多少天
	HomeEntries    int   // /home + /root 下条目数
	RootFiles      int
}

// ParseL3Auth 从检查包输出里解析环境年龄证据。
func ParseL3Auth(sec map[string]string) L3AuthInput {
	var in L3AuthInput
	if v := strings.TrimSpace(sec["NOW"]); v != "" {
		if n, err := strconv.ParseInt(strings.Fields(v)[0], 10, 64); err == nil {
			in.NowUnix = n
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(sec["MTIME"]), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		ts, err := strconv.ParseInt(f[len(f)-1], 10, 64)
		if err != nil {
			continue
		}
		switch {
		case strings.Contains(f[0], "machine-id"):
			in.MachineIDMTime = ts
		case strings.Contains(f[0], "hostname"):
			in.HostnameMTime = ts
		}
	}
	if f := strings.Fields(strings.TrimSpace(sec["BOOT"])); len(f) > 0 {
		if up, err := strconv.ParseFloat(f[0], 64); err == nil {
			in.UptimeSec = int64(up)
		}
	}
	pkgLines := strings.Split(strings.TrimSpace(sec["PKG"]), "\n")
	if len(pkgLines) >= 2 {
		d, _ := strconv.Atoi(strings.TrimSpace(pkgLines[0]))
		r, _ := strconv.Atoi(strings.TrimSpace(pkgLines[1]))
		if d > r {
			in.PkgCount = d
		} else {
			in.PkgCount = r
		}
	}
	if len(pkgLines) >= 3 {
		in.AptListCount, _ = strconv.Atoi(strings.TrimSpace(pkgLines[2]))
	}
	for _, line := range strings.Split(strings.TrimSpace(sec["BOOTS"]), "\n") {
		if strings.TrimSpace(line) != "" {
			in.BootRecords++
		}
	}

	// /var/log 与 /home 都用正则抓日期/条目名:ls 的列数随格式化与用户名长度变化,
	// 按固定下标取会错位(踩过这个坑)。
	oldest := -1
	for _, line := range strings.Split(strings.TrimSpace(sec["LOGS"]), "\n") {
		if strings.HasPrefix(line, "total") || strings.TrimSpace(line) == "" {
			continue
		}
		if i := reLSDate.FindStringIndex(line); i != nil {
			in.LogEntries++
			if ts, err := parseISODate(line[i[0]:i[1]]); err == nil && in.NowUnix > ts {
				days := int((in.NowUnix - ts) / 86400)
				if days > oldest {
					oldest = days
				}
			}
		}
	}
	if oldest > 0 {
		in.OldestLogDays = oldest
	}
	for _, line := range strings.Split(strings.TrimSpace(sec["HOME"]), "\n") {
		if strings.HasPrefix(line, "total") || strings.TrimSpace(line) == "" {
			continue
		}
		if !(strings.HasPrefix(line, "d") || strings.HasPrefix(line, "-") || strings.HasPrefix(line, "l")) {
			continue
		}
		name := strings.TrimSpace(reLSTail.FindString(line))
		if name == "" || name == "." || name == ".." {
			continue
		}
		in.HomeEntries++
	}
	return in
}

func parseISODate(d string) (int64, error) {
	t, err := time.Parse("2006-01-02", d)
	if err != nil {
		return 0, err
	}
	return t.Unix(), nil
}

// ScoreL3Authenticity 把"机器活了多久/有没有历史"折算成 0-1 的真实性分。
//
// 权重(时间成本型证据,蜜罐批量部署最不愿意付的):
//
//	装机包数 ≥300   +0.30 / ≥80 +0.15
//	日志跨度 ≥30 天 +0.25 / ≥7 天 +0.12
//	启动记录 ≥3 次  +0.15 / ≥2 +0.08
//	machine-id 年龄 ≥30 天 +0.15 / ≥7 天 +0.08
//	home/root 有真实内容 +0.15
func ScoreL3Authenticity(in L3AuthInput) (float64, []string) {
	if in.NowUnix == 0 {
		return 0, []string{"未能解析时间基准(NOW),跳过 L3 真实性评估"}
	}
	var score float64
	var ev []string

	switch {
	case in.PkgCount >= 300:
		score += 0.30
		ev = append(ev, fmt.Sprintf("已安装 %d 个包(+0.30)", in.PkgCount))
	case in.PkgCount >= 80:
		score += 0.15
		ev = append(ev, fmt.Sprintf("已安装 %d 个包(+0.15)", in.PkgCount))
	default:
		ev = append(ev, fmt.Sprintf("包数量仅 %d 个(无加分,新装环境特征)", in.PkgCount))
	}

	switch {
	case in.OldestLogDays >= 30:
		score += 0.25
		ev = append(ev, fmt.Sprintf("日志跨度 %d 天(+0.25)", in.OldestLogDays))
	case in.OldestLogDays >= 7:
		score += 0.12
		ev = append(ev, fmt.Sprintf("日志跨度 %d 天(+0.12)", in.OldestLogDays))
	default:
		ev = append(ev, "日志没有历史(无加分)")
	}

	switch {
	case in.BootRecords >= 3:
		score += 0.15
		ev = append(ev, fmt.Sprintf("启动记录 %d 次(+0.15)", in.BootRecords))
	case in.BootRecords >= 2:
		score += 0.08
		ev = append(ev, fmt.Sprintf("启动记录 %d 次(+0.08)", in.BootRecords))
	}

	if in.MachineIDMTime > 0 {
		age := int((in.NowUnix - in.MachineIDMTime) / 86400)
		switch {
		case age >= 30:
			score += 0.15
			ev = append(ev, fmt.Sprintf("machine-id 已存在 %d 天(+0.15)", age))
		case age >= 7:
			score += 0.08
			ev = append(ev, fmt.Sprintf("machine-id 已存在 %d 天(+0.08)", age))
		default:
			ev = append(ev, fmt.Sprintf("machine-id 仅 %d 天(无加分,系统是新装的)", age))
		}
	}

	if in.HomeEntries >= 2 || in.RootFiles >= 3 {
		score += 0.15
		ev = append(ev, fmt.Sprintf("home/root 有真实遗留内容(home=%d)", in.HomeEntries))
	} else {
		ev = append(ev, "home/root 几乎是空的(无加分)")
	}

	if in.UptimeSec > 0 && in.UptimeSec < 300 {
		ev = append(ev, fmt.Sprintf("系统启动仅 %d 秒(刚拉起)", in.UptimeSec))
	}
	if in.PkgCount >= 80 && in.AptListCount == 0 && in.BootRecords <= 1 {
		ev = append(ev, "包数量与包缓存/启动记录不一致(包管理器没有真正运行过)")
	}
	if score > 1 {
		score = 1
	}
	return score, ev
}

// L3AuthVerdict 把 L3 真实性折算成处置建议。
func L3AuthVerdict(score float64, honeypotScore float64) string {
	switch {
	case score >= 0.5:
		return "目标机有真实历史:可继续按阶梯投入推进"
	case score >= 0.25:
		if honeypotScore >= 0.5 {
			return "真实性偏低且已有蜜罐信号:按 suspected 以上处置,不投递高价值动作"
		}
		return "真实性偏低:只做只读观察,补齐更多证据再决定"
	default:
		return "目标机几乎没有历史(新装环境):按 suspected 处置,不投递工具/凭据"
	}
}
