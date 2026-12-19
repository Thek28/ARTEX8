package agent

import (
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/skill"
)

// 技能预查（skill pre-flight）：把「agent 看得见但想不起用」的技能，按当前意图/目标
// 主动推到它面前。
//
// 为什么需要：技能是通过 Skill 元工具暴露的——它们只出现在工具描述的 Available
// skills 清单里，模型得自己想起来去调。实测（任务 569）worker 在 28 次工具调用里
// 一次都没调 Skill，全程用 Bash/curl 手搓。红队那边靠 /redteam 命令和角色提示词的
// 指挥纪律强制驱动；ARTEX 没有对应物，于是技能「挂得上、用不起来」。
//
// 设计（与知识库预查 KBPreflightBlock 同构，刻意保持一致）：
//   - 只注入【技能名 + 一句话描述 + 用 Skill() 载入的指令】，不注入正文——
//     正文仍由原生 Skill 工具加载，计量（skill_usage）、MCP 解锁、compaction 后
//     重注入全部保留；注入正文等于绕过这些机制。
//   - 纯加法、可降级：技能目录读不到/无命中都只返回""，绝不阻断 run。
//   - 不改技能原文：红队技能包按其原生【角色:xxx】归属绑定，这里只做匹配与提示。

// SkillDirForPreflight is set by the server at startup (server.New → wireSkillPreflight)
// so the agent package can enumerate skill descriptions without importing the
// filesystem layout policy. Empty = pre-flight disabled (returns "").
var SkillDirForPreflight string

// VisibleSkillsForAgent, set by the server, reports the skill directory names a
// given agent may use (agent_skill_visibility). nil = no filter (all skills are
// candidates) — used when the DB isn't wired, e.g. in unit tests.
var VisibleSkillsForAgent func(agentKey string) []string

// skillCatalog caches the parsed skill metadata per directory. Skill files change
// rarely (upload/create/edit); a short-lived cache avoids re-reading 28 SKILL.md
// files on every intent while still picking up edits within a run.
type skillMeta struct {
	Name        string
	Description string
	Dir         string
	// Keywords are the weighted match tokens derived from name + description +
	// the 【角色:xxx】 tag, lowercased.
	Keywords []skillTerm
}

var (
	skillCatalogMu    sync.Mutex
	skillCatalogCache []skillMeta
	skillCatalogDir   string
)

