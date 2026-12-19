package server

import (
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/shirou/gopsutil/v4/process"
)

// killProcessesUnderDir 杀掉所有工作目录落在 dir 之下（含 dir 本身）的进程，
// 每个都连子孙一起杀。返回杀掉的顶层进程数。
//
// 为什么需要这个：Pause 取消的是 context，exec.CommandContext 只会杀**直接
// 子进程**。而 worker 跑的是 `cmd /c powershell -Command ...` → powershell 再
// 拉起 python，taskkill 之前那个 cmd 一死，powershell 和 python 就成了孤儿，
// 继续持着 cwd 和网络连接。实测任务 636 暂停后残留：
//
//	PID=38648 python.exe      cwd=D:\ARTEX\data\tasks\636\i12388
//	PID=40380 powershell.exe  cwd=D:\ARTEX\data\tasks\636\i12388
//
// 这两个不光是白烧 CPU —— Windows 不允许重命名被当作 cwd 的目录，于是任务
// 删除时会报 `rename ... Access is denied`。
//
// 用 cwd 而不是进程树定位是有意的：worker 的每个 Bash 都以任务目录为工作目录
// 启动（opts.WorkingDir = runDir / cmdOutDir），这条路径比 PID 父子关系可靠 ——
// 孤儿恰恰是「父子链已经断了」的那批。
// agentChildNames 是「agent 会用来执行命令的进程名」白名单。
//
// 命令行匹配只对这批生效：否则编辑器/终端/浏览器的命令行里一旦出现任务路径
// （打开过那个目录下的文件、或者在任务目录里开过终端），就会被当成残留进程杀掉。
var agentChildNames = map[string]bool{
	"cmd.exe": true, "powershell.exe": true, "pwsh.exe": true,
	"bash.exe": true, "sh.exe": true, "wsl.exe": true,
	"python.exe": true, "python3.exe": true, "pythonw.exe": true,
	"node.exe": true, "ruby.exe": true, "perl.exe": true,
	"java.exe": true, "javaw.exe": true, "dotnet.exe": true,
	"curl.exe": true, "wget.exe": true, "nc.exe": true, "ncat.exe": true,
	"ssh.exe": true, "plink.exe": true, "socat.exe": true,
	"nuclei.exe": true, "httpx.exe": true, "ffuf.exe": true, "fscan.exe": true,
	"gogo.exe": true, "chisel.exe": true, "frpc.exe": true, "suo5.exe": true,
}

func killProcessesUnderDir(dir string) int {
	if dir == "" {
		return 0
	}
	dir = strings.ToLower(filepath.Clean(dir))
	procs, err := process.Processes()
	if err != nil {
		return 0
	}
	var hits []int
	for _, p := range procs {
		// 永远不碰 init 和内核线程：pid<=1 或 <100 的一律跳过。
		// 老实现没有这条，撞上 pid 复用 + 进程组匹配就会把系统服务带走。
		if p.Pid <= 1 || p.Pid < 100 {
			continue
		}
		// 判据一：cwd 在任务目录下。
		//
		// 必须按「目录边界」比，不能用裸前缀：任务 6 的目录
		// /data/tasks/6 会把 /data/tasks/60、/61 的进程一起算进来。
		if cwd, err := p.Cwd(); err == nil && cwd != "" {
			c := strings.ToLower(filepath.Clean(cwd))
			if c == dir || strings.HasPrefix(c, dir+string(os.PathSeparator)) {
				hits = append(hits, int(p.Pid))
				continue
			}
		}
		// 判据二：命令行里出现任务目录的绝对路径。
		//
		// 为什么需要第二条：agent 常用 cmd /c 加绝对路径起后台任务，这种进程的
		// cwd 是 System32（启动时没指定工作目录），只按 cwd 判会漏掉。
		// 实测任务 728 有 67 个相关进程，其中只有 20 个的 cwd 落在任务目录内。
		// 只认真实执行命令的那几类进程。命令行匹配容易误伤 ——
		// 编辑器/终端打开任务目录下的文件时，它们的命令行里也会出现这个路径，
		// 按路径一刀切会把用户的 VSCode、Windows Terminal 一起杀掉。
		if cmdline, err := p.Cmdline(); err == nil && cmdline != "" {
			name, _ := p.Name()
			if agentChildNames[strings.ToLower(name)] && strings.Contains(strings.ToLower(cmdline), dir) {
				hits = append(hits, int(p.Pid))
			}
		}
	}
	for _, pid := range hits {
		killTree(pid)
	}
	if len(hits) > 0 {
		log.Printf("[cleanup] 任务目录 %s 下清理了 %d 个残留进程", dir, len(hits))
	}
	return len(hits)
}

// killTaskResiduals 按任务 id 清理其工作目录下的残留进程。
// killTaskResidualsForEngine 是 Engine 侧的入口（Engine 拿不到 Server）。
//
// 为什么完成后也要清：暂停和删除早就清过了，但任务正常完成/超时收尾一直没清。
// agent 会用 wmic process call create 起 daemon（为了脱离会话、让命令超时杀不掉它），
// 那种进程的 cwd 在 data/tasks/<id>/ 下、父子链已断，cancelExec 够不到。
// 不清的后果：任务做完 daemon 还在跑，白烧 CPU、还继续对着目标发请求。
func killTaskResidualsForEngine(root, taskID string) int {
	if root == "" || taskID == "" {
		return 0
	}
	return killProcessesUnderDir(filepath.Join(root, "tasks", taskID))
}

func (s *Server) killTaskResiduals(taskID string) {
	if s == nil || s.m == nil || taskID == "" {
		return
	}
	root := s.m.dir
	if root == "" {
		return
	}
	killProcessesUnderDir(filepath.Join(root, "tasks", taskID))
}
