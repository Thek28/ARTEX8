"use client";

// 清空知识库的二次确认框。
//
// 单独抽成组件是因为入口有两处（页面工具栏的「清空」、备份弹窗里的红按钮），
// 确认逻辑不该复制两遍。
//
// 为什么要求原样输入四个字：这个操作不可撤销，删的是几百条验证过的 POC。
// 一个「确定/取消」的弹窗挡不住手滑 —— 人在连续点确定的时候根本不看内容。

import * as React from "react";

import { AlertTriangleIcon, EraserIcon, Loader2Icon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";

const CONFIRM_TEXT = "清空知识库";

export function ClearKBConfirmDialog({
  open,
  onOpenChange,
  onCleared,
}: {
  open: boolean;
  onOpenChange: (v: boolean) => void;
  onCleared?: () => void;
}) {
  const [text, setText] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [total, setTotal] = React.useState<number | null>(null);

  React.useEffect(() => {
    if (!open) {
      setText("");
      return;
    }
    void api
      .kbStatus()
      .then((st) => setTotal(st.total ?? 0))
      .catch(() => setTotal(null));
  }, [open]);

  async function submit() {
    if (text !== CONFIRM_TEXT) {
      toast.error("请把确认文字原样输入：" + CONFIRM_TEXT);
      return;
    }
    setBusy(true);
    try {
      const r = await api.kbClear(text);
      toast.success(`已清空 ${r.cleared} 条`, {
        description: `正文目录 ${r.pocs_removed} 个已删 · ${r.sources_reset} 个知识源的同步游标已重置（下次同步会全量拉取）`,
      });
      onOpenChange(false);
      onCleared?.();
    } catch (e) {
      toast.error("清空失败：" + (e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base text-rose-600 dark:text-rose-400">
            <AlertTriangleIcon className="size-4" />
            清空知识库
          </DialogTitle>
          <DialogDescription className="text-[12px] leading-relaxed">
            {total !== null && total > 0 && (
              <>
                当前 <b className="text-foreground">{total}</b> 条会被全部删除，连同正文文件，
                <b className="text-foreground">不可撤销</b>。
                <br />
                <br />
              </>
            )}
            知识库本身（表结构、分类）会保留，功能仍可用。
            所有知识源的同步游标会被重置 —— 下次点同步会从对端全量拉一遍。
            <br />
            <br />
            想留后路的话，先去「备份」里点一次「立即备份」。
          </DialogDescription>
        </DialogHeader>
        <div className="grid gap-2">
          <Label htmlFor="kb-clear-input" className="text-[12px]">
            输入 <code className="rounded bg-muted px-1 text-foreground">{CONFIRM_TEXT}</code> 确认
          </Label>
          <Input
            id="kb-clear-input"
            value={text}
            placeholder={CONFIRM_TEXT}
            autoComplete="off"
            onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter" && text === CONFIRM_TEXT && !busy) void submit();
            }}
          />
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            取消
          </Button>
          <Button variant="destructive" disabled={busy || text !== CONFIRM_TEXT} onClick={() => void submit()}>
            {busy ? <Loader2Icon className="size-3.5 animate-spin" /> : <EraserIcon className="size-3.5" />}
            确认清空
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
