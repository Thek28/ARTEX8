package server

// 攻击路径计算：把「探索图」映射成「攻击图」，再找入口→RCE 的最优链。
//
// 为什么要这一层：
//   现有 exploration_nodes/edges 记的是「探索过程」（意图派生了什么事实、事实
//   来自哪个意图），而不是「攻击路径」（入口 → 漏洞 → 立足点 → 横向 → 新目标）。
//   两者语义不同，所以不改造原图，只在读取侧做一次映射，产出独立的攻击视图。
//
// 算法参照 StrikeAgent_AtkBrain-Flash（AGPL-3.0）的设计思路重写为 Go：
//   · 终点分 4 档优先级，高档有结果就不再往低档找（避免长弯路停在半途 foothold）
//   · 选路先比跳数、同跳数比成功概率（likelihood = 各边权重连乘）
//   · 排除「传输失败」类节点（timeout / connection refused 不算有效路径）
//   · 全简单路径枚举有 cutoff 与条数上限，防止组合爆炸

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"github.com/Autumn-27/artex/db"
)

// ---- 攻击图节点类型（对应它的 NodeType）----

const (
	AttackTarget     = "target"     // 入口 / 经横向发现的内网目标
	AttackInfo       = "info"       // 信息点（技术栈、路径、参数）
	AttackService    = "service"    // 开放服务 / 端口
	AttackDanger     = "danger"     // 危险点（可疑功能、攻击面）
	AttackVuln       = "vuln"       // 已确认漏洞
	AttackCredential = "credential" // 凭证 / 令牌
	AttackFoothold   = "foothold"   // 立足点（webshell / rce / 会话）
	AttackGoal       = "goal"       // 终点（shell / 目标达成）
)

// ---- 攻击关系 ----

const (
	RelLeadsTo     = "LEADS_TO"     // 线索指向
	RelExploits    = "EXPLOITS"     // 利用成功
	RelEscalatesTo = "ESCALATES_TO" // 提权
	RelPivotsTo    = "PIVOTS_TO"    // 横向到新目标
	RelContains    = "CONTAINS"     // 归属
)

// 内网可用作终点收口的漏洞类别（拿到即等于控制权）。
// 这份清单决定「哪些 finding 能当 RCE 终点」，宽了会误判、窄了会漏。
var closeableVulnClasses = map[string]bool{
	"rce":                true,
	"command-injection":  true,
	"command_injection":  true,
	"deserialization":    true,
	"deserialize":        true,
	"ssti":               true,
	"file-upload":        true,
	"file-upload-rce":    true,
	"file-write":         true,
	"arbitrary-file-write": true,
	"file-read":          true,
	"arbitrary-file-read": true,
	"lfi":                true,
	"sqli":               true,
	"sql-injection":      true,
	"unauth-rce":         true,
}

// 传输层故障特征：这类节点上的"路径"是假的（请求根本没到目标），
// 不排除的话最优路径会指向一个连不上的地址。
var transportStuckRe = regexp.MustCompile(`(?i)(timed?\s*out|timeout|connection\s+refused|unreachable|no\s+route\s+to\s+host|name\s+or\s+service\s+not\s+known|empty\s+reply)`)

// AttackNode 攻击图节点。
type AttackNode struct {
	ID         int64    `json:"id"`
	Kind       string   `json:"kind"`        // 原始 kind：fact / finding / goal
	AttackType string   `json:"attack_type"` // 映射后的攻击语义
	Label      string   `json:"label"`
	IsRCE      bool     `json:"is_rce"`
	Severity   string   `json:"severity"`
	VulnClass  string   `json:"vuln_class"`
	AssetIDs   []int64  `json:"asset_ids"`
	// CreatedAt 是节点产生的时间（unix 秒）。前端的时间回放按它切片，
	// 拖时间轴就能看到攻击图是怎么一步步长出来的。
	CreatedAt  int64    `json:"created_at"`
	// 以下是漏洞详情（点开抽屉时展示）。只对 finding 节点有值。
	// 数据来自 findings 表 —— 攻击图的节点本身只有短标签，完整报告在那边。
	Summary      string `json:"summary,omitempty"`
	Evidence     string `json:"evidence,omitempty"`
	Reproduction string `json:"reproduction,omitempty"`
	Status       string `json:"status,omitempty"`
	Score        int    `json:"score,omitempty"`
	UpdatedAt    int64  `json:"updated_at,omitempty"`
	Transport  bool     `json:"-"` // 传输失败节点，不参与选路
}

// AttackEdge 攻击图边。Weight 是"这一步成功"的概率（0.01~1.0）。
type AttackEdge struct {
	Src    int64   `json:"src"`
	Dst    int64   `json:"dst"`
	Rel    string  `json:"rel"`
	Weight float64 `json:"weight"`
	OnPath bool    `json:"on_path"`
}

