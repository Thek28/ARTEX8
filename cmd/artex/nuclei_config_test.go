package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ensureNucleiConfig 是「装完就能用」的关键一环：买家的包里带着 14035 个
// 模板，但 nuclei 默认去 ~/.config 找，不写这一份就等于白带。
func TestEnsureNucleiConfig(t *testing.T) {
	base := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows

	// ① 包里没有模板 → missing，且不写任何文件
	st, _ := ensureNucleiConfig(base)
	if st != "missing" {
		t.Fatalf("无模板时应为 missing，实际 %q", st)
	}
	cfg, _ := os.UserHomeDir()
	cfgPath := filepath.Join(cfg, filepath.FromSlash(nucleiConfigRel))
	if _, err := os.Stat(cfgPath); err == nil {
		t.Fatal("没有模板时不该写 config")
	}

	// ② 有模板但没配 → fixed，文件写出来且指向模板目录
	tpl := filepath.Join(base, "nuclei-templates")
	if err := os.MkdirAll(filepath.Join(tpl, "http", "cves"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, detail := ensureNucleiConfig(base)
	if st != "fixed" {
		t.Fatalf("首次应 fixed，实际 %q (%s)", st, detail)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("config 没写出来: %v", err)
	}
	if !strings.Contains(string(raw), "nuclei-templates") {
		t.Fatalf("config 里没有模板路径:\n%s", raw)
	}
	if !strings.Contains(string(raw), "disable-update-check: true") {
		t.Error("应关掉联网更新检查（离线环境会卡）")
	}

	// ③ 再跑一次 → ok（幂等，不重复写）
	st, _ = ensureNucleiConfig(base)
	if st != "ok" {
		t.Fatalf("第二次应 ok，实际 %q", st)
	}

	// ④ 用户自己改成别的模板库 → 不覆盖，留 .bak
	userCfg := "templates:\n  - /my/own/templates\n"
	if err := os.WriteFile(cfgPath, []byte(userCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	st, _ = ensureNucleiConfig(base)
	if st != "fixed" {
		t.Fatalf("用户配了别的库时应 rewritten，实际 %q", st)
	}
	if _, err := os.Stat(cfgPath + ".bak"); err != nil {
		t.Error("覆盖前应备份成 .bak")
	}
	bak, _ := os.ReadFile(cfgPath + ".bak")
	if !strings.Contains(string(bak), "/my/own/templates") {
		t.Error("备份里应保留用户原来的配置")
	}
}

// configPointsAt 的路径比较要能吃 Windows 反斜杠和大小写差异。
func TestConfigPointsAt(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"templates:\n  - /opt/artex/nuclei-templates\n", "/opt/artex/nuclei-templates", true},
		{"templates:\n  - /OPT/ARTEX/Nuclei-Templates\n", "/opt/artex/nuclei-templates", true},
		{"templates:\n  - \"D:\\\\artex\\\\nuclei-templates\"\n", "D:/artex/nuclei-templates", true},
		{"templates:\n  - /other/templates\n", "/opt/artex/nuclei-templates", false},
		{"", "/opt/artex/nuclei-templates", false},
	}
	for _, c := range cases {
		if got := configPointsAt(c.raw, c.want); got != c.ok {
			t.Errorf("configPointsAt(%q, %q) = %v, want %v", c.raw, c.want, got, c.ok)
		}
	}
}
