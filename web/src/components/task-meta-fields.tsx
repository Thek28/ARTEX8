"use client";

import * as React from "react";

import { PencilIcon, SlidersHorizontalIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
} from "@/components/ui/popover";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import {
  clampRemark,
  DEFAULT_GLOBAL_WORKERS,
  globalWorkersValue,
  remarkLength,
  TASK_REMARK_MAX,
  TASK_WORKER_COUNT_MAX,
  taskRemark,
  taskWorkerCount,
  workerCountLabel,
} from "@/lib/task-meta";
import type { Task } from "@/lib/types";

// TaskRemarkEditor 是任务详情页头部的备注编辑器，交互沿用任务列表里「任务名」的
// 内联编辑（hover 出铅笔 → 点开变输入框 → 失焦保存 / Esc 取消），区别是备注允许多行，
// 所以用 textarea：Enter 换行、Ctrl/⌘+Enter 保存、Esc 取消，右下角常驻 N/2000。
export function TaskRemarkEditor({ task, onSaved }: { task: Task; onSaved: () => void }) {
  const saved = taskRemark(task);
  const [editing, setEditing] = React.useState(false);
  const [draft, setDraft] = React.useState(saved);
  const [saving, setSaving] = React.useState(false);
  const areaRef = React.useRef<HTMLTextAreaElement>(null);
  const cancelOnBlurRef = React.useRef(false);

  React.useEffect(() => {
    if (!editing) setDraft(saved);
  }, [editing, saved]);

  const startEditing = () => {
    setDraft(saved);
    setEditing(true);
  };

  async function finishEditing() {
    if (cancelOnBlurRef.current) {
      cancelOnBlurRef.current = false;
      setDraft(saved);
      setEditing(false);
      return;
    }

    const next = draft.trim();
    if (next === saved) {
      setEditing(false);
      return;
    }

    setSaving(true);
    try {
      await api.updateTaskMetadata(task.id, { remark: next });
      setEditing(false);
      toast.success(next ? "备注已保存" : "备注已清空");
      onSaved();
    } catch (error) {
      // 保存失败留在编辑态并回焦，避免用户刚敲的内容随着失焦一起消失。
      toast.error(`备注保存失败：${(error as Error).message}`);
      requestAnimationFrame(() => areaRef.current?.focus());
    } finally {
      setSaving(false);
    }
  }

  if (editing) {
    return (
      <div className="grid gap-1">
        <Textarea
          ref={areaRef}
          value={draft}
          rows={3}
          autoFocus
          disabled={saving}
          aria-label={`任务 #${task.id} 备注`}
          placeholder="例如：只测外网，别动内网"
          className="max-h-40 min-h-16 text-xs"
          onChange={(event) => setDraft(clampRemark(event.target.value))}
          onFocus={(event) => {
            const end = event.currentTarget.value.length;
            event.currentTarget.setSelectionRange(end, end);
          }}
          onBlur={() => void finishEditing()}
          onKeyDown={(event) => {
            if (event.key === "Escape") {
              event.preventDefault();
              cancelOnBlurRef.current = true;
              event.currentTarget.blur();
              return;
            }
            if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
              event.preventDefault();
              event.currentTarget.blur();
            }
          }}
        />
        <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
          <span>{saving ? "保存中…" : "Ctrl/⌘ + Enter 保存 · Esc 取消"}</span>
          <span className="tabular-nums">
            {remarkLength(draft)}/{TASK_REMARK_MAX}
          </span>
        </div>
      </div>
    );
  }

  return (
    <div className="group/remark flex min-w-0 items-start gap-1">
      {saved ? (
        <>
          <span className="mt-px shrink-0 text-[11px] text-muted-foreground/60">备注</span>
          <p className="line-clamp-2 min-w-0 flex-1 text-xs text-muted-foreground" title={saved}>
            {saved}
          </p>
        </>
      ) : (
        <button
          type="button"
          className="min-w-0 truncate rounded-sm text-left text-xs text-muted-foreground/70 transition-colors hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={startEditing}
        >
          + 添加备注
        </button>
      )}
      {saved && (
        <Button
          type="button"
          variant="ghost"
          size="icon-xs"
          className="shrink-0 transition-opacity [@media(hover:hover)]:opacity-0 [@media(hover:hover)]:group-focus-within/remark:opacity-100 [@media(hover:hover)]:group-hover/remark:opacity-100"
          aria-label={`编辑任务 #${task.id} 备注`}
          title="编辑备注"
          onClick={startEditing}
        >
          <PencilIcon />
        </Button>
      )}
    </div>
  );
}