// AttackGraph 一整张攻击图。
type AttackGraph struct {
	Nodes []AttackNode          `json:"nodes"`
	Edges []AttackEdge          `json:"edges"`
	byIdx map[int64]int         `json:"-"` // 节点 ID → Nodes 下标（不用指针：append 会搬迁底层数组）
	out   map[int64][]int       `json:"-"` // 邻接：节点 ID → 边索引
}

// AttackPathResult 一次路径计算的结果。
type AttackPathResult struct {
	Path             []int64 `json:"path"`              // 节点 ID 序列
	Hops             int     `json:"hops"`
	Likelihood       float64 `json:"likelihood"`        // 各边权重连乘
	TerminalPriority int     `json:"terminal_priority"` // 终点档位 0-4
	Found            bool    `json:"found"`
	Reason           string  `json:"reason,omitempty"`   // 未找到时的说明
}

// 选路参数（与它的取值一致，实测够用）。
const (
	pathCutoff     = 16   // 单条路径最多 16 跳
	maxPathEnumer = 4000 // 枚举上限，防组合爆炸
)

// BuildAttackGraph 从一次探索的节点与边构建攻击图。
func BuildAttackGraph(nodes []db.Node, edges []db.Edge) *AttackGraph {
	return BuildAttackGraphWithAssets(nodes, edges, nil)
}

// BuildAttackGraphWithAssets 同上，额外接受「finding 节点 ID → asset ID 列表」。
//
// 为什么需要它：探索节点 payload 里不带 asset_ids，而真正的攻击关联（某个端口上的
// 漏洞属于那台机器）记在 findings 表里。没有这层，只产出一个 finding 的轮次会让
// finding 成为孤岛 —— 实测大多数轮次都是这样。
func BuildAttackGraphWithAssets(nodes []db.Node, edges []db.Edge, assetsByNode map[int64][]int64) *AttackGraph {
	g := &AttackGraph{
		byIdx: make(map[int64]int, len(nodes)),
		out:   map[int64][]int{},
	}
	g.Nodes = make([]AttackNode, 0, len(nodes))
	for i := range nodes {
		an := mapToAttackNode(nodes[i])
		if len(an.AssetIDs) == 0 {
			if ids, ok := assetsByNode[an.ID]; ok && len(ids) > 0 {
				an.AssetIDs = ids
			}
		}
		g.byIdx[an.ID] = len(g.Nodes)
		g.Nodes = append(g.Nodes, an)
	}

	// 过程边大多形如 intent --yields--> fact：源是"意图"，它不属于攻击图。
	// 所以不能逐条边翻译，要先把"同一意图产出的东西"归到一组，再在组内按
	// 攻击推进方向连边 —— 一个意图同时产出了「开放端口」和「该端口上的漏洞」，
	// 这两个之间就该有一条线索（这是攻击图最主要的边来源）。
	// 以 intent 为中心聚合：同一轮探索产出的东西互相关联。
	//   yields        intent → fact/finding    （它产出了什么）
	//   derived_from  fact/finding → intent    （它来自哪一轮）
	// 两个方向都要收，否则只有"产出多个"的轮次才连得上边 —— 实测大多数轮次
	// 只产出一个 finding，只认 yields 的话 finding 会成孤岛。
	group := map[int64][]int64{}
	for _, e := range edges {
		src := g.node(e.From)
		dst := g.node(e.To)
		if src == nil || dst == nil {
			continue
		}
		switch e.Rel {
		case db.RelYields, db.RelProves:
			// 源是 intent（AttackType 为空）→ 收集它产出的节点
			if src.AttackType == "" && dst.AttackType != "" {
				group[e.From] = append(group[e.From], e.To)
			}
		case db.RelDerivedFrom:
			// 目标才是 intent，源是产出物
			if dst.AttackType == "" && src.AttackType != "" {
				group[e.To] = append(group[e.To], e.From)
			}
		}
	}
	for _, ids := range group {
		if len(ids) < 2 || len(ids) > 12 {
			continue // 单产出的意图没有"组内关系"；超大的组多半是摘要，跳过防爆炸
		}
		for i := 0; i < len(ids); i++ {
			for j := i + 1; j < len(ids); j++ {
				a, b := g.node(ids[i]), g.node(ids[j])
				if a == nil || b == nil || a.ID == b.ID {
					continue
				}
				// 攻击推进方向：弱 → 强
				switch {
				case attackRank(a.AttackType) < attackRank(b.AttackType):
					g.addEdge(a.ID, b.ID, RelLeadsTo, 0.7)
				case attackRank(b.AttackType) < attackRank(a.AttackType):
					g.addEdge(b.ID, a.ID, RelLeadsTo, 0.7)
				default:
					// 同档位（八成一堆 info）互相连没意义，只在 service↔info 之间连
					if (a.AttackType == AttackService && b.AttackType == AttackInfo) ||
						(a.AttackType == AttackInfo && b.AttackType == AttackService) {
						g.addEdge(a.ID, b.ID, RelLeadsTo, 0.5)
					}
				}
			}
		}
	}

	// 产出物之间的直连过程边（源也是产出物时）
	for _, e := range edges {
		src := g.node(e.From)
		dst := g.node(e.To)
		if src == nil || dst == nil || src.ID == dst.ID {
			continue
		}
		rel, w := deriveAttackRelation(*src, *dst, e.Rel)
		if rel == "" {
			continue
		}
		g.addEdge(src.ID, dst.ID, rel, w)
	}

	// 同资产关联：两个节点挂在同一个 asset 上 → 线索互通。
	// 这是把「端口测绘」和「该端口上的漏洞」串起来的主要线索。
	byAsset := map[int64][]int64{}
	for i := range g.Nodes {
		for _, aid := range g.Nodes[i].AssetIDs {
			byAsset[aid] = append(byAsset[aid], g.Nodes[i].ID)
		}
	}
	for _, ids := range byAsset {
		if len(ids) < 2 || len(ids) > 24 { // 超大资产簇跳过，避免边数爆炸
			continue
		}
		for i := 0; i < len(ids); i++ {
			for j := 0; j < len(ids); j++ {
				if i == j {
					continue
				}
				a := g.node(ids[i])
				b := g.node(ids[j])
				if a == nil || b == nil {
					continue
				}
				// 只做「有方向意义」的连接：线索/服务 → 漏洞/立足点
				if attackRank(a.AttackType) < attackRank(b.AttackType) {
					g.addEdge(a.ID, b.ID, RelLeadsTo, 0.6)
				}
			}
		}
	}
	return g
}

