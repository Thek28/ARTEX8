"use client";

import * as React from "react";

import { ChevronDownIcon, CompassIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Card, CardContent } from "@/components/ui/card";
import { cn } from "@/lib/utils";
import type { Activity } from "@/lib/types";

/**
 * 进度罗盘 —— 从对话的 activity 流反推「现在打到哪一步了」。
 *
 * 为什么按工具名推：activity 只有 tool_use / tool_result / text 三种 kind，
 * 但每条都带 tool 字段。agent 领一条意图后做的事是阶段化的（先摸资产、再找入口、
 * 再拿权限、再验证、最后收口），不同阶段调用的工具集合区分度足够高。
 *
 * 不做后端改造：数据全在客户端已有的 messages 里，推错也只是显示不准，不影响执行。
 */

export interface Phase {
  key: string;
  label: string;
  hint: string;
  active: boolean;
  done: boolean;
  evidence: string[]; // 该阶段最近的几条动作摘要
}

/** 工具 → 阶段的映射。一个工具可命中多个阶段，按最先命中的算。 */
const STAGE_DEFS = [
  {
    key: "recon",
    label: "侦察",
    hint: "摸资产、端口、指纹、入口",
    tools: ["insert_assets", "add_company_scope", "graph_overview", "list_assets", "list_untested_assets"],
  },
  {
    key: "entry",
    label: "入口",
    hint: "找可利用面并确认可达",
    tools: ["record_fact", "confirm_fact", "get_task_graph", "node_detail", "get_task_node_detail"],
  },
  {
    key: "exploit",
    label: "利用",
    hint: "拿权限 / 拿数据 / 建隧道",
    tools: [
      "report_finding",
      "update_finding_report",
      "generate_webshell",
      "register_session",
      "tunnel_deploy",
      "add_credential",
      "c2_exec",
      "session_exec",
    ],
  },
  {
    key: "verify",
    label: "验证",
    hint: "复现、反证、去误报",
    tools: [
      "record_finding_check_result",
      "record_finding_retest_result",
      "get_finding_check_context",
      "get_finding_retest_context",
    ],
  },
  {
    key: "wrap",
    label: "收口",
    hint: "证明目标 / 出报告",
    tools: ["prove_goal", "goal_met", "stage_share"],
  },
] as const;

const TOOL2STAGE = (() => {
  const m = new Map<string, string>();
  for (const d of STAGE_DEFS) for (const t of d.tools) m.set(t, d.key);
  return m;
})();

/** 从 activity 流算出各阶段状态。没有可识别动作时返回空数组（组件不渲染）。 */
export function computePhases(activities: Activity[]): Phase[] {
  const byKey = new Map<string, string[]>();
  for (const a of activities) {
    if (a.kind !== "tool_use" && a.kind !== "tool_result") continue;
    const stage = a.tool ? TOOL2STAGE.get(a.tool) : undefined;
    if (!stage) continue;
    const text = (a.summary || a.tool || "").trim();
    if (!text) continue;
    const list = byKey.get(stage) ?? [];
    // 同一条动作重复出现时只留一次，避免"最近动作"被刷屏
    if (list[list.length - 1] !== text) list.push(text);
    byKey.set(stage, list);
  }

  const touched = STAGE_DEFS.filter((d) => (byKey.get(d.key)?.length ?? 0) > 0);
  if (touched.length === 0) return [];

  const activeKey = touched[touched.length - 1].key;
  return STAGE_DEFS.map((d) => {
    const ev = byKey.get(d.key) ?? [];
    const hit = ev.length > 0;
    return {
      key: d.key,
      label: d.label,
      hint: d.hint,
      active: d.key === activeKey,
      done: hit && d.key !== activeKey,
      evidence: ev.slice(-3),
    };
  });
}

export function ProgressCompass({
  activities,
  status,
  defaultOpen = true,
}: {
  activities: Activity[];
  status?: string;
  defaultOpen?: boolean;
}) {
  const phases = React.useMemo(() => computePhases(activities), [activities]);
  const [open, setOpen] = React.useState(defaultOpen);
  if (phases.length === 0) return null;

  const active = phases.find((p) => p.active);
  const last = active?.evidence[active.evidence.length - 1];

  return (
    <Card className="bg-card/95 shadow-none">
      <CardContent className="p-3">
        <div className="mb-2 flex items-center gap-2">
          <CompassIcon className="size-4 text-primary" />
          <span className="text-sm font-medium">进度罗盘</span>
          {status && <span className="text-muted-foreground truncate text-xs">{status}</span>}
          <button
            type="button"
            className="text-muted-foreground ml-auto text-xs underline"
            onClick={() => setOpen((v) => !v)}
          >
            {open ? "收起" : "展开"}
          </button>
        </div>
        {open && (
          <>
            <div className="flex flex-wrap items-center gap-1">
              {phases.map((p, i) => (
                <React.Fragment key={p.key}>
                  <Badge
                    variant={p.active ? "default" : p.done ? "secondary" : "outline"}
                    className={cn("text-[11px]", p.active && "animate-pulse")}
                    title={p.evidence.length ? p.evidence.join(" / ") : p.hint}
                  >
                    {p.done ? "✓ " : ""}
                    {p.label}
                  </Badge>
                  {i < phases.length - 1 && (
                    <span className="text-muted-foreground text-xs">›</span>
                  )}
                </React.Fragment>
              ))}
            </div>
            {last && (
              <p className="text-muted-foreground mt-2 truncate text-xs" title={last}>
                最近动作：{last}
              </p>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
}
