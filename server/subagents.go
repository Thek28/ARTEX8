package server

import (
	"log"
	"os"
	"path/filepath"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/db"
)

// 三个「子任务型」agent（操作者按另一平台的岗位描述要求新增）：
//
//	payout_analyst 出金链路分析员  出金链路还原 + 凭据定位 + dry-run 脚本 + 受控在线验证
//
// 与 exploit / cloud / avevasion 的区别：它们**不挂自动触发器** —— 岗位描述就是
// 「被主流程按需拉起」，在 ARTEX 里对应「对话里选中它投喂任务」（role=assistant），
// 需要事件触发时再在 系统 → Agent → 触发器 里加。所以种子只做四件事：
// 建 agent + 种提示词 + 绑工具 + 绑技能/ MCP 可见性。
//
// 幂等 + 不覆盖用户改动：每个 key 一个 flag 守卫，只跑一次；key 已被占用就整段跳过。

// subAgentSpec 三个 subagent 的共同装配参数。
type subAgentSpec struct {
	flag, key, name, desc, prompt string
	tools                         []string // tools 表的 key 绑定
	skills                        []string // 技能目录名（agent_skill_visibility）
	mcps                          []string // MCP server 名（按名解析成 id，环境无关）
	webSearch                     bool
}

// seedSubAgent 按 spec 建/绑一个 subagent；返回建好的 agent（已存在或建失败时返回 nil）。
func (s *Server) seedSubAgent(spec subAgentSpec) *db.Agent {
	if v, _, _ := s.m.pg.GetSetting(spec.flag); v == "true" {
		return nil
	}
	defer func() { _ = s.m.pg.SetSetting(spec.flag, "true") }() // 无论成败只尝试一次

	if exist, _ := s.m.pg.GetAgentByKey(spec.key); exist != nil {
		return nil // key 已被占用（用户手建过）——不覆盖
	}
	a, err := s.m.pg.CreateAgent(spec.key, spec.name, spec.desc)
	if err != nil {
		log.Printf("[%s] 创建 agent 失败: %v", spec.key, err)
		return nil
	}
	tmpl := spec.prompt
	if v, ok := deployPromptFor(spec.key); ok {
		tmpl = v
	}
	if err := s.m.pg.SeedPromptIfEmpty(a.ID, tmpl); err != nil {
		log.Printf("[%s] seed prompt 失败: %v", spec.key, err)
	}
	// 交互式 shell：这三个岗位都要在会话工作目录里跑命令（读样本 / grep 源码 / 跑 dry-run 脚本）。
	if err := s.m.pg.SetAgentInteractiveShell(spec.key, true); err != nil {
		log.Printf("[%s] 开交互式 shell 失败: %v", spec.key, err)
	}
	if spec.webSearch {
		if err := s.m.pg.SetAgentWebSearch(spec.key, true); err != nil {
			log.Printf("[%s] 开网络搜索失败: %v", spec.key, err)
		}
	}
	if err := s.m.pg.AddAgentToToolBinding(spec.key, spec.tools); err != nil {
		log.Printf("[%s] 绑定工具失败: %v", spec.key, err)
	}
	if len(spec.skills) > 0 {
		if err := s.m.pg.SetAgentSkillVisibility(a.ID, spec.skills); err != nil {
			log.Printf("[%s] 绑定技能失败: %v", spec.key, err)
		}
		// 部署侧缺技能只提示不阻断：技能目录是部署可裁剪的（用户可能只装了部分），
		// 少了就在界面上看不到这一项，不该因此让整个种子失败。
		if s.skillDir != "" {
			for _, sk := range spec.skills {
				if _, err := os.Stat(filepath.Join(s.skillDir, sk, "SKILL.md")); err != nil {
					log.Printf("[%s] 提示：技能 %q 不在本机技能目录，界面里不会出现（补进 %s 即可）",
						spec.key, sk, s.skillDir)
				}
			}
		}
	}
	if len(spec.mcps) > 0 {
		var ids []int64
		all, err := s.m.pg.ListMCP()
		if err != nil {
			log.Printf("[%s] 读 MCP 列表失败: %v", spec.key, err)
		} else {
			want := map[string]bool{}
			for _, n := range spec.mcps {
				want[n] = true
			}
			for _, m := range all {
				if want[m.Name] {
					ids = append(ids, m.ID)
				}
			}
			if len(ids) != len(spec.mcps) {
				log.Printf("[%s] 部分 MCP 不存在（已绑 %d/%d）：%v", spec.key, len(ids), len(spec.mcps), spec.mcps)
			}
		}
		if len(ids) > 0 {
			if err := s.m.pg.SetAgentVisibilityKind(a.ID, "mcp", ids); err != nil {
				log.Printf("[%s] 绑定 MCP 可见性失败: %v", spec.key, err)
			}
		}
	}
	log.Printf("[%s] 已预置「%s」agent（工具 %d / 技能 %d / MCP %d）",
		spec.key, spec.name, len(spec.tools), len(spec.skills), len(spec.mcps))
	return a
}

