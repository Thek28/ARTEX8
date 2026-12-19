"use client";

import * as React from "react";
import { ChevronDownIcon, ChevronRightIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import type { FindingTrafficBinding, Reproduction } from "@/lib/types";

// 结构化复现步骤。
//
// 为什么要有它：原来只有一段 evidence 长文本，客户拿到报告得自己从文字里猜
// 复现顺序。结构化之后每一步能单独展开，直接看到该步的请求与响应。
//
// 老漏洞没有 reproduction（NULL），这时整个卡片不渲染，详情页照旧显示 evidence。

function isUsable(rep: Reproduction | undefined | null): rep is Reproduction {
  return !!rep && Array.isArray(rep.steps) && rep.steps.length > 0;
}

export function FindingReproduction({ reproduction, bindings }: { reproduction?: Reproduction; bindings?: FindingTrafficBinding[] }) {
  const [openSteps, setOpenSteps] = React.useState<Set<number>>(new Set());

  // snapshot_id → binding：让步骤里的流量 ID 能反查到原始请求/响应。
  const bySnapshot = React.useMemo(() => {
    const m = new Map<string, FindingTrafficBinding>();
    for (const b of bindings ?? []) m.set(b.snapshot_id, b);
    return m;
  }, [bindings]);

  if (!isUsable(reproduction)) return null;
  const steps = reproduction.steps ?? [];

  const toggle = (i: number) => {
    setOpenSteps((cur) => {
      const next = new Set(cur);
      if (next.has(i)) next.delete(i);
      else next.add(i);
      return next;
    });
  };

  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-sm">
          复现步骤
          <Badge variant="outline" className="text-xs font-normal">
            {steps.length} 步
          </Badge>
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-3">
        {reproduction.entry_point && (
          <div className="grid gap-1">
            <span className="text-muted-foreground text-xs">入口</span>
            <code className="bg-muted rounded px-2 py-1 font-mono text-xs break-all">
              {reproduction.entry_point}
            </code>
          </div>
        )}

        {reproduction.prerequisites && reproduction.prerequisites.length > 0 && (
          <div className="grid gap-1">
            <span className="text-muted-foreground text-xs">前置条件</span>
            <ul className="list-inside list-disc space-y-0.5 text-xs">
              {reproduction.prerequisites.map((p, i) => (
                // biome-ignore lint/suspicious/noArrayIndexKey: 前置条件是纯文本，顺序即身份
                <li key={i}>{p}</li>
              ))}
            </ul>
          </div>
        )}

        <ol className="space-y-1.5">
          {steps.map((step, i) => {
            const open = openSteps.has(i);
            const hasDetail = !!(step.response || step.expected || step.proves || step.traffic_ids?.length);
            return (
              <li key={i} className="rounded-md border">
                <button
                  type="button"
                  className="hover:bg-accent/50 flex w-full items-start gap-2 rounded-md px-2.5 py-2 text-left transition-colors"
                  onClick={() => hasDetail && toggle(i)}
                  aria-expanded={hasDetail ? open : undefined}
                >
                  {hasDetail ? (
                    open ? (
                      <ChevronDownIcon className="mt-0.5 size-3.5 shrink-0" />
                    ) : (
                      <ChevronRightIcon className="mt-0.5 size-3.5 shrink-0" />
                    )
                  ) : (
                    <span className="mt-0.5 size-3.5 shrink-0" />
                  )}
                  <span className="min-w-0 flex-1">
                    <span className="mr-2 font-mono text-xs text-muted-foreground">{i + 1}.</span>
                    <span className="font-mono text-xs break-all">{step.request}</span>
                    {step.proves && !open && (
                      <span className="text-muted-foreground mt-0.5 block text-xs">→ {step.proves}</span>
                    )}
                  </span>
                  {step.traffic_ids && step.traffic_ids.length > 0 && (
                    <Badge variant="secondary" className="shrink-0 text-[10px] font-normal">
                      流量 {step.traffic_ids.length}
                    </Badge>
                  )}
                </button>
                {open && hasDetail && (
                  <div className="space-y-2 px-2.5 pb-2.5 pl-8">
                    {step.response && (
                      <div className="grid gap-1">
                        <span className="text-muted-foreground text-xs">响应</span>
                        <pre className="max-h-56 overflow-auto rounded bg-muted px-2 py-1.5 font-mono text-xs whitespace-pre-wrap">
                          {step.response}
                        </pre>
                      </div>
                    )}
                    {step.expected && (
                      <div className="grid gap-1">
                        <span className="text-muted-foreground text-xs">预期</span>
                        <p className="text-xs">{step.expected}</p>
                      </div>
                    )}
                    {step.proves && (
                      <div className="grid gap-1">
                        <span className="text-muted-foreground text-xs">这一步证明</span>
                        <p className="text-xs">{step.proves}</p>
                      </div>
                    )}
                    {step.traffic_ids && step.traffic_ids.length > 0 && (
                      <div className="grid gap-1">
                        <span className="text-muted-foreground text-xs">绑定流量</span>
                        <div className="flex flex-wrap gap-1">
                          {step.traffic_ids.map((tid) => {
                            const b = bySnapshot.get(tid);
                            if (!b) {
                              return (
                                <code key={tid} className="bg-muted rounded px-1.5 py-0.5 font-mono text-[10px]" title={`未找到快照 ${tid}`}>
                                  {tid}
                                </code>
                              );
                            }
                            return (
                              <details key={tid} className="w-full rounded border border-border/60">
                                <summary className="hover:bg-accent/40 cursor-pointer rounded px-1.5 py-0.5 font-mono text-[10px] select-none">
                                  {b.snapshot?.method ?? "REQ"} {b.snapshot?.url ?? tid}
                                  <span className="text-muted-foreground ml-1">（{b.role}，点击展开原始包）</span>
                                </summary>
                                <div className="space-y-1.5 border-t px-2 py-1.5">
                                  {b.snapshot?.req_head && (
                                    <div className="grid gap-0.5">
                                      <span className="text-muted-foreground text-[10px]">请求（{b.snapshot.req_len} B）</span>
                                      <pre className="bg-muted max-h-40 overflow-auto rounded p-1.5 font-mono text-[10px] whitespace-pre-wrap">
                                        {b.snapshot.req_head}
                                      </pre>
                                    </div>
                                  )}
                                  {b.snapshot?.resp_head && (
                                    <div className="grid gap-0.5">
                                      <span className="text-muted-foreground text-[10px]">响应（{b.snapshot.resp_len} B）</span>
                                      <pre className="bg-muted max-h-40 overflow-auto rounded p-1.5 font-mono text-[10px] whitespace-pre-wrap">
                                        {b.snapshot.resp_head}
                                      </pre>
                                    </div>
                                  )}
                                  {b.note && <p className="text-muted-foreground text-[10px]">{b.note}</p>}
                                </div>
                              </details>
                            );
                          })}
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </li>
            );
          })}
        </ol>

        {reproduction.provenance && (
          <p className="text-muted-foreground border-t pt-2 text-xs">来源：{reproduction.provenance}</p>
        )}
      </CardContent>
    </Card>
  );
}