// node 按 ID 取节点（返回值拷贝，nil 表示不存在）。
func (g *AttackGraph) node(id int64) *AttackNode {
	if i, ok := g.byIdx[id]; ok && i < len(g.Nodes) {
		return &g.Nodes[i]
	}
	return nil
}

// addEdge 加边（同 src/dst 同 rel 去重，保留更高权重）。
func (g *AttackGraph) addEdge(src, dst int64, rel string, w float64) {
	if w <= 0 {
		w = 0.01
	}
	if w > 1 {
		w = 1
	}
	for i := range g.Edges {
		if g.Edges[i].Src == src && g.Edges[i].Dst == dst && g.Edges[i].Rel == rel {
			if w > g.Edges[i].Weight {
				g.Edges[i].Weight = w
			}
			return
		}
	}
	g.Edges = append(g.Edges, AttackEdge{Src: src, Dst: dst, Rel: rel, Weight: w})
	g.out[src] = append(g.out[src], len(g.Edges)-1)
}

// attackRank 给节点类型一个"攻击推进程度"排序，用于判断边的方向。
func attackRank(t string) int {
	switch t {
	case AttackTarget:
		return 0
	case AttackService, AttackInfo:
		return 1
	case AttackDanger:
		return 2
	case AttackVuln:
		return 3
	case AttackCredential:
		return 4
	case AttackFoothold:
		return 5
	case AttackGoal:
		return 6
	}
	return 0
}

// mapToAttackNode 把探索节点映射成攻击节点。
func mapToAttackNode(n db.Node) AttackNode {
	an := AttackNode{ID: n.ID, Kind: n.Kind, AttackType: AttackInfo}
	p := map[string]any{}
	if len(n.Payload) > 0 {
		_ = json.Unmarshal(n.Payload, &p)
	}

	switch n.Kind {
	case "finding":
		an.AttackType = AttackVuln
		an.Label = firstNonEmptyStr(str(p["name"]), str(p["summary"]), fmt.Sprintf("finding#%d", n.ID))
		an.Severity = strings.ToLower(str(p["severity"]))
		an.VulnClass = normalizeVulnClass(str(p["vulnclass"]))
		an.IsRCE = closeableVulnClasses[an.VulnClass]
		// 严重度纠偏：RCE 类被报成 low/medium 时抬到该类别的最低档
		an.Severity = FloorSeverity(an.VulnClass, an.Severity)
	case "goal":
		an.AttackType = AttackGoal
		an.Label = firstNonEmptyStr(str(p["goal"]), str(p["name"]), fmt.Sprintf("goal#%d", n.ID))
	case "fact":
		an.Label = firstNonEmptyStr(str(p["summary"]), str(p["subject"]), fmt.Sprintf("fact#%d", n.ID))
		an.AttackType = classifyFact(p)
	case "intent", "digest":
		// 意图/摘要不参与攻击图（它们描述"要做什么"，不是"发现了什么"）
		an.AttackType = ""
	}

	if !n.CreatedAt.IsZero() {
		an.CreatedAt = n.CreatedAt.Unix()
	}
	an.Transport = transportStuckRe.MatchString(an.Label + " " + str(p["description"]) + " " + str(p["detail"]))
	if ids := int64Slice(p["asset_ids"]); len(ids) > 0 {
		an.AssetIDs = ids
	}
	return an
}

