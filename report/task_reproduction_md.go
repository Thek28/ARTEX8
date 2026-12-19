package report

import (
	"fmt"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// reproductionSection 渲染任务级报告里的复现步骤。
//
// 与 finding_reproduction_md.go 的区别：那个读 DBFinding.Reproduction
// （raw JSON，findings 表），这个读已解析好的 db.Reproduction（节点 payload）。
// 两处都调用同一段正文生成，避免格式漂移。
func reproductionSection(rep db.Reproduction) string {
	if len(rep.Steps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("**复现步骤：**\n\n")
	if ep := strings.TrimSpace(rep.EntryPoint); ep != "" {
		fmt.Fprintf(&b, "**入口**：`%s`\n\n", ep)
	}
	if len(rep.Prerequisites) > 0 {
		b.WriteString("**前置条件**：\n\n")
		for _, p := range rep.Prerequisites {
			fmt.Fprintf(&b, "- %s\n", p)
		}
		b.WriteString("\n")
	}
	for i, step := range rep.Steps {
		fmt.Fprintf(&b, "%d. ", i+1)
		if req := strings.TrimSpace(step.Request); req != "" {
			fmt.Fprintf(&b, "`%s`", strings.ReplaceAll(req, "\n", " "))
		}
		if proves := strings.TrimSpace(step.Proves); proves != "" {
			fmt.Fprintf(&b, " —— %s", proves)
		}
		b.WriteString("\n")
		if resp := strings.TrimSpace(step.Response); resp != "" {
			fmt.Fprintf(&b, "\n   ```http\n   %s\n   ```\n", strings.ReplaceAll(resp, "\n", "\n   "))
		}
	}
	b.WriteString("\n")
	if prov := strings.TrimSpace(rep.Provenance); prov != "" {
		fmt.Fprintf(&b, "**证据来源**：%s\n\n", prov)
	}
	return b.String()
}
