package report

import (
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

// 任务级报告（读节点 payload）也要带复现步骤。
func TestTaskReportIncludesReproduction(t *testing.T) {
	payload := `{
		"vulnclass":"SQL 注入","name":"登录注入","severity":"critical",
		"summary":"盲注","evidence":{"by":"worker","poc":"1' and 1=1--"},
		"reproduction":{
			"entry_point":"https://t/login",
			"prerequisites":["需要账号"],
			"steps":[
				{"request":"POST /login","response":"302 Found","proves":"绕过认证"},
				{"request":"GET /admin","proves":"进后台"}
			],
			"provenance":"测试机"
		}
	}`
	n := &db.Node{ID: 1, Kind: "finding", Payload: []byte(payload)}

	out := Markdown(Input{
		Title: "测试任务", Goal: "g", GeneratedAt: time.Now(),
		AssetCounts: map[string]int{},
		Findings:    []*db.Node{n},
	})

	for _, c := range []string{"复现步骤", "https://t/login", "需要账号", "绕过认证", "进后台", "测试机"} {
		if !strings.Contains(out, c) {
			t.Errorf("任务报告缺少 %q", c)
		}
	}
	// PoC 在复现步骤之前
	if strings.Index(out, "1' and 1=1--") > strings.Index(out, "复现步骤") {
		t.Error("复现步骤跑到 PoC 前面了")
	}
}

// 没有 reproduction 的节点不能凭空出现章节。
func TestTaskReportOmitsReproductionWhenAbsent(t *testing.T) {
	payload := `{"vulnclass":"XSS","name":"反射","severity":"high","summary":"s","evidence":{"poc":"x"}}`
	n := &db.Node{ID: 2, Kind: "finding", Payload: []byte(payload)}
	out := Markdown(Input{Title: "t", Goal: "g", GeneratedAt: time.Now(), AssetCounts: map[string]int{}, Findings: []*db.Node{n}})
	if strings.Contains(out, "复现步骤") {
		t.Error("没有复现时不该出现章节")
	}
}