// classifyFact 判断一条事实属于"目标""服务""信息"还是"危险点"。
// 判据只看文本特征——探索节点的 payload 结构不统一，字段名各异。
func classifyFact(p map[string]any) string {
	blob := strings.ToLower(str(p["summary"]) + " " + str(p["subject"]) + " " +
		str(p["description"]) + " " + str(p["type"]) + " " + str(p["category"]))

	// 任务起点 / 目标描述先判 —— 这类文本里几乎必然含 URL 或端口字样，
	// 若不先拦住会被误判成 service（实测「任务起点：目标 https://...」就成了服务）。
	for _, kw := range []string{"任务起点", "起点：", "目标：", "目标 ", "task start", "entry point"} {
		if strings.Contains(blob, kw) {
			return AttackTarget
		}
	}
	// 初始化/建任务时写的第一条事实，通常是目标本身
	if strings.Contains(blob, "一键创建") || strings.Contains(blob, "自定义目标") {
		return AttackTarget
	}

	for _, kw := range []string{"端口", "port", "服务", "service", "banner",
		"开放", "open", "监听", "listen", "server:", "http/", "https", "tcp", "udp",
		"ssh", "ftp", "mysql", "redis", "mssql", "smb"} {
		if strings.Contains(blob, kw) {
			return AttackService
		}
	}
	// 可疑功能 / 攻击面 → 危险点
	for _, kw := range []string{"上传", "后台", "管理", "接口", "登录", "越权", "未授权", "危险", "风险"} {
		if strings.Contains(blob, kw) {
			return AttackDanger
		}
	}
	// 凭据类
	if strings.Contains(blob, "口令") || strings.Contains(blob, "密码") ||
		strings.Contains(blob, "credential") || strings.Contains(blob, "token") ||
		strings.Contains(blob, "cookie") || strings.Contains(blob, "hash") {
		return AttackCredential
	}
	return AttackInfo
}

// deriveAttackRelation 由「过程关系」推导「攻击关系」。
func deriveAttackRelation(src, dst AttackNode, origRel string) (string, float64) {
	// 意图/摘要不参与
	if src.AttackType == "" || dst.AttackType == "" {
		return "", 0
	}
	sr, dr := attackRank(src.AttackType), attackRank(dst.AttackType)

	switch origRel {
	case db.RelYields, db.RelProves:
		// 意图产出 → 产出物之间的推进关系
		if sr < dr {
			return RelLeadsTo, 0.75
		}
		if dr < sr {
			return RelLeadsTo, 0.75
		}
		return RelLeadsTo, 0.5
	case db.RelDerivedFrom:
		// 事实"来自"某意图：方向反过来，事实 → 后续
		if sr < dr {
			return RelLeadsTo, 0.7
		}
		if dr < sr {
			return RelLeadsTo, 0.7
		}
		return "", 0
	case db.RelCovers:
		return RelContains, 0.4
	}
	return "", 0
}

// PickAttackChain 找「入口 → 最优先终点」的攻击链。
func (g *AttackGraph) PickAttackChain() AttackPathResult {
	var sources []int64
	var sinkByPrio [5][]int64
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.AttackType == "" || n.Transport {
			continue // 意图/摘要/传输失败节点不参与
		}
		if n.AttackType == AttackTarget || n.AttackType == AttackService || n.AttackType == AttackInfo {
			sources = append(sources, n.ID)
		}
		if p := sinkPriority(*n); p > 0 {
			sinkByPrio[p] = append(sinkByPrio[p], n.ID)
		}
	}
	if len(sources) == 0 {
		return AttackPathResult{Reason: "图里没有可作为入口的目标/服务节点"}
	}

	// 从高优先档往下找；某一档找到就不再往低档找 —— 避免「长弯路停在半途 foothold」
	for prio := 4; prio >= 1; prio-- {
		if len(sinkByPrio[prio]) == 0 {
			continue
		}
		if best := g.searchBestChain(sources, sinkByPrio[prio]); best.Found {
			best.TerminalPriority = prio
			g.markPath(best.Path)
			return best
		}
	}
	return AttackPathResult{Reason: "没有从入口到 RCE/立足点的可达路径"}
}