// 岗位共用的「查库 → 落库 → 知识库 → 产物」基础面：三个子任务 agent 都要查已有结论、
// 写事实、回填知识库、把产物交回主流程。
var subAgentSharedTools = []string{
	// 查库与态势（先查库，不重复劳动）
	"list_facts", "list_findings", "list_task_findings", "list_assets", "node_detail",
	"get_task_graph", "graph_overview",
	// 落库（没落库 = 没发生）
	"record_fact", "confirm_fact", "report_finding", "update_finding_report", "add_task_scope",
	// 知识库（动手前先查、有新发现回填）
	"kb_search", "kb_get", "kb_add",
	// 产物交回主流程
	"stage_share",
}

func withShared(extra ...string) []string {
	out := make([]string, 0, len(subAgentSharedTools)+len(extra))
	out = append(out, subAgentSharedTools...)
	return append(out, extra...)
}

// payoutAnalystAgentTools 出金链路分析员：资产入图 + 凭据 + 报文证据。
var payoutAnalystAgentTools = withShared(
	"insert_assets", "add_company_scope", "add_credential", "list_credentials", "credential_reuse_plan",
	"traffic_search", "traffic_get", "traffic_blob", "get_finding_traffic", "bind_finding_traffic",
	"list_task_worker_traces", "search_task_worker_traces",
)

func (s *Server) seedPayoutAnalystAgent() {
	s.seedSubAgent(subAgentSpec{
		flag: "payout_analyst_agent_seed_v1", key: "payout_analyst", name: "出金链路分析员",
		desc:   "出金链路还原 + 凭据定位 + dry-run 脚本 + 受控在线验证（必做报文 / 沙箱）；先做通道表（web search）。",
		prompt: agent.PayoutAnalystDefaultPrompt,
		tools:  payoutAnalystAgentTools,
		// api-recon：接口枚举与参数抽取；chains-web：支付站点的 web 漏洞面；
		// playwright-cli：写受控在线验证 / dry-run 的浏览器脚本。
		skills: []string{"api-recon", "chains-web", "playwright-cli"},
		// chrome-bridge：受控在线验证用真浏览器；fofa：通道域名与关联资产溯源。
		mcps:      []string{"chrome-bridge", "fofa"},
		webSearch: true, // 岗位描述明确要求 web search 做通道表
	})
}

// seedPayoutAnalystTrigger 给出金链路分析员挂一个 on_finding 触发器：发现内容命中
// 支付/出金关键词时才真正派发（过滤在 scheduler.fireFindings 里做），每任务一次。
// 幂等：已有任何触发器就不覆盖用户配置。
// seedKBCuratorAgent 预置「入库员」agent：把用户投喂的材料整理成 KB 条目并落库。
// 只在对话里手动点名运行（不挂触发器）——它不是流水线岗位，是给操作者用的录入助手。
func (s *Server) seedKBCuratorAgent() {
	s.seedSubAgent(subAgentSpec{
		flag: "kb_curator_agent_seed_v1", key: "kb_curator", name: "入库员",
		desc:   "把投喂的脚本/请求/复盘/CVE 说明整理成知识库条目：查重、归类、规范化字段、落库（manual 模式）。",
		prompt: agent.KBCuratorDefaultPrompt,
		tools:  []string{"kb_search", "kb_get", "kb_add"},
		// CVE/组件元信息核对需要联网；不绑技能，它不参与渗透。
		webSearch: true,
	})
}

func (s *Server) seedPayoutAnalystTrigger() {
	const flag = "payout_analyst_trigger_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	if a, _ := s.m.pg.GetAgentByKey(payoutAnalystAgentKey); a == nil {
		return // agent 被删了，不建孤立触发器
	}
	if trs, err := s.m.pg.ListTriggersFor(payoutAnalystAgentKey); err == nil && len(trs) > 0 {
		_ = s.m.pg.SetSetting(flag, "true")
		return
	}
	if _, err := s.m.pg.CreateTrigger(&db.AgentTrigger{
		AgentKey:       payoutAnalystAgentKey,
		Enabled:        true,
		OnFinding:      true,
		FindingMessage: payoutAnalystTriggerMessage,
	}); err != nil {
		log.Printf("[payout] 创建 on_finding 触发器失败: %v", err)
		return
	}
	// 同一时刻只跑一个会话，且按任务合并——不同任务的发现不能混进同一个会话。
	_ = s.m.pg.SetAgentTriggerBehavior(payoutAnalystAgentKey, "serial", "by_task", 5)
	_ = s.m.pg.SetSetting(flag, "true")
	log.Printf("[payout] 已挂 on_finding 触发器（资金方向才触发，每任务一次）")
}

const payoutAnalystTriggerMessage = "上面的发现指向资金/支付方向（收款、出金、充值、结算、代付、虚拟币等）。" +
	"先判断它是否真的构成出金链路：不属实就一句话说明并结束；属实就按岗位流程走——" +
	"做通道表（收款方式→结算方式）、定位商户号/签名密钥/私钥等凭据、产出 dry-run 脚本，" +
	"需要在线验证时用受控方式并留报文证据，结论与报告落库。"
