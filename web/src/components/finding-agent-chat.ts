// 漏洞详情页「追问 Agent」的纯工具函数：可用性判断 + 首轮上下文拼装。
// 没有 React、没有 IO，方便单测（参考 upstream 的 finding-agent-chat.test.cjs）。

import { mentionToken } from "@/lib/chat-mentions";
import type { Finding } from "@/lib/types";

// 详情接口除了 Finding 的标准字段，还可能带回入口点相关的几个别名。
type FindingContextFields = Finding & {
  url?: string;
  endpoint?: string;
  entry_point?: string;
};

// canAskFindingAgent 决定「追问 Agent」是否有意义：
// 无所属任务 → 没有主 Agent 可问；继承来的漏洞 → 只读，要问得去源任务。
export function canAskFindingAgent(finding: Pick<Finding, "task_id" | "inherited"> | null | undefined): boolean {
  return Boolean(finding?.task_id && !finding.inherited);
}

export function findingDisplayTitle(finding: Pick<Finding, "id" | "name" | "vulnclass">): string {
  if (finding.name?.trim()) return finding.name;
  if (finding.vulnclass?.trim()) return finding.vulnclass;
  return `漏洞 #${finding.id}`;
}

// findingAgentUnavailableReason 给出"为什么不能问"的人话；可用时返回空串。
export function findingAgentUnavailableReason(
  finding: Pick<Finding, "task_id" | "inherited"> | null | undefined,
): string {
  if (!finding?.task_id) return "无所属任务，无法连接到主 Agent。";
  if (finding.inherited) return "继承漏洞只读，请到源任务提问。";
  return "";
}

function truncate(value: string, max: number): string {
  const compact = value.replace(/\s+/g, " ").trim();
  return compact.length > max ? `${compact.slice(0, max)}…` : compact;
}

/**
 * 首轮消息里带一次 @漏洞 mention，之后用户每轮都只说问题，
 * 主 Agent 也能一直锚定在同一条 finding 上（mention 会进它的上下文）。
 */
export function buildFindingAgentContextMessage(finding: Finding): string {
  const extended = finding as FindingContextFields;
  const numericId = Number(finding.id);
  const mention = mentionToken({
    kind: "finding",
    id: Number.isFinite(numericId) ? numericId : 0,
    label: truncate(findingDisplayTitle(finding), 100),
    description: truncate(finding.summary || "", 200),
  });
  const lines = [
    "用户正在漏洞详情页复现并提问。",
    mention,
    `严重等级：${finding.severity}；漏洞类型：${finding.vulnclass || "未分类"}。`,
  ];
  const summary = truncate(finding.summary || "", 300);
  if (summary) lines.push(`摘要：${summary}`);
  const entryPoint = extended.url || extended.entry_point || extended.endpoint;
  if (entryPoint) lines.push(`入口点：${truncate(entryPoint, 240)}`);
  return lines.join("\n");
}
