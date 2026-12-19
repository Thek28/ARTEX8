"use client";

// 图谱 tab：攻击图 + 探索图两个视图。
//
// 默认进「探索图」—— 这个页面原本的默认视图，2026-12-10 改回（此前被改成攻击图）。
//   探索图     过程视图（意图派生了什么事实），看"怎么想到的"
//   攻击图     按攻击阶段分列（入口→服务→漏洞→立足点），橙色高亮最优 RCE 路径
//
// 数据每 20 秒刷新一次，但拿到的数据没变化时不重建图（避免拖动时被轮询打断）。

import * as React from "react";
import { ChevronDownIcon, GitBranchIcon, NetworkIcon, TargetIcon } from "lucide-react";

import { AttackGraphView } from "@/components/attack-graph";
import { ExplorationGraph } from "@/components/exploration-graph";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { AttackGraphData, AttackPath, Edge, TaskNode } from "@/lib/types";

const TYPE_LABEL: Record<string, string> = {
  target: "目标",
  info: "信息",
  service: "服务",
  danger: "危险点",
  vuln: "漏洞",
  credential: "凭据",
  foothold: "立足点",
  goal: "终点",
};

// 终点优先级 → 人话。这是全图最重要的一个数字，必须解释清楚。
const PRIORITY_HINT: Record<number, string> = {
  0: "未找到终点",
  1: "普通立足点",
  2: "存在 RCE 候选（未验证）",
  3: "已验证可收口漏洞 / 已有立足点",
  4: "已拿到 shell 目标达成",
};

export function GraphTab({ taskId }: { taskId: string }) {
  // 2026-12-10：默认视图由「攻击图」改回「探索图」（用户要求）。
  // 攻击图仍可一键切换：探索链路 → 攻击图。
  const [mode, setMode] = React.useState<"attack" | "explore">("explore");
  // 演示内网横向：历史任务里还没有真实的 PIVOTS_TO 边，
  // 打开这个开关让后端注入一条，用来验证紫色虚线画得对不对。
  const [demoPivot, setDemoPivot] = React.useState(false);
  // 只看攻击链（默认开）：144 个节点全展开读不了，聚焦路径 + 邻居才看得出"怎么打穿的"
  const [focusOnly, setFocusOnly] = React.useState(true);

  // 攻击图数据
  const [attack, setAttack] = React.useState<AttackGraphData | null>(null);
  const [path, setPath] = React.useState<AttackPath | null>(null);
  const [loading, setLoading] = React.useState(true);

  // 探索图数据（切到该视图才加载）
  const [nodes, setNodes] = React.useState<TaskNode[]>([]);
  const [edges, setEdges] = React.useState<Edge[]>([]);

  const sigRef = React.useRef("");
  const exploreSigRef = React.useRef("");

  React.useEffect(() => {
    let cancelled = false;
    sigRef.current = "";
    exploreSigRef.current = "";

    const loadAttack = () => {
      Promise.all([
        api.attackGraph(taskId, demoPivot).catch(() => null),
        api.attackPath(taskId).catch(() => null),
      ]).then(([g, p]) => {
        if (cancelled) return;
        const sig = JSON.stringify([
          (g?.nodes ?? []).map((n) => [n.id, n.attack_type, n.label]),
          (g?.edges ?? []).map((e) => [e.src, e.dst, e.on_path, e.weight]),
          p?.found,
          p?.path,
        ]);
        if (sig === sigRef.current) {
          setLoading(false);
          return;
        }
        sigRef.current = sig;
        setAttack(g);
        setPath(p);
        setLoading(false);
      });
    };

    const loadExplore = () => {
      api
        .explorationGraph(taskId)
        .then((g) => {
          if (cancelled) return;
          const ns = g.nodes ?? [];
          const es = g.edges ?? [];
          const sig = JSON.stringify([
            ns.map((n) => [n.id, n.type, n.state, n.priority]),
            es.map((e) => [e.src, e.dst, e.rel]),
          ]);
          if (sig === exploreSigRef.current) return;
          exploreSigRef.current = sig;
          setNodes(ns);
          setEdges(es);
        })
        .catch(() => {
          /* keep last good */
        });
    };

    loadAttack();
    const t1 = setInterval(loadAttack, 20000);
    return () => {
      cancelled = true;
      clearInterval(t1);
    };
  }, [taskId, demoPivot]);

  React.useEffect(() => {
    if (mode !== "explore") return;
    let cancelled = false;
    const load = () => {
      if (cancelled) return;
      api
        .explorationGraph(taskId)
        .then((g) => {
          if (cancelled) return;
          setNodes(g.nodes ?? []);
          setEdges(g.edges ?? []);
        })
        .catch(() => {});
    };
    load();
    const timer = setInterval(load, 20000);
    return () => {
      cancelled = true;
      clearInterval(timer);
    };
  }, [mode, taskId]);

  const pathIds = React.useMemo(
    () => new Set<number>(path?.path ?? []),
    [path],
  );

  return (
    <div className="flex flex-col gap-3">
      {/* 工具条：视图切换 + 攻击链摘要 */}
      <div className="flex flex-wrap items-center gap-2">
        <div className="flex rounded-md border border-border p-0.5">
          <Button
            size="sm"
            variant={mode === "explore" ? "secondary" : "ghost"}
            className="h-7 gap-1.5 px-2.5 text-xs"
            onClick={() => setMode("explore")}
          >
            <NetworkIcon className="size-3.5" />
            探索图
          </Button>
          <Button
            size="sm"
            variant={mode === "attack" ? "secondary" : "ghost"}
            className="h-7 gap-1.5 px-2.5 text-xs"
            onClick={() => setMode("attack")}
          >
            <TargetIcon className="size-3.5" />
            攻击图
          </Button>
        </div>

        {mode === "attack" && path && (
          <AttrackSummary path={path} />
        )}

        {mode === "attack" && (
          <div className="ml-auto flex items-center gap-3">
            <label className="flex cursor-pointer items-center gap-1.5 text-[11px] text-muted-foreground">
              <input
                type="checkbox"
                checked={focusOnly}
                onChange={(e) => setFocusOnly(e.target.checked)}
                className="size-3.5"
              />
              只看攻击链
            </label>
            <label className="flex cursor-pointer items-center gap-1.5 text-[11px] text-muted-foreground">
              <input
                type="checkbox"
                checked={demoPivot}
                onChange={(e) => setDemoPivot(e.target.checked)}
                className="size-3.5"
              />
              演示内网横向
            </label>
          </div>
        )}
      </div>

      {/* 图 */}
      <Card>
        <CardContent className="p-0">
          {mode === "attack" ? (
            loading && !attack ? (
              <div className="flex h-[72vh] items-center justify-center text-sm text-muted-foreground">
                正在构建攻击图…
              </div>
            ) : !attack || (attack.nodes ?? []).filter((n) => n.attack_type).length === 0 ? (
              <EmptyHint />
            ) : (
              <AttackGraphView data={attack} pathIds={pathIds} focusOnly={focusOnly} className="h-[72vh]" />
            )
          ) : (
            <ExplorationGraph nodes={nodes} edges={edges} className="h-[72vh]" />
          )}
        </CardContent>
      </Card>

      {/* 攻击链明细（只在攻击图视图下显示） */}
      {mode === "attack" && path?.found && (path.steps?.length ?? 0) > 0 && (
        <Card>
          <CardContent className="p-4">
            <div className="mb-3 flex items-center gap-2 text-xs font-medium text-muted-foreground">
              <GitBranchIcon className="size-3.5" />
              攻击链（入口 → 收口）
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {path.steps.map((s, i) => (
                <React.Fragment key={s.id}>
                  {i > 0 && <ChevronDownIcon className="size-3.5 rotate-[-90deg] text-muted-foreground" />}
                  <div className="flex min-w-0 items-center gap-1.5 rounded-md border border-border bg-muted/30 px-2 py-1">
                    <span className="text-[10px] font-medium text-muted-foreground">
                      {TYPE_LABEL[s.attack_type] ?? s.attack_type}
                    </span>
                    <span className="max-w-[260px] truncate text-xs" title={s.label}>
                      {s.label}
                    </span>
                  </div>
                </React.Fragment>
              ))}
            </div>
          </CardContent>
        </Card>
      )}
    </div>
  );
}