// sinkPriority 终点档位：4 最强、1 最弱、0 不是终点。
func sinkPriority(n AttackNode) int {
	switch {
	case n.AttackType == AttackGoal && strings.Contains(strings.ToLower(n.Label), "shell"):
		return 4
	case n.AttackType == AttackGoal:
		// 普通目标（"收集信息""确认可达"）**不算收口** —— 实测拿一个纯侦察任务
		// 试过：它唯一的 goal 被当成优先级 3，结果"找到了攻击链"，纯属误报。
		// 只有明确写了 shell / 权限 / 后台 / flag 的目标才算打穿。
		low := strings.ToLower(n.Label)
		for _, kw := range []string{"shell", "gets h", "权限", "后台", "flag", "root", "admin", "webshell", "提权"} {
			if strings.Contains(low, kw) {
				return 3
			}
		}
		return 0
	case n.AttackType == AttackFoothold:
		return 3
	case n.AttackType == AttackVuln && n.IsRCE:
		// 已验证的可收口漏洞算 3，未验证的算 2
		if n.Severity == "critical" || n.Severity == "high" {
			return 3
		}
		return 2
	}
	return 0
}

// searchBestChain 在给定终点集合里找最优链：先比跳数（少者优）、再比概率（高者优）。
func (g *AttackGraph) searchBestChain(sources, sinks []int64) AttackPathResult {
	best := AttackPathResult{}
	bestHops := math.MaxInt
	bestLik := -1.0

	sinkSet := make(map[int64]bool, len(sinks))
	for _, s := range sinks {
		sinkSet[s] = true
	}

	enumerated := 0
	for _, src := range sources {
		if enumerated >= maxPathEnumer {
			break
		}
		for _, sink := range sinks {
			if src == sink {
				if 0 < bestHops {
					bestHops = 0
					bestLik = 1
					best = AttackPathResult{Path: []int64{src}, Hops: 0, Likelihood: 1, Found: true}
				}
				continue
			}
			g.dfsPaths(src, sink, sinkSet, []int64{src}, map[int64]bool{src: true},
				&best, &bestHops, &bestLik, &enumerated)
			if enumerated >= maxPathEnumer {
				break
			}
		}
	}
	return best
}

// dfsPaths 深度优先枚举简单路径（不重复经过同一节点）。
func (g *AttackGraph) dfsPaths(cur, sink int64, sinkSet map[int64]bool,
	path []int64, seen map[int64]bool,
	best *AttackPathResult, bestHops *int, bestLik *float64, enumerated *int) {

	if *enumerated >= maxPathEnumer {
		return
	}
	if len(path) > pathCutoff {
		return
	}
	if cur == sink {
		*enumerated++
		hops := len(path) - 1
		lik := g.pathLikelihood(path)
		// 先比跳数，同跳数比概率
		if hops < *bestHops || (hops == *bestHops && lik > *bestLik) {
			*bestHops = hops
			*bestLik = lik
			*best = AttackPathResult{
				Path:       append([]int64(nil), path...),
				Hops:       hops,
				Likelihood: lik,
				Found:      true,
			}
		}
		return
	}
	for _, ei := range g.out[cur] {
		e := &g.Edges[ei]
		if seen[e.Dst] {
			continue
		}
		seen[e.Dst] = true
		path = append(path, e.Dst)
		g.dfsPaths(e.Dst, sink, sinkSet, path, seen, best, bestHops, bestLik, enumerated)
		path = path[:len(path)-1]
		delete(seen, e.Dst)
	}
}

// pathLikelihood 路径成功概率 = 各边权重连乘。
func (g *AttackGraph) pathLikelihood(path []int64) float64 {
	if len(path) <= 1 {
		return 1
	}
	lik := 1.0
	for i := 0; i+1 < len(path); i++ {
		w := 0.01
		for _, ei := range g.out[path[i]] {
			if g.Edges[ei].Dst == path[i+1] {
				if g.Edges[ei].Weight > w {
					w = g.Edges[ei].Weight
				}
			}
		}
		lik *= w
	}
	return math.Round(lik*1000) / 1000
}

// markPath 把最优路径上的边标出来（前端高亮用）。
func (g *AttackGraph) markPath(path []int64) {
	for i := 0; i+1 < len(path); i++ {
		for ei := range g.Edges {
			if g.Edges[ei].Src == path[i] && g.Edges[ei].Dst == path[i+1] {
				g.Edges[ei].OnPath = true
			}
		}
	}
}

// ---- 小工具 ----

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func normalizeVulnClass(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	v = strings.ReplaceAll(v, "_", "-")
	return v
}

