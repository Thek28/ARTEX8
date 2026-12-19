"use client";

import * as React from "react";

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

/**
 * GuestAccessDialog 让管理员开启/关闭游客只读入口。
 *
 * 设计取舍：
 *   - 游客密码独立于管理员密码，改管理员密码不会把游客踢下线，也不会把游客
 *     密码清空（两者存在 settings 的不同 key 下）。
 *   - 关闭 = 删掉游客密码哈希，guest 登录立刻 403，已在线的游客会话在
 *     access token 到期后自然失效（token 2 小时）。要立刻踢，改管理员密码
 *     bump key_version 即可吊销全部 token。
 *   - 游客用户名固定 guest，不允许自定义：固定名让后端判断简单，也让"给谁
 *     开了口子"这件事在日志里一眼可辨。
 */
export function GuestAccessDialog({
  open,
  onOpenChange,
}: {
  readonly open: boolean;
  readonly onOpenChange: (open: boolean) => void;
}) {
  const [enabled, setEnabled] = React.useState(false);
  const [password, setPassword] = React.useState("");
  const [confirm, setConfirm] = React.useState("");
  const [saving, setSaving] = React.useState(false);
  const [loading, setLoading] = React.useState(false);

  // 打开时读当前状态；关闭时清空输入，避免密码残留在内存里。
  React.useEffect(() => {
    if (!open) {
      setPassword("");
      setConfirm("");
      return;
    }
    setLoading(true);
    api
      .guestStatus()
      .then((s) => {
        setEnabled(Boolean(s.enabled));
        // 后端直接给门控入口(只有管理员能拿到):不用手填,也就不会填错。
        if (s.gate_path?.startsWith("/g-")) {
          setGatePath(s.gate_path);
          setAutoGate(true);
          try {
            localStorage.setItem("artex_gate_path", s.gate_path);
          } catch {
            /* 隐私模式忽略 */
          }
        }
      })
      .catch(() => setEnabled(false))
      .finally(() => setLoading(false));
  }, [open]);

  function enable(e: React.FormEvent) {
    e.preventDefault();
    if (password.length < 8) {
      toast.error("游客密码至少 8 位");
      return;
    }
    if (password !== confirm) {
      toast.error("两次输入的密码不一致");
      return;
    }
    setSaving(true);
    api
      .setGuestPassword(password)
      .then(() => {
        toast.success("游客只读入口已开启");
        setEnabled(true);
        setPassword("");
        setConfirm("");
      })
      .catch((err) => toast.error(`开启失败：${(err as Error).message}`))
      .finally(() => setSaving(false));
  }

  function disable() {
    setSaving(true);
    api
      .setGuestPassword("")
      .then(() => {
        toast.success("游客入口已关闭");
        setEnabled(false);
      })
      .catch((err) => toast.error(`关闭失败：${(err as Error).message}`))
      .finally(() => setSaving(false));
  }

  // 分享地址必须带上门控入口。
  //
  // ARTEX 外面包着一层伪装门控:没过门控的请求,**任何路径**都返回一个假的
  // nginx 欢迎页(逐字节固定,连 /api/* 都一样)。只发 `https://host:8443/login`
  // 给客户,对方看到的会是「欢迎使用 nginx!」而以为服务挂了——这个坑真踩过。
  //
  // 门控入口是一个不可猜的路径 /g-<token>,口令就是 token 本身。管理员此刻
  // 正站在门控之后,所以从 document.referrer / 会话里拿不到它,得让用户自己
  // 确认。这里做成:能自动推断就自动填,推断不出来就让用户粘贴一次。
  const [gatePath, setGatePath] = React.useState("");
  // autoGate:门控入口是服务端给的(可只读展示),还是用户手填的。
  const [autoGate, setAutoGate] = React.useState(false);

  React.useEffect(() => {
    if (typeof window === "undefined") return;
    // 优先用上次成功过门控时存下的入口;没有就留空让用户填。
    try {
      const saved = localStorage.getItem("artex_gate_path");
      if (saved && saved.startsWith("/g-")) setGatePath(saved);
    } catch {
      /* 隐私模式下 localStorage 可能抛异常,忽略 */
    }
  }, []);

  function saveGatePath(v: string) {
    const clean = v.trim().replace(/^https?:\/\/[^/]+/, "").trim();
    if (clean && !clean.startsWith("/g-")) {
      toast.error("门控入口形如 /g-xxxxxxxxxxxxxxxxxxxxx");
      return false;
    }
    setGatePath(clean);
    try {
      if (clean) localStorage.setItem("artex_gate_path", clean);
      else localStorage.removeItem("artex_gate_path");
    } catch {
      /* 存不了就只在内存里用 */
    }
    return true;
  }

  // 本站在浏览器里看到的 origin。门控 cookie 是绑 IP 的,所以同 origin 才有效。
  const origin = typeof window === "undefined" ? "" : window.location.origin;
  const shareUrl = origin && gatePath ? `${origin}${gatePath}` : "";
  // 一键链接:门控入口 + #k=<口令>。gate.go 的门禁页会读 fragment 自动提交,
  // fragment 不进服务端日志,所以口令不会泄漏到 nginx access log。
  const gateToken = gatePath.replace(/^\/g-/, "");
  const oneClickUrl = shareUrl && gateToken ? `${shareUrl}#k=${encodeURIComponent(gateToken)}` : shareUrl;


  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>游客只读入口</DialogTitle>
          <DialogDescription>
            开启后，任何人用 <code className="rounded bg-muted px-1">guest</code> + 你设置的密码即可登录，
            只能浏览任务、资产、漏洞与报告，不能新建/修改/删除，也看不到凭据、抓包原文、WebShell、C2 和日志。
          </DialogDescription>
        </DialogHeader>

        {loading ? (
          <p className="py-6 text-center text-sm text-muted-foreground">读取中…</p>
        ) : enabled ? (
          <div className="space-y-3 py-2">
            <div className="rounded-md border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-sm text-emerald-200">
              已开启 · 登录名 <code className="font-mono">guest</code>
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="gate-path">门控入口</Label>
              <Input
                id="gate-path"
                value={gatePath}
                onChange={(e) => setGatePath(e.target.value)}
                onBlur={(e) => saveGatePath(e.target.value)}
                placeholder="/g-xxxxxxxxxxxxxxxxxxxxx"
                className="font-mono text-xs"
                readOnly={autoGate}
              />
              <p className="text-xs text-muted-foreground">
                {autoGate
                  ? "已从服务端自动读取。分享链接必须带它，否则对方只会看到假 nginx 页。"
                  : "没读到门控入口。填你平时进站用的那个带 /g- 的地址，否则发出去的链接对方只看到假 nginx 页。"}
              </p>
            </div>

            {shareUrl ? (
              <>
                <div className="space-y-1.5">
                  <div className="flex items-center justify-between">
                    <span className="text-sm font-medium">分享链接（一键进站）</span>
                    <Button
                      type="button"
                      size="sm"
                      variant="outline"
                      onClick={() => {
                        void navigator.clipboard?.writeText(oneClickUrl);
                        toast.success("已复制分享链接");
                      }}
                    >
                      复制
                    </Button>
                  </div>
                  <code className="block truncate rounded bg-muted px-2 py-1 font-mono text-xs">{oneClickUrl}</code>
                  <p className="text-xs text-muted-foreground">
                    打开即过门控，直接到登录页。口令放在 <code className="font-mono">#</code> 后面，
                    浏览器不会把它发给服务器，不会进访问日志。
                  </p>
                </div>

                <details className="rounded-md border border-white/10 px-3 py-2">
                  <summary className="cursor-pointer text-xs text-muted-foreground">发送给客户的完整信息</summary>
                  <div className="mt-2 space-y-1.5 text-xs">
                    <div>
                      <span className="text-muted-foreground">① 链接：</span>
                      <code className="break-all font-mono">{oneClickUrl}</code>
                    </div>
                    <div>
                      <span className="text-muted-foreground">② 用户名：</span>
                      <code className="font-mono">guest</code>
                    </div>
                    <div>
                      <span className="text-muted-foreground">③ 密码：</span>
                      <span className="text-muted-foreground">你刚设置的那个（不回显）</span>
                    </div>
                  </div>
                  <p className="mt-2 text-xs text-amber-200/80">
                    客户打开后点「以游客身份只读浏览 →」，用 guest + 密码登录即可。
                  </p>
                </details>
              </>
            ) : (
              <div className="rounded-md border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-xs text-amber-200">
                没读到门控入口，无法生成分享链接。
              </div>
            )}

            <p className="text-xs text-muted-foreground">
              要改密码，直接在上面重新设置一遍即可；关闭后已登录的游客最多再看到 2 小时（令牌到期）。
            </p>
          </div>
        ) : (
          <form onSubmit={enable} className="space-y-3 py-2">
            <div className="space-y-1.5">
              <Label htmlFor="guest-pw">游客密码</Label>
              <Input
                id="guest-pw"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="至少 8 位"
                autoComplete="new-password"
              />
            </div>
            <div className="space-y-1.5">
              <Label htmlFor="guest-pw2">确认密码</Label>
              <Input
                id="guest-pw2"
                type="password"
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                autoComplete="new-password"
              />
            </div>
          </form>
        )}

        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)} disabled={saving}>
            关闭
          </Button>
          {enabled ? (
            <Button type="button" variant="destructive" onClick={disable} disabled={saving}>
              {saving ? "处理中…" : "关闭游客入口"}
            </Button>
          ) : (
            <Button type="button" onClick={enable as unknown as () => void} disabled={saving || loading}>
              {saving ? "开启中…" : "开启游客入口"}
            </Button>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
