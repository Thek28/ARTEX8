package db

// 严重度纠偏：把"报低了"的漏洞抬到该类别的下限。
//
// 为什么要在 db 层做：所有写漏洞的路径最终都走 AddFinding，在这里纠偏能兜住
// 全部入口（agent 工具、导入、手工补录），不用在每个调用点重复。
//
// 关键：类别键必须用 NormalizeVulnClass 归一化后的**短码**（"rce" 会变成
// "cmdi"、"file-upload" 会变成 "upload"）。早前用全名做键，查表永远 miss，
// 纠偏等于没写 —— 这个坑是靠测试发现的。

import "strings"

// severityOrder 严重度排序，用于比较与取高。
var severityOrder = map[string]int{
	"info": 0, "low": 1, "medium": 2, "high": 3, "critical": 4,
}

// categoryMinSeverity 各类别的严重度下限，键是 NormalizeVulnClass 的输出。
var categoryMinSeverity = map[string]string{
	// 拿到即等于控制权 → 至少 critical
	"cmdi":  "critical", // RCE / 命令注入 / 代码执行
	"deser": "critical", // 反序列化
	"ssti":  "critical", // 服务端模板注入
	// 能读文件/写文件/直取数据 → 至少 high
	"upload":      "high",
	"lfi":         "high",
	"sqli":        "high",
	"xxe":         "high",
	"auth-bypass": "high",
	"privesc":     "high",
	// 需要后续利用 → medium
	"ssrf": "medium",
	// 信息类
	"info-leak": "low",
}

// nonExploitVulnClasses 可上报、可见，但**不能当作"已验证可利用资产"去收口**的类别。
//
// 典型误判：把「接口能被打崩」记成「拿到落脚点」。崩了不等于控了。
var nonExploitVulnClasses = map[string]bool{
	"availability": true,
	"dos":          true,
	"crash":        true,
	"misconfig":    true,
}

// closeableVulnClassesDB 内网可用作终点收口的类别（拿到即等于控制权）。
var closeableVulnClassesDB = map[string]bool{
	"cmdi":    true,
	"deser":   true,
	"ssti":    true,
	"upload":  true,
	"lfi":     true,
	"sqli":    true,
	"xxe":     true,
	"privesc": true,
}

// FloorSeverity 返回「该类别允许的最低严重度」与「自评」中的较高者。
// 未知类别原样返回；空值按 medium 补（等 verifier 覆盖）。
func FloorSeverity(vulnClass, severity string) string {
	vc := NormalizeVulnClass(vulnClass)
	sev := strings.ToLower(strings.TrimSpace(severity))
	if sev == "" {
		sev = "medium"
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
func IsNonExploitVulnClass(vulnClass string) bool {
	return nonExploitVulnClasses[NormalizeVulnClass(vulnClass)]
}

// CanCloseWithFinding 判断一条 finding 能否作为「收口」（等于拿到了控制权）。
func CanCloseWithFinding(vulnClass, severity string) bool {
	vc := NormalizeVulnClass(vulnClass)
	if IsNonExploitVulnClass(vc) {
		return false
	}
	if !closeableVulnClassesDB[vc] {
		return false
	}
	sev := FloorSeverity(vc, severity)
	return severityOrder[sev] >= severityOrder["high"]
}