func int64Slice(v any) []int64 {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]int64, 0, len(arr))
	for _, x := range arr {
		switch n := x.(type) {
		case float64:
			out = append(out, int64(n))
		case int64:
			out = append(out, n)
		case int:
			out = append(out, int64(n))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ---- HTTP 接口 ----

// attackPath 返回本任务的攻击链（入口 → 最优先级终点）。
//
// GET /api/exploration/attack-path?task=<id>
func (s *Server) attackPath(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, map[string]any{"found": false, "reason": "任务不存在或已结束"})
		return
	}
	graph, err := s.buildTaskAttackGraph(t)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	res := graph.PickAttackChain()

	// 把 ID 翻成可读标签，前端不必再查一遍
	type step struct {
		ID         int64  `json:"id"`
		AttackType string `json:"attack_type"`
		Label      string `json:"label"`
	}
	steps := make([]step, 0, len(res.Path))
	for _, id := range res.Path {
		if n := graph.node(id); n != nil {
			steps = append(steps, step{ID: n.ID, AttackType: n.AttackType, Label: n.Label})
		}
	}
	writeJSON(w, 200, map[string]any{
		"found":             res.Found,
		"path":              res.Path,
		"steps":             steps,
		"hops":              res.Hops,
		"likelihood":        res.Likelihood,
		"terminal_priority": res.TerminalPriority,
		"reason":            res.Reason,
		"node_count":        len(graph.Nodes),
		"edge_count":        len(graph.Edges),
		"on_path_edges":     graph.onPathEdgeDTOs(),
	})
}

// attackCoverage 返回整张攻击图（节点带语义、边带权重与是否在最优路径上）。
// 前端画分区布局时需要完整数据。
//
// GET /api/exploration/attack-graph?task=<id>
func (s *Server) attackGraph(w http.ResponseWriter, r *http.Request) {
	t := s.m.ResolveTask(r.URL.Query().Get("task"))
	if t == nil {
		writeJSON(w, 200, map[string]any{"nodes": []any{}, "edges": []any{}})
		return
	}
	graph, err := s.buildTaskAttackGraph(t)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	_ = graph.PickAttackChain() // 标记 on_path

	// ?demo=1：注入一条内网横向边，用来验证紫色线渲染。
	// 真实横向需要 worker 实际打通并写进图，现有历史任务里还没有这种边，
	// 没有演示数据就没法确认前端画得对不对。
	if r.URL.Query().Get("demo") == "1" {
		graph.InjectPivotDemo()
	}

	writeJSON(w, 200, map[string]any{
		"nodes": graph.Nodes,
		"edges": graph.Edges,
	})
}

// buildTaskAttackGraph 读任务（含继承来源）的节点与边，构建攻击图。
func (s *Server) buildTaskAttackGraph(t *Task) (*AttackGraph, error) {
	nodes, err := t.Store.Nodes(2000)
	if err != nil {
		return nil, err
	}
	edges, err := t.Store.Edges(5000)
	if err != nil {
		return nil, err
	}
	// 继承来的图（多任务串行时上一任务的成果）
	if sources, err := t.Store.DirectSourceStores(); err == nil {
		for _, src := range sources {
			sn, nErr := src.Store.Nodes(2000)
			if nErr != nil {
				continue
			}
			se, eErr := src.Store.Edges(5000)
			if eErr != nil {
				continue
			}
			sn, se = inheritedGraphSnapshot(sn, se, src.Task.TaskID)
			nodes = append(nodes, sn...)
			edges = append(edges, se...)
		}
	}
	// Nodes() 给的是 []*db.Node，转成值切片
	vals := make([]db.Node, 0, len(nodes))
	for _, n := range nodes {
		if n != nil {
			vals = append(vals, *n)
		}
	}

	// finding 的资产归属在 findings 表里，补进攻击图 —— 否则只产出一个
	// finding 的轮次会让它成孤岛（实测大多数轮次如此）。
	assetsByNode := map[int64][]int64{}
	detailByNode := map[int64]FindingDetail{}
	if s.m != nil && s.m.PG() != nil {
		filter := db.FindingFilter{TaskID: t.ID}
		if fs, _, err := s.m.PG().ListFindingsPage(filter, 1, 2000); err == nil {
			for _, f := range fs {
				if f.NodeID == nil || *f.NodeID <= 0 {
					continue
				}
				nid := *f.NodeID
				if len(f.AssetIDs) > 0 {
					assetsByNode[nid] = f.AssetIDs
				}
				// 完整报告随节点一起下发 —— 点开抽屉就能看到 POC 和请求响应，
				// 不来回发请求（一张图最多几十条漏洞，体积可接受）。
				detailByNode[nid] = FindingDetail{
					Summary:      f.Summary,
					Evidence:     f.Evidence,
					Reproduction: reproductionText(f.Reproduction),
					Status:       f.Status,
					Score:        severityScore(f.Severity),
				}
			}
		}
	}
	g := BuildAttackGraphWithAssets(vals, edges, assetsByNode)
	// 把漏洞详情贴到对应节点上
	for i := range g.Nodes {
		if d, ok := detailByNode[g.Nodes[i].ID]; ok {
			g.Nodes[i].Summary = d.Summary
			g.Nodes[i].Evidence = d.Evidence
			g.Nodes[i].Reproduction = d.Reproduction
			g.Nodes[i].Status = d.Status
			g.Nodes[i].Score = d.Score
			if g.Nodes[i].UpdatedAt == 0 {
				g.Nodes[i].UpdatedAt = g.Nodes[i].CreatedAt
			}
		}
	}

	// 边权自学习：把历史同类漏洞的表现融合进来（0.65 本轮判断 + 0.35 历史）
	if s.m != nil && s.m.PG() != nil {
		if stats, err := s.m.PG().VulnClassStats(); err == nil && len(stats) > 0 {
			g.ApplyLearnedWeights(stats, nil)
		}
	}
	return g, nil
}

