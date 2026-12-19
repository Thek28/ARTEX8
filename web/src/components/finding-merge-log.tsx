"use client";

import * as React from "react";

import { GitMergeIcon, ChevronDownIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { cn } from "@/lib/utils";

/**
 * 解析 evidence 里的「合并段落」。
 *
 * 后端合并同一漏洞的多次上报时，不动 evidence 正文，而是在尾部追加带来源标记的段落：
 *
 *   \n\n--- [新证据] 合并于 2026-10-27T00:30:00Z, intent #12, by worker ---\n<正文>
 *   \n\n--- [原摘要] 合并于 …, intent #34, by worker, 本次 vulnclass 原文 "SQL Injection" ---\n<旧摘要>
 *
 * 格式见 db/finding_merge.go 的 appendMergeSegment。这里只做展示解析，不改数据。
 */

export interface MergeSegment {
  label: string; // 新证据 / 原摘要
  at: string; // 合并时间（原样字符串）
  intentID: string; // #12（可空）
  worker: string; // 上报的 worker（可空）
  note: string; // vulnclass 漂移等附加说明（可空）
  body: string;
}

const SEG_RE = /\n\n--- \[([^\]]+)\] 合并于 ([^,\n]+)([^\n]*?) ---\n/g;

export function parseMergeSegments(evidence: string): { main: string; segs: MergeSegment[] } {
  if (!evidence) return { main: "", segs: [] };
  const marks: { start: number; end: number; label: string; at: string; tail: string }[] = [];
  SEG_RE.lastIndex = 0;
  let m: RegExpExecArray | null;
  while ((m = SEG_RE.exec(evidence)) !== null) {
    marks.push({
      start: m.index,
      end: m.index + m[0].length,
      label: m[1],
      at: m[2].trim(),
      tail: (m[3] || "").trim(),
    });
  }
  if (marks.length === 0) return { main: evidence, segs: [] };

  const main = evidence.slice(0, marks[0].start).trimEnd();
  const segs: MergeSegment[] = marks.map((mk, i) => {
    const bodyEnd = i + 1 < marks.length ? marks[i + 1].start : evidence.length;
    const body = evidence.slice(mk.end, bodyEnd).trim();
    const intent = /intent\s*#(\d+)/.exec(mk.tail)?.[1] ?? "";
    const worker = /by\s+([^,]+)/.exec(mk.tail)?.[1]?.trim() ?? "";
    // tail 里除 intent / by 之外的剩余部分当作附加说明（如 vulnclass 漂移）
    const note = mk.tail
      .replace(/intent\s*#\d+/g, "")
      .replace(/by\s+[^,]+/g, "")
      .replace(/^[,\s]+|[,\s]+$/g, "")
      .trim();
    return { label: mk.label, at: mk.at, intentID: intent, worker, note, body };
  });
  return { main, segs };
}

/** 合并次数徽标：0 次时不渲染。 */
export function MergeBadge({ evidence }: { evidence: string }) {
  const { segs } = React.useMemo(() => parseMergeSegments(evidence), [evidence]);
  if (segs.length === 0) return null;
  return (
    <Badge variant="secondary" className="gap-1 px-1.5 py-0 text-[10px]">
      <GitMergeIcon className="size-2.5" />
      合并 ×{segs.length}
    </Badge>
  );
}

/** 合并记录台账：谁、什么时候、把什么合并进来的。 */
export function FindingMergeLog({ evidence }: { evidence: string }) {
  const { segs } = React.useMemo(() => parseMergeSegments(evidence), [evidence]);
  if (segs.length === 0) return null;

  return (
    <Card>
      <CardHeader className="pb-0">
        <CardTitle className="flex items-center gap-1.5 text-sm">
          <GitMergeIcon className="size-3.5 text-muted-foreground" />
          合并记录
          <span className="text-muted-foreground text-[11px] font-normal">
            同一资产 + 同一漏洞类的 {segs.length} 次上报已合并到本条，原始证据保留在下方
          </span>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-1.5">
        {segs.map((s, i) => (
          <SegmentRow key={`${s.at}-${s.label}-${i}`} seg={s} index={i + 1} />
        ))}
      </CardContent>
    </Card>
  );
}

function SegmentRow({ seg, index }: { seg: MergeSegment; index: number }) {
  const [open, setOpen] = React.useState(false);
  return (
    <Collapsible open={open} onOpenChange={setOpen}>
      <div className="rounded-md border">
        <CollapsibleTrigger className="flex w-full items-center gap-2 px-2.5 py-1.5 text-left text-xs hover:bg-muted/50">
          <span className="text-muted-foreground font-mono text-[10px]">#{index}</span>
          <Badge variant="outline" className="px-1 py-0 text-[10px]">
            {seg.label}
          </Badge>
          <span className="text-muted-foreground">{seg.at}</span>
          {seg.intentID && (
            <span className="text-muted-foreground font-mono text-[10px]">intent #{seg.intentID}</span>
          )}
          {seg.worker && <span className="text-muted-foreground text-[10px]">by {seg.worker}</span>}
          {seg.note && (
            <span className="text-muted-foreground/70 truncate text-[10px]" title={seg.note}>
              {seg.note}
            </span>
          )}
          <ChevronDownIcon
            className={cn("ml-auto size-3 shrink-0 transition-transform", open && "rotate-180")}
          />
        </CollapsibleTrigger>
        <CollapsibleContent>
          <pre className="max-h-[32vh] overflow-auto border-t bg-muted/40 px-2.5 py-2 font-mono text-[11px] whitespace-pre-wrap">
            {seg.body || "（无正文）"}
          </pre>
        </CollapsibleContent>
      </div>
    </Collapsible>
  );
}
