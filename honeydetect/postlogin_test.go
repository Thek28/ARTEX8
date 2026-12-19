package honeydetect

import (
	"testing"
)

const mem1 = `MemTotal:        1017840 kB
MemFree:          812340 kB
MemAvailable:     902144 kB
`
const mem2Frozen = mem1
const mem2Real = `MemTotal:        1017840 kB
MemFree:          810112 kB
MemAvailable:     899776 kB
`

func TestAnalyzeMeminfo(t *testing.T) {
	if got := AnalyzeMeminfo(mem1, mem2Frozen); len(got) != 1 || got[0].Weight < 0.7 {
		t.Fatalf("冻结内存应命中强信号: %v", got)
	}
	if got := AnalyzeMeminfo(mem1, mem2Real); len(got) != 0 {
		t.Fatalf("正常抖动不应命中: %v", got)
	}
	if got := AnalyzeMeminfo("", mem2Real); len(got) != 0 {
		t.Fatalf("空输入不应命中: %v", got)
	}
}

const psFake = `  PID     ELAPSED COMMAND
    1       00:00 init
  102       00:00 cron
  205       00:00 sshd
  310       00:00 bash
  411       00:00 ps
  512       00:00 sh
`
const psReal = `  PID     ELAPSED COMMAND
    1    12-03:11:02 systemd
  412       03:12:45 sshd
  980       00:41:12 bash
 1024       00:00:02 ps
 1100    05:20:11 nginx
`

func TestAnalyzePS(t *testing.T) {
	if got := AnalyzePS(psFake); len(got) == 0 {
		t.Fatal("etime 全同的假进程表未被识别")
	}
	if got := AnalyzePS(psReal); len(got) != 0 {
		t.Fatalf("真实进程表被误判: %v", got)
	}
	if got := AnalyzePS("  PID ELAPSED COMMAND\n    1  00:00\n"); len(got) == 0 {
		t.Fatal("进程过少应命中弱信号")
	}
}

func TestAnalyzeLoadavg(t *testing.T) {
	if got := AnalyzeLoadavg("0.00 0.01 0.05 1/120 9981\n", "0.00 0.01 0.05 1/120 9981\n"); len(got) != 1 {
		t.Fatal("冻结负载未识别")
	}
	if got := AnalyzeLoadavg("0.00 0.01 0.05 1/120 9981\n", "0.07 0.02 0.05 2/121 9982\n"); len(got) != 0 {
		t.Fatalf("正常负载被误判: %v", got)
	}
}

func TestAnalyzePasswd(t *testing.T) {
	fake := "root:x:0:0:root:/root:/bin/bash\nrichard:x:1000:1000:Richard:/home/richard:/bin/bash\n"
	if got := AnalyzePasswd(fake); len(got) != 1 {
		t.Fatal("蜜罐默认账号未识别")
	}
	real := "root:x:0:0:root:/root:/bin/bash\ndeploy:x:1000:1000::/home/deploy:/bin/bash\n"
	if got := AnalyzePasswd(real); len(got) != 0 {
		t.Fatalf("正常 passwd 被误判: %v", got)
	}
}

const fsFake = `total 40
drwxr-xr-x  22 root root 4096 2021-06-01 10:00 .
drwxr-xr-x  22 root root 4096 2021-06-01 10:00 ..
drwxr-xr-x   2 root root 4096 2021-06-01 10:00 bin
drwxr-xr-x   3 root root 4096 2021-06-01 10:00 boot
drwxr-xr-x   5 root root 4096 2021-06-01 10:00 dev
drwxr-xr-x  60 root root 4096 2021-06-01 10:00 etc
drwxr-xr-x   3 root root 4096 2021-06-01 10:00 home
`
const fsReal = `total 68
drwxr-xr-x  20 root root 4096 2026-12-08 09:11 .
drwxr-xr-x  20 root root 4096 2026-12-08 09:11 ..
drwxr-xr-x   2 root root 4096 2026-11-02 14:22 bin
drwxr-xr-x   3 root root 4096 2026-09-14 03:41 boot
drwxr-xr-x  18 root root 3860 2026-12-08 09:10 dev
drwxr-xr-x  94 root root 4096 2026-12-07 22:03 etc
drwxr-xr-x   4 root root 4096 2026-10-21 11:55 home
`

func TestAnalyzeFS(t *testing.T) {
	if got := AnalyzeFS(fsFake); len(got) != 1 {
		t.Fatal("时间戳全同的假文件系统未识别")
	}
	if got := AnalyzeFS(fsReal); len(got) != 0 {
		t.Fatalf("真实文件系统被误判: %v", got)
	}
}

func TestL3SectionsAndVerdict(t *testing.T) {
	out := "###MEM1\n" + mem1 + "###PS\n" + psFake + "###END\n"
	sec := L3Sections(out)
	if sec["MEM1"] == "" || sec["PS"] == "" {
		t.Fatalf("分段解析失败: %v", sec)
	}
	var sigs []Signal
	sigs = append(sigs, AnalyzeMeminfo(sec["MEM1"], sec["MEM1"])...)
	sigs = append(sigs, AnalyzePS(sec["PS"])...)
	score := ScoreL3(sigs)
	if score < 0.8 {
		t.Fatalf("组合分过低: %.2f", score)
	}
	if L3Verdict(score) == "" {
		t.Fatal("应给出处置建议")
	}
}
