package server

import (
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// SkillCategory is one option of the skill-category enum served to the UI.
type SkillCategory struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// skillCategories is the closed enum. "未分类" is deliberately NOT a value:
// a skill without any source (page > SKILL.md > inferred) falls into a separate
// display bucket with its own count — an enum value would invite force-fitting.
var skillCategories = []SkillCategory{
	{"web", "Web 安全"},
	{"reverse", "逆向工程"},
	{"pwn", "二进制利用"},
	{"crypto", "密码学"},
	{"ad-internal", "域渗透 / 内网"},
	{"cloud-container", "云与容器"},
	{"network-wireless", "网络 / 无线"},
	{"mobile", "移动安全"},
	{"hardware-firmware", "硬件 / 固件"},
	{"forensics-ir", "取证 / 应急"},
	{"llm-prompt", "LLM / 提示词安全"},
	{"webshell-c2", "WebShell / C2"},
	{"tooling", "工具 / 自动化"},
}

func validSkillCategory(code string) bool {
	for _, c := range skillCategories {
		if c.Code == code {
			return true
		}
	}
	return false
}

func skillCategoryCodes() string {
	codes := make([]string, 0, len(skillCategories))
	for _, c := range skillCategories {
		codes = append(codes, c.Code)
	}
	return strings.Join(codes, "/")
}

// skillCategoryKeywords drives the import-time inference fallback. Scoring: a hit
// in the skill name weighs 2, in the description 1; ties resolve by enum order.
// Deliberately conservative: no keyword hit → no category ("宁可留空档别硬合并").
var skillCategoryKeywords = map[string][]string{
	"web": {
		"xss", "sqli", "sql注入", "注入", "ssrf", "csrf", "upload", "上传", "越权", "idor",
		"jwt", "oauth", "saml", "lfi", "rfi", "文件包含", "反序列化", "deserial", "shiro",
		"fastjson", "log4j", "smuggling", "cors", "clickjacking", "websocket", "graphql",
		"xxe", "目录穿越", "路径穿越", "web渗透", "web安全", "web-pentest", "请求走私",
		"缓存欺骗", "原型链", "验证码", "弱口令", "文件读取",
	},
	"reverse": {
		"reverse", "逆向", "ida", "ghidra", "radare", "jadx", "apk", "dex", "smali",
		"frida", "反编译", "脱壳", "混淆", "obfusc", "unpack", "加壳", "js-reverse",
		"binary-diff", "patch-diff", "补丁差分", "hook", "协议逆向", "固件逆向",
	},
	"pwn": {
		"pwn", "rop", "heap", "stack", "溢出", "shellcode", "format-string", "glibc",
		"use-after-free", "kernel", "内核", "sandbox", "沙箱逃逸", "exploitation",
		"利用链", "v8", "浏览器漏洞", "browser-exploitation", "ctf-pwn",
	},
	"crypto": {
		"crypto", "密码", "加密", "解密", "cipher", "rsa", "aes", "ecc", "hash", "哈希",
		"碰撞", "lattice", "数论", "prng", "随机数", "古典", "classical-cipher", "对称",
	},
	"ad-internal": {
		"active-directory", "active directory", "kerberos", "ntlm", "ldap", "域控", "域渗透",
		"内网", "横向", "lateral", "smb", "winrm", "wmi", "dcom", "bloodhound", "impacket",
		"mimikatz", "pass-the", "凭据", "credential", "组策略", "acl", "委派",
	},
	"cloud-container": {
		"kubernetes", "k8s", "docker", "container", "容器", "云", "cloud", "aws", "azure",
		"gcp", "阿里云", "腾讯云", "serverless", "istio", "供应链", "supply-chain", "元数据",
	},
	"network-wireless": {
		"wifi", "wireless", "无线", "802.11", "bluetooth", "蓝牙", "network", "网络", "dns",
		"arp", "vpn", "中间人", "mitm", "嗅探", "sniff", "抓包", "ipv6", "bgp", "icmp",
	},
	"mobile": {
		"android", "ios", "安卓", "移动", "mobile", "小程序", "app安全", "客户端安全",
	},
	"hardware-firmware": {
		"firmware", "固件", "hardware", "硬件", "iot", "物联网", "uart", "jtag", "spi",
		"i2c", "emmc", "radio", "sdr", "射频", "车联网", "can总线",
	},
	"forensics-ir": {
		"forensic", "取证", "应急", "incident", "response", "volatility", "内存取证",
		"memory", "pcap", "流量分析", "日志分析", "timeline", "时间线", "stego", "隐写",
		"malware", "恶意代码", "样本", "威胁狩猎", "threat-hunting", "溯源",
	},
	"llm-prompt": {
		"llm", "prompt", "提示词", "jailbreak", "越狱", "大模型", "rag", "gpt", "openai",
		"anthropic", "claude", "agent安全", "ai安全", "ai-ml", "mcp安全",
	},
	"webshell-c2": {
		"webshell", "内存马", "c2", "beacon", "免杀", "bypass", "edr", "杀软", "cobalt",
		"隧道", "tunnel", "frp", "chisel", "suo5", "regeorg", "neoreg", "代理", "proxy",
		"提权", "privilege", "privesc", "反弹shell", "reverse-shell", "远控", "上线",
	},
	"tooling": {
		"browser", "playwright", "浏览器", "爬虫", "crawler", "采集", "自动化", "automation",
		"文档", "diagram", "图表", "报告", "report", "cli", "脚手架", "工具链", "工具箱",
		"workflow", "工作流",
	},
}

// inferSkillCategory scores every enum category against name+description and
// returns the best match ("" = no confident match).
func inferSkillCategory(name, desc string) string {
	n := strings.ToLower(name)
	d := strings.ToLower(desc)
	best, bestScore := "", 0
	for _, c := range skillCategories {
		score := 0
		for _, kw := range skillCategoryKeywords[c.Code] {
			if strings.Contains(n, kw) {
				score += 2
			}
			if strings.Contains(d, kw) {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = c.Code, score
		}
	}
	return best
}

// skillFrontmatterMap loosely parses the SKILL.md YAML frontmatter into a
// key→value map (first line per key; folded multi-line values are not supported,
// which is fine for category/description in practice).
func skillFrontmatterMap(md []byte) map[string]string {
	out := map[string]string{}
	lines := strings.Split(string(md), "\n")
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != "---" {
		return out
	}
	for i := 1; i < len(lines); i++ {
		t := strings.TrimSpace(lines[i])
		if t == "---" {
			break
		}
		idx := strings.IndexByte(t, ':')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(t[:idx])
		if _, exists := out[key]; !exists {
			out[key] = strings.Trim(strings.TrimSpace(t[idx+1:]), `"'`)
		}
	}
	return out
}

// skillCategoryFromFrontmatter extracts the `category:` value from SKILL.md.
func skillCategoryFromFrontmatter(md []byte) string {
	return skillFrontmatterMap(md)["category"]
}

// skillCategoryEffective resolves the effective category + source.
// Precedence: page sidecar > SKILL.md field > inferred sidecar. A non-enum
// SKILL.md value is reported via invalid (surfaced as an error badge in the UI).
func skillCategoryEffective(sideCategory, sideSource, mdCategory string) (category, source, invalid string) {
	if sideSource == "page" && sideCategory != "" {
		return sideCategory, "page", ""
	}
	if mdCategory != "" {
		if validSkillCategory(mdCategory) {
			return mdCategory, "skillmd", ""
		}
		invalid = mdCategory
	}
	if sideSource == "inferred" && sideCategory != "" {
		return sideCategory, "inferred", invalid
	}
	return "", "", invalid
}

// inferAndSaveSkillCategory runs the keyword inference for one skill and stores
// it as source=inferred. Skips when a page override or a valid SKILL.md value
// already classifies the skill.
func (s *Server) inferAndSaveSkillCategory(name, desc string) {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	md, _ := os.ReadFile(filepath.Join(s.skillDir, name, "SKILL.md"))
	if cat := skillCategoryFromFrontmatter(md); cat != "" && validSkillCategory(cat) {
		return // SKILL.md 权威值在，无需推断
	}
	if strings.TrimSpace(desc) == "" {
		desc = skillFrontmatterMap(md)["description"]
	}
	if cat := inferSkillCategory(name, desc); cat != "" {
		if err := s.m.pg.SaveSkillCategory(name, cat, "inferred"); err != nil {
			log.Printf("[skills] 保存推断分类失败 %s: %v", name, err)
		}
	}
}

// backfillSkillCategories is the one-time batch inference for skills that carry
// no classification yet (pre-existing skills count as "imported"). New skills
// infer at upload/create time; nothing re-infers afterwards.
func (s *Server) backfillSkillCategories() {
	if s == nil || s.m == nil || s.m.pg == nil {
		return
	}
	side, err := s.m.pg.SkillCategories()
	if err != nil {
		log.Printf("[skills] 读取分类 sidecar 失败: %v", err)
		return
	}
	entries, err := os.ReadDir(s.skillDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if row, ok := side[name]; ok && (row.Source == "page" || (row.Source == "inferred" && row.Category != "")) {
			continue
		}
		md, _ := os.ReadFile(filepath.Join(s.skillDir, name, "SKILL.md"))
		fm := skillFrontmatterMap(md)
		if cat := fm["category"]; cat != "" && validSkillCategory(cat) {
			continue
		}
		cat := inferSkillCategory(name, fm["description"])
		if cat == "" {
			continue
		}
		if err := s.m.pg.SaveSkillCategory(name, cat, "inferred"); err != nil {
			log.Printf("[skills] 推断分类保存失败 %s: %v", name, err)
			continue
		}
		log.Printf("[skills] 分类推断: %s → %s（页面可确认/修改）", name, cat)
	}
}

// setSkillCategory sets or clears the page-side override. Page edits never
// rewrite SKILL.md (sidecar only). Empty string clears the override and falls
// back to SKILL.md / re-inference.
func (s *Server) setSkillCategory(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	name := r.PathValue("name")
	if !validSkillName(name) {
		writeErr(w, 400, "invalid skill name")
		return
	}
	var body struct {
		Category string `json:"category"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	cat := strings.TrimSpace(body.Category)
	if cat == "" {
		if err := pg.DeleteSkillCategory(name); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		s.inferAndSaveSkillCategory(name, "")
		writeJSON(w, 200, map[string]any{"ok": true, "category": ""})
		return
	}
	if !validSkillCategory(cat) {
		writeErr(w, 400, "未知分类: "+cat+"（枚举："+skillCategoryCodes()+"）")
		return
	}
	if err := pg.SaveSkillCategory(name, cat, "page"); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "category": cat})
}
