package db

// scope_adjacent.go —「自动批准扩 scope」在 add_task_scope 这条路径上的判定。
//
// 背景（2026-12-09 客户反馈）：客户把「自动批准扩 scope」开关打开了，agent 申请的
// api.xxx.com 仍然挂在「待授权」里不动。原因是开关只挂在侦察发现这条路上
// （pendent_scope 的 reconRegisterPendingScope），而 add_task_scope 工具的分流分支
// 直接 UpsertPendingScope，压根没读开关。
//
// 为什么不能无脑自动批：agent 写的 scope 行（source='agent'）正是归属校验认定的
// 「可信基线」，无脑放行等于 planner 给自己发通行证（审计报告 P1#1）。所以这里只
// 放开「相邻扩展」这一类：
//   · 域名：与已有基线同根域（api.x.com 之于 x.com），或本身就是基线子域
//   · IP/CIDR：落在已有基线网段内
// 跨根域（s3.amazonaws.com、cloudfunctions.net 这类）仍然走人工审批。

import "net"

// ScopeAdjacentToBase 判断一条待加范围是否属于「现有基线可接受的相邻扩展」。
//
// 与 ScopeBelongsToBase 的区别：后者要求严格的同根域/网段内归属；这里额外接受
// 「基线是子域、新值是它的兄弟子域」这类横向扩展（loadScopeBases 已把子域的根域
// 计入 roots，因此两者在域名上基本等价），并对 IP 做网段包含判断。
//
// 语义上它只用来决定「开关打开时能不能不问人」，不改变归属校验本身的结论：
// 返回 false 的条目仍旧进 pending_scope 等人工批准。
func (s *AssetStore) ScopeAdjacentToBase(taskID int64, kind, value string) bool {
	if s == nil || taskID <= 0 {
		return false
	}
	bases, err := s.TaskScopeExpanded(taskID)
	if err != nil || len(bases) == 0 {
		return false
	}
	sb := loadScopeBases(bases)

	switch kind {
	case "root_domain", "subdomain":
		root := rootDomainOf(value)
		if root == "" {
			return false
		}
		if sb.roots[root] {
			return true
		}
		// 基线里登记的是某个子域主机时，同根域下的其它主机也算相邻。
		if d := DomainKey(value); d != "" && sb.ips["host:"+d] {
			return true
		}
		return false
	case "ip", "cidr":
		ipStr := value
		if i := indexByte(ipStr, '/'); i >= 0 {
			ipStr = ipStr[:i]
		}
		ip := net.ParseIP(ipStr)
		if ip == nil {
			return false
		}
		for _, n := range sb.nets {
			if n.Contains(ip) {
				return true
			}
		}
		return false
	}
	return false
}

// indexByte 是 strings.IndexByte 的本地小副本，避免为一行调用多导一个包。
func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}
