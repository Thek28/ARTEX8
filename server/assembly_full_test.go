package server

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/agent"
	actool "github.com/Autumn-27/norma/tool"
)

// TestAllAgentsAssembleTools 在隔离库里把每个 agent 的工具集完整装配一遍。
//
// 目的：验证「工具和 agent 在真实装配路径上都正常」——不是只看 DB 里有没有行，
// 而是真的走 agent.AugmentTools（生产用的同一条链路：DB 绑定过滤 → 描述/schema
// 覆盖 → finding guidance 注入 → MCP/技能 deferred 块），然后检查：
//
//  1. 每个 agent 都能装配成功，不 panic、不返回 nil 工具
//  2. 每个 agent 至少有 1 个工具（否则这个角色什么都干不了）
//  3. 每个工具的名字非空、InputSchema 是合法 JSON object
//  4. 有 report_finding 的 agent 必须拿到 reproduction 引导
//
// 不验证的：需要外部依赖的工具（vps_exec 要 VPS、MCP 要服务端、技能要文件），
// 它们能否真正执行取决于环境，那是运行时的事，不是装配的事。
func TestAllAgentsAssembleTools(t *testing.T) {
	s, _, _ := trafficEvidenceServer(t)
	pg := s.m.pg
	ctx := context.Background()

	agents, err := pg.ListAgents()
	if err != nil {
		t.Fatalf("ListAgents: %v", err)
	}
	if len(agents) == 0 {
		t.Fatal("库里一个 agent 都没有")
	}

	sort.Slice(agents, func(i, j int) bool { return agents[i].Key < agents[j].Key })

	type row struct {
		key   string
		tools int
		names []string
	}
	var report []row
	var failures []string
	skipped := 0

	for _, a := range agents {
		// worker.intranet 是 worker 的提示词变体，不是独立 agent：
		// 运行时工具解析固定用 key "worker"（见 agent/worker.go），
		// 所以拿它自己的 key 去装配必然得到 0 个工具 —— 这是设计，不是缺陷。
		if a.Key == "worker.intranet" {
			t.Logf("%-18s 跳过（worker 的提示词变体，工具走 worker 的装配）", a.Key)
			skipped++
			continue
		}
		// 用子测试隔离：一个 agent 装配失败不影响其它 agent 的检查结果。
		tools, def, cleanup := agent.AugmentTools(ctx, a.Key, nil)
		if len(tools) == 0 {
			failures = append(failures, a.Key+": 装配出 0 个工具（这个角色没法干活）")
			cleanup()
		}
		var names []string
		hasReportFinding := false
		for _, tl := range tools {
			name := tl.Name()
			if strings.TrimSpace(name) == "" {
				failures = append(failures, a.Key+": 有一个工具名字为空")
			}
			names = append(names, name)
			if name == "report_finding" {
				hasReportFinding = true
			}
			checkToolSchema(t, a.Key, tl, &failures)
		}
		sort.Strings(names)
		// 有 report_finding 的角色必须能看到结构化复现的引导，否则 reproduction
		// 永远填不出来（这正是 0.3.29 修的那个 bug）。
		if hasReportFinding {
			if !strings.Contains(def.FindingGuidance, "reproduction") {
				failures = append(failures, a.Key+": 有 report_finding 但 guidance 里没有 reproduction")
			}
			if !strings.Contains(def.FindingGuidance, "漏洞复现步骤") {
				failures = append(failures, a.Key+": guidance 里没有「漏洞复现步骤」段落")
			}
		}
		report = append(report, row{key: a.Key, tools: len(tools), names: names})
		cleanup()
	}
	// 打印每个 agent 的装配结果，测试日志里能直接看到全貌。
	for _, r := range report {
		t.Logf("%-18s %3d 个工具", r.key, r.tools)
	}
	if len(failures) > 0 {
		t.Fatalf("装配失败 %d 处:\n  %s", len(failures), strings.Join(failures, "\n  "))
	}
	// 覆盖度自检：确认真的跑满了所有 agent（跳过的提示词变体也算"处理过"），
	// 而不是半路 return 掉了一半。
	if len(report)+skipped != len(agents) {
		t.Fatalf("只处理了 %d/%d 个 agent（装配 %d + 跳过 %d）", len(report)+skipped, len(agents), len(report), skipped)
	}
}

// checkToolSchema 校验一个工具的 schema 是合法 JSON object。
//
// 接受「没有 properties」的空 schema（如 goal_met 这类纯动作工具），
// 但必须是 JSON object 且能解析 —— 解析不了的 schema 会让模型无法调用。
func checkToolSchema(t *testing.T, agentKey string, tl actool.CoreTool, failures *[]string) {
	t.Helper()
	raw, err := json.Marshal(tl.InputSchema())
	if err != nil {
		*failures = append(*failures, agentKey+"/"+tl.Name()+": schema 无法序列化: "+err.Error())
		return
	}
	if len(raw) == 0 || string(raw) == "null" {
		*failures = append(*failures, agentKey+"/"+tl.Name()+": schema 为空")
		return
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		*failures = append(*failures, agentKey+"/"+tl.Name()+": schema 不是 JSON object: "+err.Error())
		return
	}
	// type 必须是 object（工具入参只能是对象）
	if ty, ok := obj["type"].(string); ok && ty != "" && ty != "object" {
		*failures = append(*failures, agentKey+"/"+tl.Name()+": schema.type="+ty+"，应为 object")
	}
}
