"use client";

import { useCallback, useEffect, useState } from "react";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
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
 * LicenseGate 在未激活时替代整个主界面。
 *
 * 后端 requireLicense 已经把除登录/激活外的所有 /api/* 拦成 403，所以未激活时
 * 主界面即使渲染出来也是一片报错。这里直接换成激活页：不给用户看残骸，也避免
 * 几十个请求同时 403 打满日志。
 *
 * 激活成功后先展示授权摘要（会员要能确认自己买了什么、能用几台），
 * 点「进入系统」才 reload —— 直接 reload 的话这些信息一闪就没了。
 */
export function LicenseGate() {
  const [status, setStatus] = useState<LicenseStatus | null>(null);
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const [copied, setCopied] = useState(false);
  const [done, setDone] = useState(false);

  useEffect(() => {
    let alive = true;
    api
      .licenseStatus()
      .then((s) => alive && setStatus(s))
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, []);

  const copyMachine = useCallback(async () => {
    if (!status?.machine) return;
    try {
      await navigator.clipboard.writeText(status.machine);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // 非 https 或无剪贴板权限时用户可以手选复制，不额外提示。
    }
  }, [status?.machine]);

  const activate = useCallback(async () => {
    const v = code.trim();
    if (!v || busy) return;
    setBusy(true);
    setErr("");
    try {
      const next = await api.licenseActivate(v);
      if (next.active) {
        setStatus(next);
        setDone(true);
        return;
      }
      setErr(next.reason || "激活失败");
      setStatus(next);
    } catch (e) {
      setErr(e instanceof Error ? e.message : "激活失败");
    } finally {
      setBusy(false);
    }
  }, [code, busy]);

  // ── 激活成功：展示授权摘要 ──────────────────────────────
  if (done && status?.active) {
    return (
      <div className="flex min-h-svh items-center justify-center bg-background p-6">
        <div className="w-full max-w-md space-y-6">
          <div className="space-y-1.5 text-center">
            <div className="text-2xl font-semibold tracking-tight">激活成功</div>
            <p className="text-sm text-muted-foreground">这台机器已获授权</p>
          </div>

          <div className="space-y-3 rounded-xl border bg-card p-5 text-sm">
            <div className="flex items-baseline justify-between gap-4">
              <span className="text-muted-foreground">本授权</span>
              <span className="font-medium">{status.client || "-"}</span>
            </div>
            <div className="flex items-baseline justify-between gap-4">
              <span className="text-muted-foreground">有效期</span>
              <span className="font-medium">{status.expires || "-"}</span>
            </div>
            <div className="flex items-baseline justify-between gap-4">
              <span className="text-muted-foreground">设备额度</span>
              <span className="font-medium">
                {status.devices ? `${status.devices} 台` : "不限制"}
              </span>
            </div>
            {status.bound_ids && status.bound_ids.length > 0 ? (
              <div className="space-y-1 border-t pt-3">
                <div className="text-muted-foreground">已绑定设备</div>
                <div className="font-mono text-xs leading-relaxed break-all">
                  {status.bound_ids.join("  /  ")}
                </div>
              </div>
            ) : null}
          </div>

          <Button type="button" className="w-full" onClick={() => window.location.reload()}>
            进入系统
          </Button>
        </div>
      </div>
    );
  }

  // ── 未激活：激活表单 ────────────────────────────────────
  return (
    <div className="flex min-h-svh items-center justify-center bg-background p-6">
      <div className="w-full max-w-md space-y-6">
        <div className="space-y-1.5 text-center">
          <div className="text-2xl font-semibold tracking-tight">需要激活</div>
          <p className="text-sm text-muted-foreground">
            ARTEX 需要授权码才能使用。把下面的机器码发给@alaowei 换回你的授权码。
          </p>
        </div>

        <div className="space-y-4 rounded-xl border bg-card p-5">
          <div className="space-y-1.5">
            <div className="text-xs font-medium text-muted-foreground">本机机器码</div>
            <div className="flex items-center gap-2">
              <code className="min-w-0 flex-1 truncate rounded-md border bg-muted/40 px-3 py-2 font-mono text-sm tracking-wider">
                {status?.machine || "读取中…"}
              </code>
              <Button type="button" variant="outline" size="sm" onClick={copyMachine} disabled={!status?.machine}>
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

          <Button
            type="button"
            className="w-full"
            onClick={() => void activate()}
            disabled={busy || !code.trim()}
          >
            {busy ? <Spinner className="size-4" /> : null}
            激活
          </Button>
        </div>

        <p className="text-center text-xs text-muted-foreground">
          激活后即可正常使用所有功能
        </p>
      </div>
    </div>
  );
}
