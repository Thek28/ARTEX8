package honeydetect

// L3 登录后检查(HONEYPOT-DETECTION-DESIGN.md 二·L3):数据已经在 shell 里了,
// 这一层只用"目标自己产的数"判真假——低交互蜜罐(Cowrie/HFish 类)在登录后
// 最容易露馅:内存不涨、进程时间戳全一样、负载永远不动、文件系统没有历史。
//
// 设计约束:
//   - 一次 exec 跑完(脚本内自带 sleep),把往返次数压到 1,减少噪声与暴露;
//   - 全部只读命令(meminfo/loadavg/ps/passwd/ls/uname),不写文件、不联网;
//   - 只做解析与判分,不碰会话层——server 侧工具拿到输出后调这里,便于单测。
//
// 已知边界:高交互蜜罐(真实 OS)在这一层同样看不出来;这一层抓的是
// "合成出来的假系统",对 Cowrie 这类近确定。

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// L3Script 返回登录后检查脚本(Linux/POSIX sh)。
// 段落用 ###TAG 分隔,便于解析;两次采样之间 sleep 2,用来判"会不会变"。
func L3Script() string {
	var b strings.Builder
	b.WriteString("echo '###MEM1'; grep -E '^(MemTotal|MemFree|MemAvailable)' /proc/meminfo 2>/dev/null; ")
	b.WriteString("echo '###PS'; ps -eo pid,etime,comm 2>/dev/null | head -40; ")
	b.WriteString("echo '###UP1'; cat /proc/loadavg 2>/dev/null; ")
	b.WriteString("echo '###FS1'; ls -la --time-style=long-iso / 2>/dev/null | head -30; ")
	b.WriteString("echo '###PASSWD'; head -40 /etc/passwd 2>/dev/null; ")
	b.WriteString("echo '###UNAME'; uname -a 2>/dev/null; ")
	b.WriteString("sleep 2; ")
	b.WriteString("echo '###MEM2'; grep -E '^(MemTotal|MemFree|MemAvailable)' /proc/meminfo 2>/dev/null; ")
	b.WriteString("echo '###UP2'; cat /proc/loadavg 2>/dev/null; ")
	b.WriteString("echo '###FS2'; ls -la --time-style=long-iso / 2>/dev/null | head -30; ")
	b.WriteString(L3AuthScript())
	b.WriteString("; echo '###END'")
	return b.String()
}

// L3Sections 把脚本输出切成 tag → 正文。
func L3Sections(out string) map[string]string {
	sec := map[string]string{}
	var cur string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "###") {
			cur = strings.TrimSpace(strings.TrimPrefix(line, "###"))
			continue
		}
		if cur == "" {
			continue
		}
		sec[cur] += line + "\n"
	}
	return sec
}

var reMem = regexp.MustCompile(`(?m)^(MemTotal|MemFree|MemAvailable):\s*(\d+)\s*kB`)

// memValues 解析 meminfo 段,返回字段 → 数值。
func memValues(seg string) map[string]int64 {
	out := map[string]int64{}
	for _, m := range reMem.FindAllStringSubmatch(seg, -1) {
		if v, err := strconv.ParseInt(m[2], 10, 64); err == nil {
			out[m[1]] = v
		}
	}
	return out
}

// AnalyzeMeminfo 对比两次采样:MemFree/MemAvailable 完全不动 = 内存是伪造的。
// 真实 Linux 即使空闲,MemFree 也会在 2 秒内抖动几百 KB 到数 MB。
func AnalyzeMeminfo(a, b string) []Signal {
	va, vb := memValues(a), memValues(b)
	if len(va) == 0 || len(vb) == 0 {
		return nil
	}
	if va["MemFree"] == vb["MemFree"] && va["MemAvailable"] == vb["MemAvailable"] && va["MemFree"] > 0 {
		return []Signal{{
			Name: "meminfo_frozen", Category: "postlogin", Weight: 0.85,
			Detail: fmt.Sprintf("两次采样 (%ds 间隔) MemFree 与 MemAvailable 完全不变 (free=%d kB, avail=%d kB)",
				2, va["MemFree"], va["MemAvailable"]),
		}}
	}
	return nil
}

var rePS = regexp.MustCompile(`(?m)^\s*\d+\s+(\S+)\s+(\S+)\s*$`)

// AnalyzePS 看进程表是不是"静态渲染"的。
//
// 第一版写法踩过坑(在真实服务器上误报):很多人以为"etime 相同 = 假",
// 但真实主机上开机时启动的守护进程 etime 本来就一样(5-15:58:11 一大片)。
// 真正可靠的判据是这两条:
//  1. ps 自己的 etime 不接近 0 —— 真实 ps 进程生命周期只有毫秒级,永远显示 00:00;
//     假系统的进程表是渲染出来的,ps 也会带上那个固定 etime;
//  2. 绝大多数进程 etime 相同、且这个 etime 小于 1 小时 —— 开机一小时的机器上,
//     不可能几十个系统服务同时"启动于同一秒"。
func AnalyzePS(seg string) []Signal {
	type proc struct{ etime, comm string }
	var procs []proc
	for _, line := range strings.Split(strings.TrimSpace(seg), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		procs = append(procs, proc{etime: f[1], comm: strings.Join(f[2:], " ")})
	}
	if len(procs) == 0 {
		return nil
	}
	var sigs []Signal

	// 1) ps 自身 etime 不是 00:00
	for _, pr := range procs {
		name := strings.ToLower(pr.comm)
		if name == "ps" || strings.HasPrefix(name, "ps ") {
			if sec := parseEtime(pr.etime); sec < 0 || sec > psSelfStaleLimit {
				sigs = append(sigs, Signal{
					Name: "ps_self_stale", Category: "postlogin", Weight: 0.65,
					Detail: fmt.Sprintf("ps 进程自身的 etime 是 %s(真实 ps 只活毫秒级),进程表是渲染出来的", pr.etime),
				})
			}
			break
		}
	}

	// 2) 大量进程 etime 相同且该 etime 很短(<1 小时)
	etimes := map[string]int{}
	for _, pr := range procs {
		etimes[pr.etime]++
	}
	for et, n := range etimes {
		if len(procs) >= 6 && n*10 >= len(procs)*8 {
			if sec := parseEtime(et); sec >= 0 && sec < 3600 {
				sigs = append(sigs, Signal{
					Name: "ps_etimes_identical", Category: "postlogin", Weight: 0.5,
					Detail: fmt.Sprintf("%d/%d 个进程 etime 都是 %s(且不足 1 小时),不可能同时启动", n, len(procs), et),
				})
				break
			}
		}
	}

	if len(procs) <= 3 {
		sigs = append(sigs, Signal{
			Name: "ps_too_few", Category: "postlogin", Weight: 0.4,
			Detail: fmt.Sprintf("进程列表只有 %d 项,真实 Linux 主机不会这么干净", len(procs)),
		})
	}
	return sigs
}

