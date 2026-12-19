// Package honeydetect 是批 6 L1 蜜罐静态签名识别层(设计文档
// HONEYPOT-DETECTION-DESIGN.md 二·L1):对 service 资产已知的静态特征
// (banner/HTTP 标题/正文/TLS 证书)做子串签名匹配,产出 0-1 的蜜罐置信度
// 评分与命中证据。签名库默认内嵌在本包(go:embed signatures.json);server 启动
// 时若 dataDir/signatures/honeypot.json 存在则优先用之并按 mtime 热更新(便于
// 不落盘发版地运营签名库),不存在则用内嵌库,永不空载。
// 签名只收录有公开来源的(来源写在每条签名的 source 字段),严禁编造。
package honeydetect

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// embeddedSignatures 是内嵌签名库(与 signatures.json 同文件),作为签名文件
// 缺失时的兜底——平台任何部署形态下签名识别都可用,不依赖 dataDir 种子拷贝。
//
//go:embed signatures.json
var embeddedSignatures []byte

// ServiceView 是一次签名评估的输入视图:调用方填手头已有的字段,没有就留空。
type ServiceView struct {
	Port         int               // 服务端口(0=未知)
	Banner       string            // 协议 banner / HTTP Server 头等
	Title        string            // HTTP <title>
	Body         string            // HTTP 正文(或其片段)
	CertSubject  string            // TLS 证书 subject
	CertIssuer   string            // TLS 证书 issuer
	ServerHeader string            // HTTP Server 响应头
	Headers      map[string]string // 其余响应头(可选,小写键)
}

// MatchRule 是一条签名的匹配条件:列出的条件【全部】命中才算命中;
// 一个条件都没有的签名永不命中(防"无条件签名匹配一切")。
type MatchRule struct {
	Port              *int   `json:"port,omitempty"`
	BannerSubstr      string `json:"banner_substr,omitempty"`
	BannerRegex       string `json:"banner_regex,omitempty"`
	HTTPTitleSubstr   string `json:"http_title_substr,omitempty"`
	HTTPTitleRegex    string `json:"http_title_regex,omitempty"`
	HTTPBodySubstr    string `json:"http_body_substr,omitempty"`
	HTTPBodyRegex     string `json:"http_body_regex,omitempty"`
	ServerSubstr      string `json:"server_substr,omitempty"`
	CertSubjectSubstr string `json:"cert_subject_substr,omitempty"`
	CertIssuerSubstr  string `json:"cert_issuer_substr,omitempty"`
}

// Signature 是一条蜜罐静态签名。
type Signature struct {
	Name       string    `json:"name"`               // 签名标识(snake_case)
	Product    string    `json:"product"`            // 蜜罐产品名(Cowrie/OpenCanary/...)
	Category   string    `json:"category,omitempty"` // 证据类别:ssh/http/cert/protocol/ai_trap/...
	Confidence float64   `json:"confidence"`         // 0-1,同类取最高后参与累加
	Source     string    `json:"source"`             // 来源(必填,签名只收录有出处的)
	Match      MatchRule `json:"match"`
}

func (m MatchRule) empty() bool {
	return m.Port == nil && m.BannerSubstr == "" && m.BannerRegex == "" &&
		m.HTTPTitleSubstr == "" && m.HTTPTitleRegex == "" &&
		m.HTTPBodySubstr == "" && m.HTTPBodyRegex == "" && m.ServerSubstr == "" &&
		m.CertSubjectSubstr == "" && m.CertIssuerSubstr == ""
}

