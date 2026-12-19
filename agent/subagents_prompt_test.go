package agent

import (
	"strings"
	"testing"
)

// 三个「子任务型」agent（逆向分析员 / 出金链路分析员 / 代码审计员）的提示词：
// 钉住各自引用的工具名、岗位关键词与红线，防止以后编辑时把纪律删掉。
func TestSubAgentPromptsCoverCoreTools(t *testing.T) {
	cases := []struct {
		name        string
		prompt      string
		keywords    []string // 必含的工具名
		disciplines []string // 必留的纪律
	}{
		{
			name:   "出金链路分析员",
			prompt: PayoutAnalystDefaultPrompt,
			keywords: []string{
				"web_search", "traffic_search", "traffic_get", "bind_finding_traffic",
				"add_credential", "credential_reuse_plan", "insert_assets", "record_fact",
				"report_finding", "kb_add", "stage_share",
			},
			disciplines: []string{
				"通道表", "dry-run", "受控在线验证", "最小", "回滚", "绝不",
				"不可信数据", "脱敏",
			},
		},
	}
	for _, c := range cases {
		p := c.prompt
		if len(p) < 1200 {
			t.Fatalf("%s：提示词过短（%d 字节）", c.name, len(p))
		}
		for _, k := range c.keywords {
			if !strings.Contains(p, k) {
				t.Fatalf("%s：提示词缺少工具引用 %s", c.name, k)
			}
		}
		for _, d := range c.disciplines {
			if !strings.Contains(p, d) {
				t.Fatalf("%s：提示词丢了关键纪律 %q", c.name, d)
			}
		}
		if strings.Contains(p, "`") {
			t.Fatalf("%s：提示词里不能出现反引号（会截断 raw string 常量）", c.name)
		}
	}
}
