package server

// 严重度纠偏与非可利用类隔离。
//
// 起因：agent 常把 RCE 报成 medium、把 DoS 当成"拿到立足点"。
// 前者让报告失真（客户看到 critical 的洞被标成中危），
// 后者更危险 —— 一个只会打崩服务的洞不该被算成"已控制"。
//
// 设计参照 StrikeAgent_AtkBrain-Flash 的 CATEGORY_MIN_SEVERITY 与
// NON_EXPLOIT_FINDING_CATS 思路，重写为 Go 并接到 ARTEX 自己的 vulnclass 语汇上。

import (
	"strings"

	"github.com/Autumn-27/artex/db"
)

// severityOrder 严重度排序，用于比较与取高。
var severityOrder = map[string]int{
	"info": 0, "low": 1, "medium": 2, "high": 3, "critical": 4,
}

// categoryMinSeverity 各类别的严重度下限。
// 判据：这类漏洞一旦成立，影响面就至少是这个级别 —— 不允许 agent 往下压。
var categoryMinSeverity = map[string]string{
	"rce":                 "critical",
	"command-injection":   "critical",
	"deserialization":     "critical",
	"unauth-rce":          "critical",
	"file-write":          "high",
	"arbitrary-file-write": "high",
	"file-upload":         "high",
	"file-read":           "high",
	"arbitrary-file-read": "high",
	"lfi":                 "high",
	"sqli":                "high",
	"auth-bypass":         "high",
	"unauthorized":        "high",
	"idor":                "high",
	"privesc":             "high",
	"ssrf":                "medium",
	"xxe":                 "high",
	"weak-password":       "medium",
	"info-leak":           "low",
	"ssti":                "critical",
}

// nonExploitVulnClasses 可上报、可见，但**不能当作"已验证可利用资产"去收口**的类别。
//
// 典型误判：把「接口能被打崩」记成「拿到落脚点」。崩了不等于控了 ——
// 拿不到 shell、读不到数据、改不了配置，就不该进 RCE 路径的终点。
var nonExploitVulnClasses = map[string]bool{
	"availability":     true,
	"dos":              true,
	"denial-of-service": true,
	"crash":            true,
	"error-handling":   true,
	"misconfig":        true,
	"information-disclosure-only": true,
}

// FloorSeverity 返回「该漏洞类别允许的最低严重度」与「agent 自评」中的较高者。
// 未知类别原样返回；agent 没填时按类别下限补。
func FloorSeverity(vulnClass, severity string) string {
	// 委托 db 实现：归一化口径只有一套（db.NormalizeVulnClass 会把 rce→cmdi、
	// file-upload→upload），这边自己再写一遍一定会漂。
	return db.FloorSeverity(vulnClass, severity)
}

func floorSeverityLocal(vulnClass, severity string) string {
	vc := normalizeVulnClass(vulnClass)
	sev := strings.ToLower(strings.TrimSpace(severity))
	if sev == "" {
		sev = "medium" // 没评就当中危，等 verifier 覆盖
	}
	floor, ok := categoryMinSeverity[vc]
	if !ok {
		return sev
	}
	if severityOrder[sev] < severityOrder[floor] {
		return floor
	}
	return sev
}

// IsNonExploitVulnClass 报告该类别是否属于「不可利用类」。
// 拿到这类洞可以写进报告，但不能作为攻击链终点。
func IsNonExploitVulnClass(vulnClass string) bool {
	return nonExploitVulnClasses[normalizeVulnClass(vulnClass)]
}

// CanCloseWithFinding 判断一条 finding 能否作为「收口」（等于拿到了控制权）。
// 判据：类别可收口 + 不是不可利用类 + 严重度够。
func CanCloseWithFinding(vulnClass, severity string) bool {
	vc := normalizeVulnClass(vulnClass)
	if IsNonExploitVulnClass(vc) {
		return false
	}
	if !closeableVulnClasses[vc] {
		return false
	}
	sev := FloorSeverity(vc, severity)
	return severityOrder[sev] >= severityOrder["high"]
}
