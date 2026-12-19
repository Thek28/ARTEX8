"use client";

import * as React from "react";

import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api } from "@/lib/api";

type LicenseStatus = {
  active: boolean;
  client?: string;
  machine: string;
  mac?: string;
  expires?: string;
  devices?: number;
  bound_ids?: string[];
  reason?: string;
};

/**
 * LicenseInfoDialog 展示当前授权详情 —— 会员点开就知道自己买的是什么、
 * 到什么时候、能用几台机器。信息全部来自 /api/license/status，不做本地缓存。
 */
export function LicenseInfoDialog({
  open,
  onOpenChange,
}: {
  readonly open: boolean;
  readonly onOpenChange: (v: boolean) => void;
}) {
  const [st, setSt] = React.useState<LicenseStatus | null>(null);
  const [err, setErr] = React.useState("");

  React.useEffect(() => {
    if (!open) return;
    let alive = true;
    setErr("");
    api
      .licenseStatus()
      .then((s) => {
        if (alive) setSt(s);
      })
      .catch((e) => {
        if (alive) setErr(e instanceof Error ? e.message : "读取失败");
      });
    return () => {
      alive = false;
    };
  }, [open]);

  const rows: Array<[string, string]> = st
    ? [
        ["本授权", st.client || "-"],
        ["有效期", st.expires || "-"],
        ["设备额度", st.devices ? `${st.devices} 台` : "不限制"],
      ]
    : [];

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="gap-0 p-0 sm:max-w-md">
        <DialogHeader className="border-b px-6 py-4">
          <DialogTitle className="text-base">授权信息</DialogTitle>
        </DialogHeader>

        <div className="space-y-3 px-6 py-5 text-sm">
          {err ? <p className="text-destructive">{err}</p> : null}

          {!st && !err ? <p className="text-muted-foreground">读取中…</p> : null}

          {st && !st.active ? (
            <p className="text-destructive">{st.reason || "未激活"}</p>
          ) : null}

          {st?.active
            ? rows.map(([k, v]) => (
                <div key={k} className="flex items-baseline justify-between gap-4">
                  <span className="text-muted-foreground">{k}</span>
                  <span className="font-medium">{v}</span>
                </div>
              ))
            : null}

          {st?.active && st.bound_ids && st.bound_ids.length > 0 ? (
            <div className="space-y-1 border-t pt-3">
              <div className="text-muted-foreground">已绑定设备</div>
              <div className="font-mono text-xs leading-relaxed break-all">{st.bound_ids.join("  /  ")}</div>
            </div>
          ) : null}

          {st ? (
            <div className="space-y-1 border-t pt-3">
              <div className="text-muted-foreground">本机机器码</div>
              <div className="font-mono text-xs leading-relaxed break-all">{st.machine || "-"}</div>
              <div className="text-xs text-muted-foreground">换机器或重装系统后会变，需要重新签发授权。</div>
            </div>
          ) : null}
        </div>
      </DialogContent>
    </Dialog>
  );
}
