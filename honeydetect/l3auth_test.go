package honeydetect

import (
	"strings"
	"testing"
)

// 真实业务主机：装了 500+ 包、日志两年、重启几十次、machine-id 很久、home 有人。
const l3AuthReal = `###NOW
1765238400
###MTIME
/etc/machine-id 1700000000
/etc/hostname 1700000000
/etc/os-release 1735689600
/etc/passwd 1760000000
###BOOT
8640000.12 34500000.00
###PKG
512
0
0
###LOGS
total 2048
drwxr-xr-x 12 root   root   4096 2024-11-02 03:11 .
drwxr-xr-x 22 root   root   4096 2024-11-02 03:11 ..
-rw-r--r--  1 root   root 998244 2026-12-08 03:11 syslog
-rw-r--r--  1 root   root  12000 2025-06-14 09:02 auth.log
drwxr-xr-x  2 root   root   4096 2024-11-02 03:11 apt
###BOOTS
 -2 5f0d1c... Sat 2026-12-06 03:00:01 UTC—Sun 2026-12-07 09:00:00 UTC
 -1 9a1b2c... Sun 2026-12-07 09:00:02 UTC—Mon 2026-12-08 03:00:00 UTC
  0 1c2d3e... Mon 2026-12-08 03:00:01 UTC—still running
###HOME
total 20
drwxr-xr-x  1 root root 4096 2024-11-02 03:11 .
drwxr-xr-x 22 root root 4096 2024-11-02 03:11 ..
drwxr-xr-x  3 ops  ops  4096 2025-03-14 10:22 deploy
drwxr-xr-x  2 dev  dev  4096 2025-08-09 12:00 dev
###AUTHEND
`

// 演练环境：刚建的机器，包少、无日志历史、只启动过一次、home 是空的。
const l3AuthFresh = `###NOW
1765238400
###MTIME
/etc/machine-id 1765200000
/etc/hostname 1765200000
/etc/os-release 1765200000
/etc/passwd 1765200000
###BOOT
420.55 300.10
###PKG
0
0
0
###LOGS
total 8
drwxr-xr-x  2 root root 4096 2026-12-08 09:00 .
drwxr-xr-x 22 root root 4096 2026-12-08 09:00 ..
###BOOTS
  0 1c2d3e... Mon 2026-12-08 09:00:01 UTC—still running
###HOME
total 0
drwxr-xr-x  2 root root 4096 2026-12-08 09:00 .
drwxr-xr-x 22 root root 4096 2026-12-08 09:00 ..
###AUTHEND
`

func TestParseAndScoreL3Auth(t *testing.T) {
	real := ParseL3Auth(L3Sections(l3AuthReal))
	if real.PkgCount < 500 {
		t.Fatalf("包数解析错: %d", real.PkgCount)
	}
	if real.BootRecords != 3 {
		t.Fatalf("启动记录解析错: %d", real.BootRecords)
	}
	if real.OldestLogDays < 30 {
		t.Fatalf("日志跨度解析错: %d", real.OldestLogDays)
	}
	scoreReal, ev := ScoreL3Authenticity(real)
	if scoreReal < 0.6 {
		t.Fatalf("真实主机真实性过低: %.2f (%v)", scoreReal, ev)
	}

	fresh := ParseL3Auth(L3Sections(l3AuthFresh))
	scoreFresh, ev2 := ScoreL3Authenticity(fresh)
	if scoreFresh > 0.2 {
		t.Fatalf("新装环境真实性过高: %.2f (%v)", scoreFresh, ev2)
	}
	if !strings.Contains(L3AuthVerdict(scoreFresh, 0), "suspected") {
		t.Fatalf("新装环境应建议 suspected: %s", L3AuthVerdict(scoreFresh, 0))
	}
	if !strings.Contains(L3AuthVerdict(scoreReal, 0), "真实历史") {
		t.Fatalf("真实主机建议不符: %s", L3AuthVerdict(scoreReal, 0))
	}
}
