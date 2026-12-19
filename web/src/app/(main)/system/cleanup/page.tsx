"use client";

import * as React from "react";
import { toast } from "sonner";
import { CheckCircle2Icon, RefreshCwIcon, Trash2Icon } from "lucide-react";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import { Separator } from "@/components/ui/separator";
import { api, type CleanupItem, type CleanupReport } from "@/lib/api";
import { cn } from "@/lib/utils";

function fmtBytes(n: number): string {
  if (!n) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
}

function pct(part: number, total: number): string {
  if (!total || !part) return "0%";
  const p = (part / total) * 100;
  return p < 1 ? "<1%" : `${p.toFixed(0)}%`;
}

export default function CleanupPage() {
  const [report, setReport] = React.useState<CleanupReport | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [running, setRunning] = React.useState(false);
  const [selected, setSelected] = React.useState<Set<string>>(new Set());
  const [confirmOpen, setConfirmOpen] = React.useState(false);
  const [oneTarget, setOneTarget] = React.useState<CleanupItem | null>(null);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const r = await api.cleanupScan();
      setReport(r);
      // 任务流量默认不勾：那是每个任务的抓包证据，进来就全选等于一点删光。
        // 孤儿任务流量（任务已从库删）可以默认勾，那是纯残留；
        // 有主的（task_traffic:<id>）必须用户看着大小自己挑。
        setSelected(
          new Set(
            (r.items ?? [])
              .filter((it) => it.count > 0)
              .filter((it) => !it.key.startsWith("task_traffic:"))
              .map((it) => it.key),
          ),
        );
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "扫描失败");
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  const items = report?.items ?? [];
  const pending = items.filter((it) => it.count > 0);
  const clean = items.filter((it) => it.count === 0);

  // 可清项 = 分类本身 + 它下面每个能单独删的子项。
  // 勾分类 = 整类删；展开后勾单个子项 = 只删那一个。
  const flat = React.useMemo(() => {
    const out: { key: string; bytes: number; count: number; label: string }[] = [];
    for (const it of pending) {
      out.push({ key: it.key, bytes: it.bytes, count: it.count, label: it.label });
      for (const c of it.children ?? []) {
        out.push({ key: c.key, bytes: c.bytes, count: 1, label: `${it.label} / ${c.name}` });
      }
    }
    return out;
  }, [pending]);

  const chosen = flat.filter((it) => selected.has(it.key));
  const chosenCount = chosen.reduce((s, it) => s + it.count, 0);
  const chosenBytes = chosen.reduce((s, it) => s + it.bytes, 0);
  const totalBytes = report?.total_bytes ?? 0;
  const allSelected = pending.length > 0 && chosen.length === pending.length;

  // 勾一个 key。父子互斥：勾父清掉它的子项，勾子取消它的父项，
  // 否则同一份数据会被算两遍。
  const toggle = (key: string) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(key)) {
        next.delete(key);
        return next;
      }
      next.add(key);
      if (key.includes("#")) {
        // 勾的是子项 → 取消父项的整类勾选
        for (const k of Array.from(next)) {
          if (!k.includes("#") && key.startsWith(k + "#")) next.delete(k);
        }
      } else {
        // 勾的是父项 → 清掉它所有子项
        for (const k of Array.from(next)) {
          if (k.startsWith(key + "#")) next.delete(k);
        }
      }
      return next;
    });
  };

  const toggleAll = () => {
    setSelected(allSelected ? new Set() : new Set(pending.map((it) => it.key)));
  };

  const run = async (keys: string[]) => {
    setConfirmOpen(false);
    setOneTarget(null);
    if (keys.length === 0) return;
    setRunning(true);
    try {
      const res = await api.cleanupRun(keys);
      if (res.failed?.length) {
        toast.warning(`删除 ${res.deleted} 项，释放 ${fmtBytes(res.freed_bytes)}，${res.failed.length} 项失败`);
      } else {
        toast.success(`已清理 ${res.deleted} 项，释放 ${fmtBytes(res.freed_bytes)}`);
      }
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "清理失败");
    } finally {
      setRunning(false);
    }
  };

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h1 className="text-xl font-semibold tracking-tight">垃圾清理</h1>
          <p className="text-muted-foreground text-sm">
            回收已删除任务/对话留下的文件与超期临时目录；只删除数据库里确认无主的路径，运行中的任务不受影响。
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => void load()} disabled={loading || running}>
            <RefreshCwIcon className={cn("size-3.5", loading && "animate-spin")} />
            重新扫描
          </Button>
          <Button size="sm" onClick={() => setConfirmOpen(true)} disabled={running || chosenCount === 0}>
            <Trash2Icon className="size-3.5" />
            清理选中{chosenCount > 0 ? `（${fmtBytes(chosenBytes)}）` : ""}
          </Button>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-lg border bg-muted/30 px-3 py-2 text-sm">
        <label className="flex cursor-pointer items-center gap-2 font-medium">
          <Checkbox checked={allSelected} disabled={pending.length === 0 || running} onCheckedChange={toggleAll} />
          全选
        </label>
        <Separator orientation="vertical" className="h-4" />
        <span className="text-muted-foreground">
          可回收 <span className="text-foreground font-mono">{fmtBytes(totalBytes)}</span>
          <span className="mx-1.5">·</span>
          {report?.total_count ?? 0} 项
        </span>
        {chosenCount > 0 ? (
          <span className="text-muted-foreground">
            已选 <span className="text-foreground font-mono">{fmtBytes(chosenBytes)}</span>
            <span className="mx-1.5">·</span>
            {chosenCount} 项
          </span>
        ) : null}
        {report?.data_dir ? (
          <span className="text-muted-foreground/70 ml-auto hidden max-w-[45%] truncate font-mono text-xs lg:inline" title={report.data_dir}>
            {report.data_dir}
          </span>
        ) : null}
      </div>

      {pending.length > 0 ? (
        // 单列：每项一行。任务流量按任务分开列，一屏看完所有占用
        <div className="flex flex-col gap-2">
          {pending.map((it) => (
            <CleanupCard
              key={it.key}
              item={it}
              total={totalBytes}
              checked={selected.has(it.key)}
              selected={selected}
              disabled={running}
              onToggle={() => toggle(it.key)}
              onToggleKey={toggle}
              onDelete={() => setOneTarget(it)}
            />
          ))}
        </div>
      ) : (
        <Card>
          <CardContent className="flex flex-col items-center gap-2 py-12 text-center">
            <CheckCircle2Icon className="text-emerald-500 size-8" />
            <div className="text-sm font-medium">没有需要清理的内容</div>
            <div className="text-muted-foreground text-xs">已检查会话、对话记录、任务工作区、归档与临时目录。</div>
          </CardContent>
        </Card>
      )}

      {clean.length > 0 && pending.length > 0 ? (
        <p className="text-muted-foreground/80 text-xs">
          无残留：
          {clean.map((it, i) => (
            <span key={it.key}>
              {i > 0 ? "、" : ""}
              {it.label}
            </span>
          ))}
        </p>
      ) : null}

      <AlertDialog open={confirmOpen} onOpenChange={setConfirmOpen}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              清理 {chosenCount} 项、释放 {fmtBytes(chosenBytes)}？
            </AlertDialogTitle>
            <AlertDialogDescription>
              删除后不可恢复。将删除：
              {chosen.map((it) => `「${it.label}」${it.count} 项`).join("、")}。数据库记录不会被改动。
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction onClick={() => void run(chosen.map((it) => it.key))}>确认清理</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <AlertDialog open={!!oneTarget} onOpenChange={(o) => { if (!o) setOneTarget(null); }}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              删除「{oneTarget?.label}」{oneTarget?.count} 项（{fmtBytes(oneTarget?.bytes ?? 0)}）？
            </AlertDialogTitle>
            <AlertDialogDescription>
              {oneTarget?.hint}。删除后不可恢复，数据库记录不会被改动。
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>取消</AlertDialogCancel>
            <AlertDialogAction onClick={() => void run(oneTarget ? [oneTarget.key] : [])}>
              确认删除
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