// matches 报告视图 v 是否命中本条规则(全部列出的条件都命中)。子串匹配大小写
// 不敏感(banner/title/证书书写大小写随实现飘移,签名只取稳定子串)。
func (m MatchRule) matches(v ServiceView) bool {
	if m.empty() {
		return false
	}
	if m.Port != nil && *m.Port != v.Port {
		return false
	}
	if m.BannerSubstr != "" && !containsFold(v.Banner, m.BannerSubstr) {
		return false
	}
	if m.HTTPTitleSubstr != "" && !containsFold(v.Title, m.HTTPTitleSubstr) {
		return false
	}
	if m.HTTPBodySubstr != "" && !containsFold(v.Body, m.HTTPBodySubstr) {
		return false
	}
	if m.CertSubjectSubstr != "" && !containsFold(v.CertSubject, m.CertSubjectSubstr) {
		return false
	}
	if m.CertIssuerSubstr != "" && !containsFold(v.CertIssuer, m.CertIssuerSubstr) {
		return false
	}
	if m.ServerSubstr != "" && !containsFold(v.ServerHeader, m.ServerSubstr) {
		return false
	}
	if m.BannerRegex != "" && !matchRegex(m.BannerRegex, v.Banner) {
		return false
	}
	if m.HTTPTitleRegex != "" && !matchRegex(m.HTTPTitleRegex, v.Title) {
		return false
	}
	if m.HTTPBodyRegex != "" && !matchRegex(m.HTTPBodyRegex, v.Body) {
		return false
	}
	return true
}

// matchRegex 编译并匹配(大小写不敏感)。正则写坏时按不命中处理——
// 签名库是运营数据,一条坏正则不该让整轮评估失败。
func matchRegex(expr, haystack string) bool {
	if haystack == "" {
		return false
	}
	re, err := regexp.Compile("(?i)" + expr)
	if err != nil {
		return false
	}
	return re.MatchString(haystack)
}

