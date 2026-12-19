"use client";

// 「局域网访问」设置卡。
//
// 开关只写 config.json 的 allow_lan，**不会立刻生效** —— 监听地址是启动时绑定的，
// Go 的 http.Server 没法热换地址。所以交互是：拨开关 → 提示重启 → 点「立即重启」
// → 进程以 ExitRestart(75) 退出 → start.bat 守护循环立即重拉 → 新地址生效。
//
// 后端：server/system_network.go  GET/POST /api/system/network
//                                  POST /api/system/restart

import * as React from "react";

import { Loader2Icon, NetworkIcon, RotateCwIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";

type NetworkState = {
  allow_lan: boolean;
  listen_addr: string;
  loopback_only: boolean;
  needs_restart: boolean;
  local_urls: string[];
};

export function NetworkCard() {
  const [st, setSt] = React.useState<NetworkState | null>(null);
  const [busy, setBusy] = React.useState(false);
  const [restarting, setRestarting] = React.useState(false);

  const load = React.useCallback(async () => {
    try {
      setSt(await api.systemNetwork());
    } catch (e) {
      // 老版本没有这个接口时静默失败，不打扰用户
      console.warn("[network] 读取失败", e);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function toggle(next: boolean) {
    setBusy(true);
    try {
      const r = await api.setSystemNetwork(next);
      setSt(r);
      if (r.needs_restart) {
        toast.success(next ? "已开启，重启后生效" : "已关闭，重启后生效", {
          description: "监听地址是启动时绑定的，必须重启才能换",
        });
      }
    } catch (e) {
      toast.error("保存失败：" + (e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function restart() {
    setRestarting(true);
    try {
      await api.systemRestart();
      toast.success("正在重启…", { description: "约 3-5 秒后刷新页面" });
      // 守护脚本重拉需要几秒，期间页面会断；稍后自动刷一次
      setTimeout(() => window.location.reload(), 5000);
    } catch (e) {
      setRestarting(false);
      toast.error("重启失败：" + (e as Error).message);
    }
  }

  return (
    <Card className="min-w-0">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <NetworkIcon className="size-4 text-primary" />
          局域网访问
        </CardTitle>
        <CardDescription className="text-[13px] leading-relaxed">
          开启后，同一网段的手机 / 其它电脑可以用本机 IP 打开面板。
          默认只监听 127.0.0.1，只有本机能访问。
        </CardDescription>
      </CardHeader>
      <CardContent className="grid gap-3">
        <div className="flex items-center justify-between gap-3 rounded-md border border-border/60 px-3 py-2.5">
          <div className="min-w-0">
            <div className="text-[13px] font-medium">允许局域网访问</div>
            <div className="mt-0.5 text-[11px] text-muted-foreground">
              当前绑定：<code className="text-foreground">{st?.listen_addr ?? "读取中…"}</code>
              {st?.loopback_only ? "（仅本机）" : "（全网卡）"}
            </div>
          </div>
          <Switch
            checked={st?.allow_lan ?? false}
            disabled={busy || !st}
            onCheckedChange={(v) => void toggle(v)}
          />
        </div>

        {st?.needs_restart && (
          <div className="flex items-center justify-between gap-3 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2.5">
            <div className="text-[12px] text-amber-600 dark:text-amber-400">
              设置有变更，需要重启 ARTEX 才生效。
            </div>
            <Button size="sm" variant="outline" disabled={restarting} onClick={() => void restart()}>
              {restarting ? <Loader2Icon className="size-3.5 animate-spin" /> : <RotateCwIcon className="size-3.5" />}
              立即重启
            </Button>
          </div>
        )}

        {st && st.local_urls.length > 0 && (
          <div className="grid gap-1.5">
            <div className="text-[11px] font-medium text-muted-foreground">可用地址</div>
            <div className="grid gap-1">
              {st.local_urls.map((u) => (
                <code
                  key={u}
                  className="cursor-pointer rounded bg-muted/50 px-2 py-1 text-[11px] text-foreground hover:bg-muted"
                  onClick={() => {
                    void navigator.clipboard?.writeText(u);
                    toast.success("已复制");
                  }}
                  title="点击复制"
                >
                  {u}
                </code>
              ))}
            </div>
            {!st.loopback_only && (
              <div className="text-[11px] text-amber-600 dark:text-amber-400">
                同网段任何人都能打开这个面板（可建任务、下发命令、看资产与凭据）。
              </div>
            )}
          </div>
        )}
      </CardContent>
    </Card>
  );
}
