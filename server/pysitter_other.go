//go:build !windows

package server

import (
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// listPythonProcs 用 ps 枚举 python 进程（macOS / Linux）。
//
// ps -eo 的列：
//
//	pid, ppid, rss(KB), etime(已运行时长), args(完整命令行)
//
// 判孤儿要 ppid，限数量要 pid，日志里想看清楚是谁就用 args。
func listPythonProcs() ([]pyProc, error) {
	out, err := exec.Command("ps", "-eo", "pid=,ppid=,rss=,etime=,args=").Output()
	if err != nil {
		return nil, err
	}
	var procs []pyProc
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		args := strings.Join(f[3:], " ")
		// 只认解释器本身在跑，不认命令行里"提到"python 的（比如 grep python）
		if !isPythonArgs(args) {
			continue
		}
		pid, e1 := strconv.Atoi(f[0])
		ppid, e2 := strconv.Atoi(f[1])
		if e1 != nil || e2 != nil {
			continue
		}
		rss, _ := strconv.ParseInt(f[2], 10, 64)
		procs = append(procs, pyProc{
			PID:     pid,
			PPID:    ppid,
			RSSKB:   rss,
			Elapsed: parseEtime(f[3]),
			CmdLine: clipCmd(args),
		})
	}
	return procs, nil
}

// livePIDs 拿全部 PID。
func livePIDs() map[int]bool {
	out := map[int]bool{}
	b, err := exec.Command("ps", "-eo", "pid=").Output()
	if err != nil {
		return out
	}
	for _, s := range strings.Fields(string(b)) {
		if pid, err := strconv.Atoi(s); err == nil {
			out[pid] = true
		}
	}
	return out
}

// isPythonArgs 判断这一行 ps 输出的进程确实是 python 解释器。
// ps 的 args 第一个字段是可执行文件路径，形如：
//
//	/usr/bin/python3.13 script.py
//	/opt/homebrew/bin/python3 -m http.server
//	python3
func isPythonArgs(args string) bool {
	if args == "" {
		return false
	}
	first := args
	if i := strings.IndexByte(args, ' '); i > 0 {
		first = args[:i]
	}
	if i := strings.LastIndexByte(first, '/'); i >= 0 {
		first = first[i+1:]
	}
	lower := strings.ToLower(first)
	if lower == "python" || lower == "python3" || lower == "pythonw" {
		return true
	}
	// python3.11 / python3.13 这种带版本号的
	if strings.HasPrefix(lower, "python3.") || strings.HasPrefix(lower, "python2.") {
		return true
	}
	return false
}

// parseEtime 把 ps 的 etime 解析成时长。
// 格式：[[dd-]hh:]mm:ss
func parseEtime(s string) time.Duration {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	var days int
	if i := strings.IndexByte(s, '-'); i > 0 {
		d, err := strconv.Atoi(s[:i])
		if err == nil {
			days = d
		}
		s = s[i+1:]
	}
	parts := strings.Split(s, ":")
	var h, m, sec int
	switch len(parts) {
	case 3:
		h, _ = strconv.Atoi(parts[0])
		m, _ = strconv.Atoi(parts[1])
		sec, _ = strconv.Atoi(parts[2])
	case 2:
		m, _ = strconv.Atoi(parts[0])
		sec, _ = strconv.Atoi(parts[1])
	case 1:
		sec, _ = strconv.Atoi(parts[0])
	}
	total := ((days*24+h)*60+m)*60 + sec
	return time.Duration(total) * time.Second
}

// killTree 杀进程及其进程组。
//
// python 常被 sh -c 包一层，只 kill 父进程会留下它，所以整组杀。
//
// ⚠ 这里的三条护栏是血换来的，别删：
//
//	pid<=1         —— 1 是 init；kill(1) 在容器里能打穿，宿主上至少是无效操作
//	pgid<=1        —— `kill -9 -1` 等于「杀掉这台机器上所有进程」。旧实现只挡了
//	                  字符串 "0"/"1"，ps 输出带换行/多值时形同没挡。实测事故：
//	                  点一次「暂停任务」，systemd 的 17 个服务（sshd、polkit、udevd、
//	                  postgres、journald…）同一秒全部 SIGKILL，网页直接打不开。
//	pgid==自身组   —— 把 ARTEX 自己和同组兄弟一起带走，等于自杀
//
// 每次整组杀都留一行日志（pid/pgid/cmd），下次真出事能直接定位是谁下令的。
func killTree(pid int) {
	if pid <= 1 || pid == os.Getpid() {
		return
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(runOut("ps", "-o", "pgid=", "-p", strconv.Itoa(pid))))
	self := syscall.Getpgrp()
	if err == nil && pgid > 1 && pgid != self && pgid != os.Getpid() {
		cmd := clipCmd(strings.TrimSpace(runOut("ps", "-o", "args=", "-p", strconv.Itoa(pid))))
		log.Printf("[killtree] 整组杀 pid=%d pgid=%d cmd=%s", pid, pgid, cmd)
		exec.Command("kill", "-9", "-"+strconv.Itoa(pgid)).Run()
	}
	exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
}

func runOut(name string, args ...string) string {
	b, err := exec.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return string(b)
}
