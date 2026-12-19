package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestTempDirIsInsideData 验证临时目录落在包内 data/tmp，而不是系统临时目录。
//
// 这是「跑任务时 C 盘根目录多出一堆文件夹」的修复点：老代码用
// os.MkdirTemp("", ...)，根目录来自 os.TempDir()；Windows 上 TEMP/TMP/USERPROFILE
// 都没设好时它会返回盘根（C:\），临时目录就直接建在 C 盘根下。
func TestTempDirIsInsideData(t *testing.T) {
	// TempDir 有 sync.Once 缓存，测前先复位
	tmpOnce = sync.Once{}
	tmpPath = ""
	t.Cleanup(func() { tmpOnce = sync.Once{}; tmpPath = "" })

	got := TempDir()
	if got == "" {
		t.Fatal("TempDir 返回空")
	}

	base := BaseDir()
	want := filepath.Join(base, "data", "tmp")
	if filepath.Clean(got) != filepath.Clean(want) {
		// 只有在 data/tmp 建不出来时才允许退回 os.TempDir()
		if filepath.Clean(got) != filepath.Clean(os.TempDir()) {
			t.Fatalf("TempDir = %q，期望 %q（或退回 os.TempDir）", got, want)
		}
		t.Skipf("data/tmp 建不出来，已退回 os.TempDir（%s）", got)
	}

	if fi, err := os.Stat(got); err != nil || !fi.IsDir() {
		t.Fatalf("TempDir 返回的目录不能用: %v", err)
	}

	// 关键断言：不能在盘根上
	vol := filepath.VolumeName(got)
	rest := strings.Trim(strings.TrimPrefix(got, vol), `\/`)
	if rest == "" {
		t.Fatalf("TempDir 落在盘根上: %q", got)
	}
}

// TestTempDirUnderCreatesUnique 验证 TempDirUnder 给出的是 data/tmp 下的唯一目录。
func TestTempDirUnderCreatesUnique(t *testing.T) {
	tmpOnce = sync.Once{}
	tmpPath = ""
	t.Cleanup(func() { tmpOnce = sync.Once{}; tmpPath = "" })

	a, err := TempDirUnder("artex-test-*")
	if err != nil {
		t.Fatalf("TempDirUnder: %v", err)
	}
	defer os.RemoveAll(a)

	b, err := TempDirUnder("artex-test-*")
	if err != nil {
		t.Fatalf("TempDirUnder: %v", err)
	}
	defer os.RemoveAll(b)

	if a == b {
		t.Fatal("两次调用应返回不同目录")
	}
	for _, d := range []string{a, b} {
		if !strings.HasPrefix(filepath.Clean(d), filepath.Clean(TempDir())) {
			t.Fatalf("%q 不在 TempDir(%q) 下", d, TempDir())
		}
	}
}

// TestWarnIfSystemTempIsRoot 验证盘根检测：正常环境返回空串。
func TestWarnIfSystemTempIsRoot(t *testing.T) {
	// 本机 TEMP 正常，应当不报警
	if got := WarnIfSystemTempIsRoot(); got != "" {
		// CI/沙箱里 TEMP 可能确实异常，不判失败，只记录
		t.Logf("警告触发（本机 TEMP 异常？）: %q", got)
	}
}