// loadSkillCatalog parses every SKILL.md under dir (one level deep) into skillMeta.
// Cached per dir; call invalidateSkillCatalog() after upload/edit to force a reload.
func loadSkillCatalog(dir string) []skillMeta {
	if dir == "" {
		return nil
	}
	skillCatalogMu.Lock()
	defer skillCatalogMu.Unlock()
	if skillCatalogDir == dir && skillCatalogCache != nil {
		return skillCatalogCache
	}
	reg, err := skill.LoadDir(dir)
	if err != nil || reg == nil {
		return nil
	}
	out := make([]skillMeta, 0, len(reg.List()))
	for _, s := range reg.List() {
		desc := s.Description
		if desc == "" {
			desc = s.WhenToUse
		}
		out = append(out, skillMeta{
			Name:        s.Name,
			Description: desc,
			Dir:         s.Dir,
			Keywords:    skillKeywords(s.Name, desc),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	skillCatalogCache = out
	skillCatalogDir = dir
	return out
}

// InvalidateSkillCatalog drops the cache so the next pre-flight re-reads the disk.
// Called by the server after skill upload/create/edit/delete.
func InvalidateSkillCatalog() {
	skillCatalogMu.Lock()
	skillCatalogCache = nil
	skillCatalogDir = ""
	skillCatalogMu.Unlock()
}

// skillTerm is one match token with a weight. Weights: full name 4, name word 3,
// ASCII word from the description (tool/tech names like nuclei/nmap/redis) 2,
// role tag 2, CJK bigram from the description 1.
type skillTerm struct {
	text   string
	weight int
}

// cjkNoiseBigrams are bigrams so generic that matching them says nothing about
// the skill (they appear in any "……无关……" / "……可以……" boilerplate).
//
// 这是实测出来的：描述「写短剧剧本，与安全无关」里的二字组「无关」「全无」会被
// 意图「完全无关的内容」命中，把无关技能推给 agent。注意与知识库的停用词表不同——
// 那张表连「扫描」「检测」也停掉（它对长文档检索是对的），但这里「扫描」正是技能
// 的核心区分词，绝不能停，所以只能另立一张更窄的表。
var cjkNoiseBigrams = map[string]bool{
	"无关": true, "全无": true, "可以": true, "不能": true, "需要": true,
	"使用": true, "通过": true, "进行": true, "这个": true, "那个": true,
	"一个": true, "我们": true, "可能": true, "是否": true, "如何": true,
	"怎么": true, "什么": true, "哪些": true, "以及": true, "并且": true,
	"但是": true, "因为": true, "所以": true, "如果": true, "然后": true,
	"支持": true, "包括": true, "适合": true, "用于": true, "适用": true,
}

// skillKeywords derives weighted match tokens from a skill name + description.
//
// 中文必须走 bigram：技能描述是「主动端口与服务扫描」这样的长串，而意图里写的是
// 「端口扫描」——整串永远比不上，拆成二字组（端口/口扫/扫描）才能对上。ASCII 词
// （nuclei/nmap/redis 这些工具与协议名）整词匹配即可，且权重更高。
func skillKeywords(name, desc string) []skillTerm {
	var terms []skillTerm
	seen := map[string]bool{}
	add := func(s string, w int) {
		s = strings.ToLower(strings.TrimSpace(s))
		if len([]rune(s)) < 2 || seen[s] {
			return
		}
		seen[s] = true
		terms = append(terms, skillTerm{s, w})
	}
	name = strings.ToLower(name)
	add(name, 4)
	for _, p := range strings.FieldsFunc(name, func(r rune) bool {
		return r == '-' || r == '_' || r == ' '
	}) {
		if len(p) >= 3 {
			add(p, 3)
		}
	}
	// 角色标签：描述里的【角色:recon】→ recon
	if i := strings.Index(desc, "【角色:"); i >= 0 {
		if j := strings.Index(desc[i:], "】"); j > 0 {
			add(desc[i+len("【角色:"):i+j], 2)
		}
	}
	for _, tok := range tokenizeDesc(desc) {
		if isASCIIWord(tok) {
			if len(tok) >= 3 {
				add(tok, 2)
			}
		} else {
			for _, bg := range cjkBigrams(tok) {
				if cjkNoiseBigrams[bg] {
					continue // 通用二字组不参与匹配（见 cjkNoiseBigrams 注释）
				}
				add(bg, 1)
			}
		}
	}
	return terms
}

// tokenizeDesc splits a description into ASCII words and CJK runs. A run is a
// maximal sequence of CJK chars; ASCII keeps [a-zA-Z0-9._+-] together.
func tokenizeDesc(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, string(cur))
			cur = nil
		}
	}
	for _, r := range s {
		if isCJK(r) || isASCIIChar(r) {
			cur = append(cur, r)
			continue
		}
		flush()
	}
	flush()
	// ASCII 串再按分隔符拆（nmap/masscan → nmap, masscan）
	var split []string
	for _, tok := range out {
		if isASCIIWord(tok) {
			parts := strings.FieldsFunc(tok, func(r rune) bool {
				return r == '-' || r == '_' || r == '.' || r == '+'
			})
			if len(parts) > 1 {
				for _, p := range parts {
					if len(p) >= 3 {
						split = append(split, strings.ToLower(p))
					}
				}
				continue
			}
		}
		split = append(split, tok)
	}
	return split
}

func isASCIIChar(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		r == '-' || r == '_' || r == '.' || r == '+'
}

func isASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !isASCIIChar(r) {
			return false
		}
	}
	return true
}

func isCJK(r rune) bool {
	return r >= 0x4E00 && r <= 0x9FFF || r >= 0x3400 && r <= 0x4DBF
}

// cjkBigrams returns overlapping 2-rune slices of a CJK run (端口扫描 → 端口/口扫/扫描).
func cjkBigrams(s string) []string {
	r := []rune(s)
	if len(r) < 2 {
		return nil
	}
	out := make([]string, 0, len(r)-1)
	for i := 0; i+1 < len(r); i++ {
		out = append(out, string(r[i:i+2]))
	}
	return out
}

// skillPreflight matches the run's context text against the agent's visible
// skills and renders a compact block telling it to load the matches with Skill().
// Returns "" when disabled or nothing matches — never breaks a run.
//
// agentKey scopes the candidates to that agent's visible skills (nil filter =
// all). limit caps how many skills are advertised (default 3).
func skillPreflight(agentKey string, limit int, queries ...string) string {
	dir := SkillDirForPreflight
	if dir == "" {
		return ""
	}
	q := strings.ToLower(strings.Join(queries, " "))
	if strings.TrimSpace(q) == "" {
		return ""
	}
	if limit <= 0 {
		limit = 3
	}

	catalog := loadSkillCatalog(dir)
	if len(catalog) == 0 {
		return ""
	}
	// worker.intranet 只是 worker 的提示词变体：运行时工具解析固定用 key "worker"
	// （agent/worker.go 的 AugmentTools(ctx, "worker", base)），技能可见性同理。
	// 不做这个归一，内网任务会拿到一张空技能表，等于内网作业全程看不到技能。
	if base, ok := strings.CutSuffix(agentKey, ".intranet"); ok {
		agentKey = base
	}
	// 该 agent 可见的技能集合（nil = 不筛）
	allowed := map[string]bool{}
	filtered := VisibleSkillsForAgent != nil
	if filtered {
		for _, n := range VisibleSkillsForAgent(agentKey) {
			allowed[n] = true
		}
		if len(allowed) == 0 {
			return "" // 该 agent 没有任何可见技能
		}
	}

	type scored struct {
		m     skillMeta
		score int
	}
	var hits []scored
	for _, m := range catalog {
		// 技能按目录名绑定（agent_skill_visibility 存的是目录名/技能名）
		if filtered && !allowed[m.Name] && !allowed[filepath.Base(m.Dir)] {
			continue
		}
		score := 0
		for _, k := range m.Keywords {
			if strings.Contains(q, k.text) {
				score += k.weight
			}
		}
		// 阈值：至少一个「像样」的命中（名称/工具词/角色词），
		// 或两个中文二字组——单个二字组太容易误命中（"扫描"能命中一切扫描类技能）。
		if score >= 2 {
			hits = append(hits, scored{m, score})
		}
	}
	if len(hits) == 0 {
		return ""
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].m.Name < hits[j].m.Name
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}

	var b strings.Builder
	b.WriteString("\n\n【技能预查（命中即用 · 别自己手搓）】本次上下文匹配到以下技能：")
	for _, h := range hits {
		b.WriteString("\n  ▸ " + h.m.Name + " —— " + truncateForPrompt(h.m.Description, 120))
	}
	b.WriteString("\n用 Skill(\"<技能名>\") 载入正文后照它执行（红队技能包的可用性判定/工具路径以其正文为准）；" +
		"技能里点名本机没有的工具时，按其自带的降级口径走，或如实说明需在 Linux 跳板机执行。")
	return b.String()
}

// SkillPreflightForWorker / Planner are thin wrappers matching the KB hook's
// call shape, so the injection sites read the same.
func SkillPreflightForWorker(intentText string, hints ...string) string {
	return skillPreflight("worker", 3, append([]string{intentText}, hints...)...)
}

func SkillPreflightForPlanner(goal string) string {
	return skillPreflight("planner", 3, goal)
}