// 攻击链摘要：跳数 / 概率 / 终点优先级 —— 三个数字说明"这条链有多靠谱"。
function AttrackSummary({ path }: { path: AttackPath }) {
  if (!path.found) {
    return (
      <div className="flex items-center gap-2 text-xs text-muted-foreground">
        <Badge variant="outline" className="text-[10px]">
          未找到攻击链
        </Badge>
        <span className="max-w-[420px] truncate" title={path.reason}>
          {path.reason || "还没有从入口到 RCE/立足点的可达路径"}
        </span>
      </div>
    );
  }
  return (
    <div className="flex flex-wrap items-center gap-2 text-xs">
      <Badge variant="outline" className="border-[#cf3f42]/40 text-[10px] text-[#cf3f42]">
        RCE 链
      </Badge>
      <span className="text-muted-foreground">
        {path.hops} 跳 · 概率 {(path.likelihood * 100).toFixed(0)}%
      </span>
      <Badge variant="secondary" className="text-[10px]" title={PRIORITY_HINT[path.terminal_priority]}>
        终点 {PRIORITY_HINT[path.terminal_priority] ?? `优先级 ${path.terminal_priority}`}
      </Badge>
      <span className="text-muted-foreground">
        {path.node_count} 节点 / {path.edge_count} 边
      </span>
    </div>
  );
}

function EmptyHint() {
  return (
    <div className="flex h-[72vh] flex-col items-center justify-center gap-2 text-sm text-muted-foreground">
      <TargetIcon className="size-8 opacity-30" />
      <div>这张图还没有可归类的攻击节点</div>
      <div className="text-xs opacity-70">
        跑出一些端口、接口、漏洞之后回来，这里会按「入口 → 漏洞 → 立足点」分列展开
      </div>
    </div>
  );
}
