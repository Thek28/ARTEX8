package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeSkill drops a minimal SKILL.md into dir/<name>/ so the pre-flight catalog
// can parse it (mirrors the agentskills.io layout the real skills use).
func writeSkill(t *testing.T, dir, name, desc string) {
	t.Helper()
	d := filepath.Join(dir, name)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n# " + name + "\n正文占位\n"
	if err := os.WriteFile(filepath.Join(d, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// setupPreflight points the pre-flight at a temp skill dir with a small catalog
// and restores the previous global wiring afterwards.
func setupPreflight(t *testing.T, visible []string) string {
	t.Helper()
	dir := t.TempDir()
	writeSkill(t, dir, "nuclei-scan", "nuclei 模板化漏洞扫描：CVE/暴露面/配置缺陷批量检测【角色:vuln-scan】")
	writeSkill(t, dir, "web-fingerprint", "Web 服务指纹识别：框架、中间件、CMS 识别【角色:recon】")
	writeSkill(t, dir, "credential-attack", "凭据攻击：在线弱口令爆破与离线哈希破解【角色:exploit】")
	writeSkill(t, dir, "short-drama-write", "写短剧剧本，与安全无关")

	prevDir, prevVis := SkillDirForPreflight, VisibleSkillsForAgent
	SkillDirForPreflight = dir
	if visible == nil {
		VisibleSkillsForAgent = nil
	} else {
		VisibleSkillsForAgent = func(string) []string { return visible }
	}
	t.Cleanup(func() {
		SkillDirForPreflight, VisibleSkillsForAgent = prevDir, prevVis
		InvalidateSkillCatalog()
	})
	InvalidateSkillCatalog()
	return dir
}

// TestSkillPreflightMatchesAndInstructs: 匹配到技能时会给出技能名 + 用 Skill() 载入的指令。
func TestSkillPreflightMatchesAndInstructs(t *testing.T) {
	setupPreflight(t, nil)

	got := SkillPreflightForWorker("对目标做 nuclei 模板化漏洞扫描")
	if !strings.Contains(got, "【技能预查") {
		t.Fatalf("应给出技能预查块，得到 %q", got)
	}
	if !strings.Contains(got, "nuclei-scan") {
		t.Fatalf("应命中 nuclei-scan，得到 %q", got)
	}
	// 关键契约：告诉模型用 Skill() 载入，而不是把正文塞进来
	if !strings.Contains(got, `Skill("`) {
		t.Fatalf("必须指示用 Skill() 载入正文，得到 %q", got)
	}
	// 不应把正文内容注入（正文由 Skill 工具加载，注入会绕过计量/MCP解锁/压缩重注入）
	if strings.Contains(got, "正文占位") {
		t.Fatalf("不得注入技能正文，得到 %q", got)
	}
	// 无关技能不得出现
	if strings.Contains(got, "short-drama-write") {
		t.Fatalf("无关技能不该被推出来，得到 %q", got)
	}
}

// TestSkillPreflightScopesToVisibleSkills: 只推该 agent 可见的技能（可见性口径与
// Skill 工具一致，否则会推一个它根本调不了的技能）。
func TestSkillPreflightScopesToVisibleSkills(t *testing.T) {
	// worker 只能看到 web-fingerprint：即便意图提到 nuclei 也不能推
	setupPreflight(t, []string{"web-fingerprint"})

	got := SkillPreflightForWorker("做 nuclei 模板化扫描并识别 Web 指纹")
	if strings.Contains(got, "nuclei-scan") {
		t.Fatalf("不可见的 nuclei-scan 不该被推出，得到 %q", got)
	}
	if !strings.Contains(got, "web-fingerprint") {
		t.Fatalf("可见的 web-fingerprint 应被推出，得到 %q", got)
	}
}

// TestSkillPreflightDegrades: 未配置目录 / 空查询 / 无命中 / 无可见技能都返回空串，
// 绝不阻断 run（与知识库预查同一契约）。
func TestSkillPreflightDegrades(t *testing.T) {
	dir := setupPreflight(t, nil)

	if got := SkillPreflightForWorker("   "); got != "" {
		t.Fatalf("空查询应返回空串，得到 %q", got)
	}
	if got := SkillPreflightForWorker("完全无关的内容 zzzz"); got != "" {
		t.Fatalf("无命中应返回空串，得到 %q", got)
	}
	// 未配置技能目录
	prev := SkillDirForPreflight
	SkillDirForPreflight = ""
	if got := SkillPreflightForWorker("nuclei 扫描"); got != "" {
		t.Fatalf("未配置技能目录应返回空串，得到 %q", got)
	}
	SkillDirForPreflight = prev
	_ = dir

	// 该 agent 无任何可见技能
	prevVis := VisibleSkillsForAgent
	VisibleSkillsForAgent = func(string) []string { return nil }
	if got := SkillPreflightForWorker("nuclei 扫描"); got != "" {
		t.Fatalf("无可见技能应返回空串，得到 %q", got)
	}
	VisibleSkillsForAgent = prevVis
}

// TestSkillPreflightPlannerVariant covers the planner call shape.
func TestSkillPreflightPlannerVariant(t *testing.T) {
	setupPreflight(t, nil)
	got := SkillPreflightForPlanner("识别目标 Web 框架与中间件指纹")
	if !strings.Contains(got, "web-fingerprint") {
		t.Fatalf("planner 变体应命中 web-fingerprint，得到 %q", got)
	}
}

// TestSkillPreflightLimitsMatches: 命中过多时按上限截断（默认 3）。
func TestSkillPreflightLimitsMatches(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"scan-a", "scan-b", "scan-c", "scan-d", "scan-e"} {
		writeSkill(t, dir, n, "scan 扫描类技能")
	}
	prevDir, prevVis := SkillDirForPreflight, VisibleSkillsForAgent
	SkillDirForPreflight, VisibleSkillsForAgent = dir, nil
	t.Cleanup(func() {
		SkillDirForPreflight, VisibleSkillsForAgent = prevDir, prevVis
		InvalidateSkillCatalog()
	})
	InvalidateSkillCatalog()

	got := SkillPreflightForWorker("scan 扫描")
	if n := strings.Count(got, "▸ "); n != 3 {
		t.Fatalf("默认上限 3，得到 %d 条：%q", n, got)
	}
}

// TestSkillKeywordsIncludeRoleTag: 红队技能的【角色:xxx】标签要参与匹配。
func TestSkillKeywordsIncludeRoleTag(t *testing.T) {
	kw := skillKeywords("some-skill", "做某事【角色:exploit】")
	found := false
	for _, k := range kw {
		if k.text == "exploit" {
			found = true
		}
	}
	if !found {
		t.Fatalf("角色标签应进入关键词，得到 %v", kw)
	}
}

// TestSkillKeywordsChineseBigrams: 中文描述要拆成二字组，否则「端口扫描」这类
// 意图永远比不上「主动端口与服务扫描」整串。
func TestSkillKeywordsChineseBigrams(t *testing.T) {
	kw := skillKeywords("active-scan", "主动端口与服务扫描（nmap/masscan）")
	want := map[string]bool{"端口": false, "扫描": false, "nmap": false, "masscan": false}
	for _, k := range kw {
		if _, ok := want[k.text]; ok {
			want[k.text] = true
		}
	}
	for w, got := range want {
		if !got {
			t.Fatalf("关键词里缺 %q，得到 %v", w, kw)
		}
	}
}