// parseEtime 把 ps 的 etime 解析成秒数,支持 MM:SS / HH:MM:SS / D-HH:MM:SS。
// 解析失败返回 -1。
func parseEtime(et string) int {
	et = strings.TrimSpace(et)
	days := 0
	if i := strings.IndexByte(et, '-'); i > 0 {
		d, err := strconv.Atoi(et[:i])
		if err != nil {
			return -1
		}
		days, et = d, et[i+1:]
	}
	parts := strings.Split(et, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return -1
	}
	var nums []int
	for _, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil {
			return -1
		}
		nums = append(nums, v)
	}
	sec := 0
	if len(nums) == 3 {
		sec = nums[0]*3600 + nums[1]*60 + nums[2]
	} else {
		sec = nums[0]*60 + nums[1]
	}
	return days*86400 + sec
}

// psSelfStaleLimit 是 ps 自身 etime 的合理上限(秒)。真实 ps 只活毫秒级,
// 留 10 秒余量兼容极慢的 webshell 通道。
const psSelfStaleLimit = 10

// AnalyzeLoadavg 两次采样完全一致 = 负载是写死的。真实系统即使空闲,
// 1 分钟负载也会在两位小数上抖动。
func AnalyzeLoadavg(a, b string) []Signal {
	fa := strings.Fields(strings.TrimSpace(a))
	fb := strings.Fields(strings.TrimSpace(b))
	if len(fa) < 3 || len(fb) < 3 {
		return nil
	}
	if fa[0] == fb[0] && fa[1] == fb[1] && fa[2] == fb[2] {
		return []Signal{{
			Name: "loadavg_frozen", Category: "loadavg", Weight: 0.15,
			Detail: "两次采样的 1/5/15 分钟负载完全相同(" + fa[0] + " " + fa[1] + " " + fa[2] + ")",
		}}
	}
	return nil
}

// cowrieDefaultUsers 是 Cowrie/kippo 默认 fs 里的账号(公开默认值)。
var cowrieDefaultUsers = []string{"richard:", "phil:", "svr04"}

// AnalyzePasswd 命中蜜罐默认账号。
func AnalyzePasswd(seg string) []Signal {
	low := strings.ToLower(seg)
	for _, u := range cowrieDefaultUsers {
		if strings.Contains(low, u) {
			return []Signal{{
				Name: "passwd_honeypot_user", Category: "postlogin", Weight: 0.7,
				Detail: " /etc/passwd 里出现蜜罐默认账号: " + strings.TrimSuffix(u, ":"),
			}}
		}
	}
	return nil
}

var reLS = regexp.MustCompile(`(?m)^[dl-][rwxsStT-]{9}[.+@]?\s+\d+\s+\S+\s+\S+\s+[\d,]+\s+(\d{4}-\d{2}-\d{2} \d{2}:\d{2})\s+(\S+)`)

// AnalyzeFS 看根目录时间戳分布:假文件系统常用同一批固定时间(或全部很老),
// 真实主机的 / 下通常混着不同年代与近期的变更。
func AnalyzeFS(seg string) []Signal {
	dates := map[string]int{}
	total := 0
	for _, m := range reLS.FindAllStringSubmatch(seg, -1) {
		total++
		dates[m[1][:10]]++
	}
	if total < 6 {
		return nil
	}
	for d, n := range dates {
		if n*10 >= total*8 {
			return []Signal{{
				Name: "fs_timestamps_uniform", Category: "postlogin", Weight: 0.35,
				Detail: fmt.Sprintf("/ 下 %d/%d 个条目的修改日期都是 %s,文件系统像是批量生成的", n, total, d),
			}}
		}
	}
	return nil
}

// ScoreL3 把登录后信号聚合(同类别取最高,跨类概率或)并给出判定建议。
func ScoreL3(sigs []Signal) float64 { return ScoreSignals(sigs) }

// L3Verdict 把 L3 分折算成处置建议。
func L3Verdict(score float64) string {
	switch {
	case score >= 0.85:
		return "确认蜜罐:立即丢弃该立足点,不再投递/利用,该方向封锁"
	case score >= 0.6:
		return "强疑似:只做只读观察,不投递工具/凭据,准备换线"
	case score > 0:
		return "弱信号:保持低交互,继续收集(不要据此单独封锁方向)"
	}
	return "未见异常:但仍不等于非蜜罐,控制噪声"
}
