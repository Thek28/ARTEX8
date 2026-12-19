package report

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/db"
)

// 有复现步骤时，汇总报告和单漏洞报告都要带上，且顺序在证据之后。
func TestReportIncludesReproduction(t *testing.T) {
	repro := db.Reproduction{
		EntryPoint:    "https://demo.test/login",
		Prerequisites: []string{"需要普通账号", "关闭 2FA"},
		Steps: []db.ReproStep{
			{Request: "POST /login HTTP/1.1", Response: "HTTP/1.1 302 Found", Expected: "应返回 401", Proves: "绕过认证", TrafficIDs: []string{"tr-1001"}},
			{Request: "GET /dashboard HTTP/1.1", Proves: "进入后台"},
		},
		Provenance: "2026-10-28 于测试机",
	}
	raw, _ := json.Marshal(repro)

	f := &db.DBFinding{
		ID: 1, Name: "登录处 SQL 注入", VulnClass: "SQL 注入", Severity: "critical",
		Status: "confirmed", Summary: "登录接口未过滤单引号", Evidence: "payload sample",
		Reproduction: raw, CreatedAt: time.Now(),
	}

	now := time.Now()
	summary := FindingsMarkdown([]*db.DBFinding{f}, now)
	single := SingleFindingMarkdown(f, now)

	for name, out := range map[string]string{"汇总": summary, "单条": single} {
		checks := []string{
			"复现步骤", "https://demo.test/login", "需要普通账号", "关闭 2FA",
			"第 1 步", "第 2 步", "POST /login HTTP/1.1", "HTTP/1.1 302 Found",
			"应返回 401", "绕过认证", "tr-1001", "2026-10-28 于测试机",
		}
		for _, c := range checks {
			if !strings.Contains(out, c) {
				t.Errorf("%s报告缺少 %q", name, c)
			}
		}
		// 证据在复现步骤之前
		if strings.Index(out, "payload sample") > strings.Index(out, "复现步骤") {
			t.Errorf("%s报告里复现步骤跑到证据前面了", name)
		}
	}
}

// 没有 reproduction 时不能凭空出现"复现步骤"章节。
func TestReportOmitsReproductionWhenAbsent(t *testing.T) {
	f := &db.DBFinding{
		ID: 2, Name: "老漏洞", VulnClass: "XSS", Severity: "high",
		Status: "confirmed", Summary: "老数据", Evidence: "old evidence",
		CreatedAt: time.Now(),
	}
	now := time.Now()
	for name, out := range map[string]string{
		"汇总": FindingsMarkdown([]*db.DBFinding{f}, now),
		"单条": SingleFindingMarkdown(f, now),
	} {
		if strings.Contains(out, "复现步骤") {
			t.Errorf("%s报告不该出现复现步骤章节", name)
		}
	}
}
