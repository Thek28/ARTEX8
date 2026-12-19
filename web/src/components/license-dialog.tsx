"use client";

import { useCallback, useEffect, useState } from "react";

import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { api } from "@/lib/api";

// LicenseStatus 与服务端 server.LicenseState 对应。
type LicenseStatus = {
  active: boolean;
  client?: string;
  machine: string;
  mac?: string;
  reason?: string;
};

/**
 * LicenseDialog 是「未激活」时的唯一入口。
 *
 * 触发方式：api.ts 在收到 403 时广播 artex:license-required，这里接住弹窗。
 * 这样所有创建任务的调用点（快速开始、批量添加、模板、agent 自动派生）都不必
 * 各自处理，新增入口也不会漏掉弹窗。
 *
 * 激活成功后广播 artex:license-activated，页面可以据此重试刚才失败的操作。
 */
export function LicenseDialog() {
  const [open, setOpen] = useState(false);
  const [status, setStatus] = useState<LicenseStatus | null>(null);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    const onRequired = () => {
      setErr("");
      setOpen(true);
    };
    window.addEventListener("artex:license-required", onRequired);
    return () => window.removeEventListener("artex:license-required", onRequired);
  }, []);

  // 每次打开重新拉一次：机器码不会变，但 reason 会随授权状态变。
  useEffect(() => {
    if (!open) return;
    let alive = true;
    api
      .licenseStatus()
      .then((s) => alive && setStatus(s))
      .catch(() => alive && setStatus(null));
    return () => {
      alive = false;
    };
  }, [open]);

  const copyMachine = useCallback(async () => {
    if (!status?.machine) return;
    try {
      await navigator.clipboard.writeText(status.machine);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // 剪贴板被拒（非 https / 无权限）时用户还能手选复制，不打扰。
    }
  }, [status?.machine]);

  const activate = useCallback(async () => {
    const v = code.trim();
    if (!v || busy) return;
    setBusy(true);
    setErr("");
    try {
      const next = await api.licenseActivate(v);
      setStatus(next);
      if (next.active) {
        setCode("");
        setOpen(false);
        window.dispatchEvent(new CustomEvent("artex:license-activated"));
      } else {
        setErr(next.reason || "激活失败");
      }
    } catch (e) {
      setErr(e instanceof Error ? e.message : "激活失败");
    } finally {
      setBusy(false);
    }
  }, [code, busy]);

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent className="gap-0 p-0 sm:max-w-md">
        <DialogHeader className="border-b px-6 py-4">
          <DialogTitle className="text-base">需要激活</DialogTitle>
        </DialogHeader>

        <div className="space-y-4 px-6 py-5">
          <p className="text-sm text-muted-foreground">
            创建任务需要授权码。把下面的机器码发给@alaowei 换回你的授权码。
          </p>

          <div className="space-y-1.5">
            <div className="text-xs font-medium text-muted-foreground">本机机器码</div>
            <div className="flex items-center gap-2">
              <code className="min-w-0 flex-1 truncate rounded-md border bg-muted/40 px-3 py-2 font-mono text-sm tracking-wider">
                {status?.machine || "读取中…"}
              </code>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={copyMachine}
                disabled={!status?.machine}
              >
                {copied ? "已复制" : "复制"}
              </Button>
            </div>
          </div>

          <div className="space-y-1.5">
            <div className="text-xs font-medium text-muted-foreground">授权码</div>
            <Input
              value={code}
              onChange={(e) => setCode(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void activate();
              }}
              placeholder="ARTEX-…"
              autoComplete="off"
              spellCheck={false}
              className="font-mono text-sm"
            />
          </div>

          {err ? <p className="text-sm text-destructive">{err}</p> : null}
        </div>

        <div className="flex items-center justify-end gap-2 border-t px-6 py-4">
          <Button type="button" variant="ghost" onClick={() => setOpen(false)} disabled={busy}>
            稍后
          </Button>
          <Button type="button" onClick={() => void activate()} disabled={busy || !code.trim()}>
            {busy ? <Spinner className="size-4" /> : null}
            激活
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  );
}