// onPathEdgeDTOs 只返回最优路径上的边（高亮用）。
func (g *AttackGraph) onPathEdgeDTOs() []AttackEdge {
	out := make([]AttackEdge, 0, 8)
	for _, e := range g.Edges {
		if e.OnPath {
			out = append(out, e)
		}
	}
	return out
}

// ---- 边权自学习 ----
//
// 思路：同一个手法在不同目标上的成功率不一样 —— 某类漏洞在这个客户的环境里
// 屡试不爽，在另一个环境里总是被 WAF 拦。把历史成功率融合进边权，图就会
// 「越用越准」：常成功的路径权重高、纯失败的手法权重被压下去。
//
// 融合比例取 0.65/0.35：agent 本轮的判断是主信号（它刚看过目标），
// 历史统计是辅助信号。历史样本不足时不做修正，避免小样本噪声。

const (
	edgeWeightBaseShare    = 0.65
	edgeWeightHistoryShare = 0.35
	minHistorySamples      = 3 // 少于这个数不学，避免偶然性
	learnedWeightFloor     = 0.65
)

// VulnClassStat 见 db.VulnClassStat —— 这里用别名，避免两处结构漂移。
type VulnClassStat = db.VulnClassStat

// LearnEdgeWeight 用历史统计修正一条边的权重。
//
// base 是本轮的初始权重；stat 是该手法（vulnclass）的历史表现。
// 无历史或样本不足时原样返回 base。
func LearnEdgeWeight(base float64, stat *VulnClassStat) (float64, bool) {
	if stat == nil || stat.Total < minHistorySamples {
		return base, false
	}
	rate := stat.Rate
	if rate <= 0 {
		// 纯失败手法：压到 base 的 65%，但不归零 —— 环境变了可能又能用
		return round3(clampWeight(base * learnedWeightFloor)), true
	}
	learned := edgeWeightBaseShare*base + edgeWeightHistoryShare*rate
	return round3(clampWeight(learned)), true
}

func clampWeight(w float64) float64 {
	if w < 0.01 {
		return 0.01
	}
	if w > 1 {
		return 1
	}
	return w
}

func round3(v float64) float64 {
	return float64(int(v*1000+0.5)) / 1000
}

// ApplyLearnedWeights 用历史统计批量修正图里的边权。
//
// stats: vulnclass → 历史表现。边指向 vuln 节点时，按该漏洞类别取统计。
func (g *AttackGraph) ApplyLearnedWeights(stats map[string]*VulnClassStat, fallback *VulnClassStat) int {
	applied := 0
	for i := range g.Edges {
		e := &g.Edges[i]
		dst := g.node(e.Dst)
		if dst == nil {
			continue
		}
		stat := fallback
		if dst.VulnClass != "" {
			if s, ok := stats[dst.VulnClass]; ok {
				stat = s
			}
		}
		if w, learned := LearnEdgeWeight(e.Weight, stat); learned {
			e.Weight = w
			applied++
		}
	}
	return applied
}