function CleanupCard({
  item,
  total,
  checked,
  selected,
  disabled,
  onToggle,
  onToggleKey,
  onDelete,
}: {
  item: CleanupItem;
  total: number;
  checked: boolean;
  selected: Set<string>;
  disabled?: boolean;
  onToggle: () => void;
  onToggleKey: (key: string) => void;
  onDelete: () => void;
}) {
  const [open, setOpen] = React.useState(false);
  const kids = item.children ?? [];
  const hasKids = kids.length > 0;
  const chosenKids = kids.filter((c) => selected.has(c.key)).length;

  return (
    <div
      className={cn(
        "rounded-lg border transition-colors",
        checked ? "border-primary/40 bg-primary/[0.03]" : "hover:bg-muted/40",
      )}
    >
      <div className="flex items-start gap-3 px-3 py-2">
        <Checkbox checked={checked} disabled={disabled} onCheckedChange={onToggle} className="mt-1" />

        <div className="min-w-0 flex-1">
          <div className="flex items-baseline justify-between gap-3">
            <span className="truncate text-sm font-medium">{item.label}</span>
            <span className="shrink-0 text-right">
              <span className="font-mono text-sm">{fmtBytes(item.bytes)}</span>
              <span className="text-muted-foreground ml-1 text-xs">({pct(item.bytes, total)})</span>
            </span>
          </div>
          <p className="text-muted-foreground mt-0.5 line-clamp-2 text-xs">{item.hint}</p>
          <div className="text-muted-foreground/70 mt-0.5 flex items-center gap-2 text-[11px]">
            <span>{item.count} 项</span>
            {hasKids ? (
              <button
                type="button"
                onClick={() => setOpen((v) => !v)}
                className="hover:text-foreground inline-flex items-center gap-1 underline-offset-2 hover:underline"
              >
                {open ? "收起" : "展开"}
                {chosenKids > 0 ? `（已选 ${chosenKids}）` : ""}
              </button>
            ) : null}
          </div>
        </div>

        <Button
          variant="ghost"
          size="xs"
          disabled={disabled}
          onClick={onDelete}
          className="hover:text-destructive -mr-1 shrink-0"
          title="只删这一项"
        >
          <Trash2Icon className="size-3.5" />
        </Button>
      </div>

      {open && hasKids ? (
        <div className="border-t px-3 py-2 pl-11">
          <div className="max-h-64 overflow-y-auto">
            {kids.map((c) => (
              <label
                key={c.key}
                className="hover:bg-muted/60 flex cursor-pointer items-center gap-2 rounded px-1 py-1 text-xs"
              >
                <Checkbox
                  checked={selected.has(c.key)}
                  disabled={disabled}
                  onCheckedChange={() => onToggleKey(c.key)}
                />
                <span className="min-w-0 flex-1" title={c.note ? `${c.name}

${c.note}` : c.name}>
                  <span className="block truncate font-mono">{c.name}</span>
                  {c.note ? (
                    <span className="text-muted-foreground/80 block truncate text-[10px]">{c.note}</span>
                  ) : null}
                </span>
                <span className="text-muted-foreground shrink-0 font-mono">{fmtBytes(c.bytes)}</span>
              </label>
            ))}
          </div>
          {item.count > kids.length ? (
            <p className="text-muted-foreground/70 mt-1 text-[11px]">
              只列出最大的 {kids.length} 项；勾上面的分类可整类删（共 {item.count} 项）
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}