// TaskWorkerCountControl 是任务详情页头部的「本任务并发数」入口：0 = 跟全局设置，
// 1-64 = 本任务单独开这么多 worker（后端 engine 在下一次启动 worker 池时读取）。
export function TaskWorkerCountControl({ task, onSaved }: { task: Task; onSaved: () => void }) {
  const count = taskWorkerCount(task);
  const [globalWorkers, setGlobalWorkers] = React.useState(DEFAULT_GLOBAL_WORKERS);
  const [open, setOpen] = React.useState(false);
  const [draft, setDraft] = React.useState(String(count));
  const [saving, setSaving] = React.useState(false);

  React.useEffect(() => {
    let alive = true;
    api
      .settings()
      .then((settings) => {
        if (alive) setGlobalWorkers(globalWorkersValue(settings.workers));
      })
      .catch(() => {
        // 读不到全局值就按默认 3 展示，不影响本任务并发数的编辑。
      });
    return () => {
      alive = false;
    };
  }, []);

  React.useEffect(() => {
    if (!open) setDraft(String(count));
  }, [open, count]);

  const label = workerCountLabel(count, globalWorkers);

  async function save() {
    const raw = draft.trim();
    const next = raw === "" ? 0 : Number(raw);
    if (!Number.isInteger(next) || next < 0 || next > TASK_WORKER_COUNT_MAX) {
      toast.error(`并发数须在 0-${TASK_WORKER_COUNT_MAX} 之间（0 = 跟随全局）`);
      return;
    }
    setSaving(true);
    try {
      if (next !== count) {
        await api.updateTaskMetadata(task.id, { worker_count: next });
        onSaved();
        toast.success(next > 0 ? `本任务并发数已设为 ${next}` : "已改回跟随全局并发数");
      }
      setOpen(false);
    } catch (error) {
      toast.error(`并发数保存失败：${(error as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button size="sm" variant="outline" aria-label="查看或设置本任务并发数" title={`本任务并发：${label}`}>
          <SlidersHorizontalIcon data-icon="inline-start" />
          <span className="hidden max-w-32 truncate lg:inline">
            并发 {count > 0 ? count : `跟随全局（${globalWorkers}）`}
          </span>
        </Button>
      </PopoverTrigger>
      <PopoverContent align="start" className="w-[min(24rem,calc(100vw-2rem))] gap-4 p-4">
        <PopoverHeader>
          <PopoverTitle>本任务并发数</PopoverTitle>
          <PopoverDescription>0 = 跟随全局设置；大于 0 = 本任务单独开这么多 worker，下次启动生效。</PopoverDescription>
        </PopoverHeader>
        <div className="grid gap-2">
          <div className="flex items-center gap-2">
            <Input
              id={`task-worker-count-${task.id}`}
              type="number"
              min={0}
              max={TASK_WORKER_COUNT_MAX}
              step={1}
              inputMode="numeric"
              className="h-8 w-24"
              value={draft}
              disabled={saving}
              aria-label={`任务 #${task.id} 并发数`}
              onChange={(event) => setDraft(event.target.value)}
            />
            <span className="text-xs text-muted-foreground">当前：{label}</span>
          </div>
          <p className="text-muted-foreground text-xs">
            全局并发数在「系统 → 系统配置 → 工作并发」里改，这里只覆盖本任务。
          </p>
        </div>
        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" size="sm" disabled={saving} onClick={() => setOpen(false)}>
            取消
          </Button>
          <Button type="button" size="sm" disabled={saving} onClick={() => void save()}>
            {saving && <Spinner data-icon="inline-start" />}
            保存
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}