// InjectPivotDemo 注入一条内网横向演示边（PIVOTS_TO），供前端验证紫色线渲染。
//
// 只在 ?demo=1 时调用。它挂在一个已有立足点（或最高优先级终点）后面，
// 指向一个虚构的内网目标 + 该目标上的一个新漏洞，模拟"打穿一台后横向到内网"。
func (g *AttackGraph) InjectPivotDemo() {
	// 找一个起点：优先 foothold，其次 vuln，再次任意有入边的节点
	var from *AttackNode
	for i := range g.Nodes {
		if g.Nodes[i].AttackType == AttackFoothold {
			from = &g.Nodes[i]
			break
		}
	}
	if from == nil {
		for i := range g.Nodes {
			if g.Nodes[i].AttackType == AttackVuln {
				from = &g.Nodes[i]
				break
			}
		}
	}
	if from == nil && len(g.Nodes) > 0 {
		from = &g.Nodes[0]
	}
	if from == nil {
		return
	}

	base := int64(900000)
	// 内网目标
	targetID := base + 1
	g.byIdx[targetID] = len(g.Nodes)
	g.Nodes = append(g.Nodes, AttackNode{
		ID:         targetID,
		Kind:       "fact",
		AttackType: AttackTarget,
		Label:      "内网 10.10.20.31（经跳板可达）",
	})
	// 该目标上的新漏洞
	vulnID := base + 2
	g.byIdx[vulnID] = len(g.Nodes)
	g.Nodes = append(g.Nodes, AttackNode{
		ID:         vulnID,
		Kind:       "finding",
		AttackType: AttackVuln,
		Label:      "内网 Redis 未授权访问（可写 crontab）",
		IsRCE:      true,
		Severity:   "critical",
		VulnClass:  "unauthorized",
	})

	// 横向边：from --PIVOTS_TO--> 内网目标
	g.addEdge(from.ID, targetID, RelPivotsTo, 0.55)
	// 内网目标 → 新漏洞
	g.addEdge(targetID, vulnID, RelLeadsTo, 0.8)
}

// FindingDetail 是随攻击图一起下发的漏洞详情。
type FindingDetail struct {
	Summary      string `json:"summary"`
	Evidence     string `json:"evidence"`
	Reproduction string `json:"reproduction"`
	Status       string `json:"status"`
	Score        int    `json:"score"`
}

// severityScoreMap 把严重度折成 0-100 的风险分（与业界习惯对齐）。
var severityScoreMap = map[string]int{
	"critical": 92, "high": 72, "medium": 45, "low": 20, "info": 5,
}

func severityScore(severity string) int {
	if v, ok := severityScoreMap[strings.ToLower(severity)]; ok {
		return v
	}
	return 20
}

// reproductionText 把 findings.reproduction 的结构化 JSON 拍平成可读文本。
//
// 存的是 {steps:[{proves, req, resp…}]} 这种嵌套结构，前端要的是"照着能复现"的
// 文本，所以在这一层拼好，避免前端再写一套解析。
// 换行统一用 WriteByte(10)，不写转义序列 —— 这里的实现被转义坑过两次。
func reproductionText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	var b strings.Builder
	writeRepro(&b, v, 0)
	return strings.TrimSpace(b.String())
}

// reproOrder 决定字段输出顺序，读起来像报告而不是一堆键值。
var reproOrder = []string{"steps", "req", "resp", "result", "proves", "note", "url", "method", "cmd", "output"}

func writeRepro(b *strings.Builder, v any, depth int) {
	if depth > 6 || b.Len() > 20000 {
		return
	}
	switch x := v.(type) {
	case map[string]any:
		seen := map[string]bool{}
		for _, k := range reproOrder {
			val, ok := x[k]
			if !ok {
				continue
			}
			seen[k] = true
			if sv, isStr := val.(string); isStr {
				writeReproLabel(b, k)
				b.WriteString(sv)
				b.WriteByte(10)
			} else {
				writeReproLabel(b, k)
				writeRepro(b, val, depth+1)
			}
		}
		for k, val := range x {
			if seen[k] {
				continue
			}
			if sv, isStr := val.(string); isStr && sv != "" {
				b.WriteString(k + ": " + sv)
				b.WriteByte(10)
			} else {
				writeRepro(b, val, depth+1)
			}
		}
	case []any:
		for i, item := range x {
			if i > 40 {
				break
			}
			if m, ok := item.(map[string]any); ok {
				if n, has := m["n"]; has {
					b.WriteString(fmt.Sprintf("%v) ", n))
				}
				if t, has := m["title"]; has {
					b.WriteString(fmt.Sprintf("%v", t))
					b.WriteByte(10)
				}
			}
			writeRepro(b, item, depth+1)
			b.WriteByte(10)
		}
	case string:
		if x != "" {
			b.WriteString(x)
			b.WriteByte(10)
		}
	}
}

func writeReproLabel(b *strings.Builder, k string) {
	switch k {
	case "steps":
		b.WriteString("## 复现步骤")
		b.WriteByte(10)
	case "req":
		b.WriteString("### 请求")
		b.WriteByte(10)
	case "resp":
		b.WriteString("### 响应")
		b.WriteByte(10)
	case "proves":
		b.WriteString("证明了：")
	case "note":
		b.WriteString("说明：")
	}
}