func containsFold(haystack, needle string) bool {
	return haystack != "" && strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

// Engine 是签名引擎:持有签名文件路径,按 mtime 缓存重载(热更新)。
type Engine struct {
	mu      sync.RWMutex
	path    string
	modTime time.Time
	sigs    []Signature
}

// NewEngine 以指定签名文件路径建引擎。路径缺失/损坏不报错,Evaluate 返回 0 分。
func NewEngine(path string) *Engine { return &Engine{path: path} }

// signatures 返回当前生效签名:签名文件存在时按 mtime 热更新;文件缺失/读不到/
// 解析失败时回落内嵌签名库(只解析一次,后续命中缓存)。
func (e *Engine) signatures() []Signature {
	fi, err := os.Stat(e.path)
	if err != nil {
		e.mu.Lock()
		if e.sigs == nil {
			e.sigs = parseSignatures(embeddedSignatures)
		}
		e.modTime = time.Time{}
		sigs := e.sigs
		e.mu.Unlock()
		return sigs
	}
	e.mu.RLock()
	if !e.needsReload(fi.ModTime()) {
		sigs := e.sigs
		e.mu.RUnlock()
		return sigs
	}
	e.mu.RUnlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	sigs, _ := parseSignaturesVersioned(mustRead(e.path))
	if sigs == nil || isStaleSubset(sigs) {
		// 文件损坏、或磁盘上放的是"内嵌库的旧子集"(例如早期只覆盖 11 条的那份)时,
		// 用内嵌库,避免升级二进制后识别能力被旧文件静默削弱。运维自定义的新签名
		// (出现内嵌库没有的签名名)不受影响,照常生效。
		sigs = parseSignatures(embeddedSignatures)
	}
	e.sigs, e.modTime = sigs, fi.ModTime()
	return e.sigs
}

func mustRead(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return data
}

// parseSignatures 解析签名库 JSON;解析失败返回 nil(调用方自行回落)。
func parseSignatures(data []byte) []Signature {
	sigs, _ := parseSignaturesVersioned(data)
	return sigs
}

// parseSignaturesVersioned 同时返回签名库声明版本(缺省按 1)。
func parseSignaturesVersioned(data []byte) ([]Signature, int) {
	if len(data) == 0 {
		return nil, 0
	}
	var file struct {
		Version    int         `json:"version"`
		Signatures []Signature `json:"signatures"`
	}
	if json.Unmarshal(data, &file) != nil {
		return nil, 0
	}
	if file.Version == 0 {
		file.Version = 1
	}
	return file.Signatures, file.Version
}

// isStaleSubset 判断磁盘签名库是否只是内嵌库的旧子集(条数更少且每条名字都在内嵌库里)。
// 这种情况几乎一定是"从旧版本的 data/ 目录里留下来的签名文件"——它会把新版库
// 静默回退成旧能力。运维自己加的新签名(名字不在内嵌库)不算子集,照常生效。
func isStaleSubset(disk []Signature) bool {
	emb := parseSignatures(embeddedSignatures)
	if len(emb) == 0 || len(disk) >= len(emb) {
		return false
	}
	names := make(map[string]bool, len(emb))
	for _, s := range emb {
		names[s.Name] = true
	}
	for _, s := range disk {
		if !names[s.Name] {
			return false
		}
	}
	return true
}

// needsReload 报告缓存的签名是否落后于该 mtime(读锁内快速路径)。
func (e *Engine) needsReload(mt time.Time) bool { return !mt.Equal(e.modTime) }

// Evaluate 对视图 v 跑全部静态签名,返回 0-1 的置信度与命中证据。
//
// 聚合口径:先按 category 取最高(同一类里的弱签名不叠加,避免"同一产品多条默认值"
// 把分数灌水),再对各类做概率或:score = 1 - Π(1 - c_i)。这样"两款不同产品的
// 弱信号同时出现"会显著抬分,而"同一款产品命中五条"仍是这一款的确定性。
//
// 证据里区分产品与类别,planner 与 UI 直接用。
func (e *Engine) Evaluate(v ServiceView) (score float64, evidence []string) {
	byCat := map[string]float64{}
	catProduct := map[string]string{}
	for _, s := range e.signatures() {
		if s.Confidence <= 0 || !s.Match.matches(v) {
			continue
		}
		cat := s.Category
		if cat == "" {
			cat = "generic"
		}
		evidence = append(evidence, fmt.Sprintf("%s(%s, %.2f, %s)", s.Name, s.Product, s.Confidence, cat))
		if s.Confidence > byCat[cat] {
			byCat[cat] = s.Confidence
			catProduct[cat] = s.Product
		}
	}
	if len(byCat) == 0 {
		return 0, nil
	}
	miss := 1.0
	for _, c := range byCat {
		if c > 0.99 {
			c = 0.99
		}
		miss *= (1 - c)
	}
	score = 1 - miss
	if len(byCat) > 1 {
		evidence = append(evidence, fmt.Sprintf("multi_category(%d 类:%s)", len(byCat), strings.Join(catKeys(catProduct), ",")))
	}
	if score > 0.99 {
		score = 0.99
	}
	return score, evidence
}

// catKeys 稳定输出类别名(证据可读性与去重都依赖它)。
func catKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// State 把"静态分 + 行为分"归成处置状态(HONEYPOT-DETECTION-DESIGN.md「处置策略」):
//
//	confirmed: 行为层单独 ≥0.85(强行为信号),或 静态≥0.95(已知默认值产品签名,
//	           等价于双信号里的"确定签名"),或 静态≥0.60 且 行为≥0.50(双信号)。
//	suspected: 只有单侧信号(静态>0 或 行为>0),只降级交互,不封锁方向。
//	""        : 两侧都为 0。
//
// 注意:返回 "" 不等于"非蜜罐"(高交互/加固蜜罐对自动化免疫),调用方不得据此
// 放开高价值动作。
func State(static, behavioral float64) string {
	switch {
	case behavioral >= 0.85:
		return "confirmed"
	case static >= 0.95:
		return "confirmed"
	case static >= 0.60 && behavioral >= 0.50:
		return "confirmed"
	case static > 0 || behavioral > 0:
		return "suspected"
	}
	return ""
}

// defaultSignaturesPath 是默认签名文件相对路径(开发态从仓库根运行即生效);
// server 启动时用 dataDir 绝对路径经 SetSignaturesPath 覆盖。
const defaultSignaturesPath = "data/signatures/honeypot.json"

var defaultEngine = NewEngine(defaultSignaturesPath)

// SetSignaturesPath 覆盖默认引擎的签名文件路径并清空缓存(server 启动时装配)。
func SetSignaturesPath(path string) {
	defaultEngine.mu.Lock()
	defaultEngine.path = path
	defaultEngine.sigs = nil
	defaultEngine.modTime = time.Time{}
	defaultEngine.mu.Unlock()
}

// Evaluate 用默认引擎评估(见 Engine.Evaluate)。
func Evaluate(v ServiceView) (score float64, evidence []string) {
	return defaultEngine.Evaluate(v)
}
