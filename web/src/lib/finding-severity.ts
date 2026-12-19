import type { SortPreference } from "./sort-preference";
import type { Finding, Severity } from "./types";

export type FindingSortField = "time" | "severity";

// 严重度筛选按钮组的唯一来源。文案与 lib/status.ts 里 severity 域一致
// （严重/高危/中危/低危）；放在本模块内，是为了让本文件保持零运行时依赖，
// 能被 `node --test src/lib/finding-severity.test.mjs` 直接加载。
export const SEVERITY_FILTER_OPTIONS = [
  ["all", "全部"],
  ["critical", "严重"],
  ["high", "高危"],
  ["medium", "中危"],
  ["low", "低危"],
] as const;

// 排序权重：数值越大越严重。info 留了 0 档，未知/缺失等级同样落到 0，
// 这样后端将来新增等级时前端不会把它排到 critical 前面。
export const SEVERITY_RANK: Record<string, number> = {
  critical: 4,
  high: 3,
  medium: 2,
  low: 1,
  info: 0,
};

// 兼容层：本地 Finding.severity 是 4 值字面量联合，但历史数据/后端扩展可能给出
// 大小写不一致或空白包裹的值，统一 trim + 小写后比较，避免筛选和排序双双失效。
function severityKey(value: unknown): string {
  return typeof value === "string" ? value.trim().toLowerCase() : "";
}

function severityRank(value: unknown): number {
  return SEVERITY_RANK[severityKey(value)] ?? 0;
}

function matchesQuery(finding: Finding, keyword: string): boolean {
  if (!keyword) return true;
  const fields = [finding.name, finding.vulnclass, finding.summary, finding.evidence];
  return fields.some((value) => (value ?? "").toLowerCase().includes(keyword));
}

/**
 * 过滤 + 排序任务内原始上报。
 * - severity: "all" 不过滤，否则按归一化后的等级精确匹配
 * - sort.field === "severity": 先按严重度降序，再按时间（direction）排同等级
 * - sort.field === "time": 只按时间排，跨等级穿插（direction 控制正/倒序）
 * - query: 可选关键词，大小写不敏感、去首尾空白的子串匹配
 * 返回新数组，不修改入参（轮询快照可能被 freeze）。
 */
export function filterAndSortFindings(
  findings: readonly Finding[],
  severity: "all" | Severity,
  sort: SortPreference<FindingSortField>,
  query?: string,
): Finding[] {
  const keyword = query?.trim().toLowerCase() ?? "";
  const wanted = severity === "all" ? "" : severityKey(severity);
  return findings
    .filter((finding) => (!wanted || severityKey(finding.severity) === wanted) && matchesQuery(finding, keyword))
    .sort((a, b) => {
      const severityCompared = severityRank(b.severity) - severityRank(a.severity);
      if (sort.field === "severity" && severityCompared !== 0) return severityCompared;
      const timeCompared = Date.parse(a.ts) - Date.parse(b.ts);
      if (timeCompared !== 0) return sort.direction === "asc" ? timeCompared : -timeCompared;
      return b.id.localeCompare(a.id, undefined, { numeric: true });
    });
}
