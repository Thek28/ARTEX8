"use client";

// 知识库冷备份弹窗。
//
// 替代原来的「导入导出」（JSON bundle 往返）。为什么换掉：
//   JSON 导出要序列化 650 条 + 531 份正文（3.8 MB），导入还要再过一遍校验，
//   对「我就是想存一份」的需求来说太重。冷备份直接把 db 文件拷出来，
//   恢复也是把文件放回去，中间没有任何转换 —— 少一层就少一个出错的地方。
//
// 备份实现是 VACUUM INTO 而不是 copy 文件：knowledge.db 跑在 WAL 模式，
// 有 5 MB 的 -wal 伴随文件，正在写的页可能还在 WAL 里没 checkpoint。
// 直接 copy .db 会得到一个「看起来完整、实际少几条」的备份 ——
// 那种备份在需要它的时候才暴露问题。VACUUM INTO 对当前连接做一致性快照，
// 不用停服务。
//
// 恢复不做页面按钮：那需要停 ARTEX、覆盖 knowledge.db、重启。
// 页面按钮给不了「你确定要停服务」的真实体感，也做不好失败回滚。
// 弹窗里给一段明确的恢复步骤说明就够了。

import * as React from "react";

import { AlertTriangleIcon, CheckIcon, ClipboardCopyIcon, CopyIcon, DatabaseIcon, DownloadIcon, EraserIcon, KeyRoundIcon, Loader2Icon, RefreshCwIcon, Share2Icon, Trash2Icon, UploadIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { api } from "@/lib/api";

type Backup = { name: string; size: number; created_at: string };

function fmtSize(n: number): string {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + " GB";
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + " MB";
  if (n >= 1 << 10) return (n / (1 << 10)).toFixed(0) + " KB";
  return n + " B";
}

function fmtTime(s: string): string {
  // 2026-11-16T23:30:00+08:00 → 11-16 23:30
  const m = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/.exec(s);
  return m ? `${m[2]}-${m[3]} ${m[4]}:${m[5]}` : s;
}

export function KBBackupDialog({
  open,
  onOpenChange,
}: {
  open: boolean;
  onOpenChange: (v: boolean) => void;
}) {
  const [backups, setBackups] = React.useState<Backup[]>([]);
  const [dir, setDir] = React.useState("");
  const [loading, setLoading] = React.useState(true);
  const [busy, setBusy] = React.useState(false);
  // 下载进度：备份包 100+ MB，下面 download() 会等整个 blob 收完才触发保存。
  // 不显示进度的话，这段时间界面完全没有变化，用户以为按钮坏了。
  const [dl, setDl] = React.useState<{ name: string; pct: number; loaded: number; total: number } | null>(null);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const r = await api.kbBackupList();
      setBackups(r.backups ?? []);
      setDir(r.dir ?? "");
    } catch (e) {
      console.warn("[kb-backup] 读取失败", e);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    if (open) void load();
  }, [open, load]);

  async function createBackup() {
    setBusy(true);
    try {
      const r = await api.kbBackupCreate();
      toast.success(`已备份 ${r.name}（${fmtSize(r.size)}）`, {
        description: r.removed > 0 ? `顺手清掉了 ${r.removed} 份超出保留数的旧备份` : undefined,
      });
      await load();
    } catch (e) {
      toast.error("备份失败：" + (e as Error).message);
    } finally {
      setBusy(false);
    }
  }

  async function download(name: string) {
    if (dl) return; // 同一时间只跑一个下载
    setDl({ name, pct: 0, loaded: 0, total: 0 });
    try {
      const r = await api.kbBackupDownload(name, (loaded, total) => {
        setDl({
          name,
          pct: total > 0 ? Math.min(99, Math.round((loaded / total) * 100)) : 0,
          loaded,
          total,
        });
      });
      if (r.how === "picker") {
        toast.success("已保存 " + r.filename);
      } else {
        // 走 <a download> 时没法控制路径，得告诉用户去哪找
        toast.success("已下载 " + r.filename, {
          description: "浏览器的默认下载目录里（通常是「下载」文件夹）",
        });
      }
    } catch (e) {
      toast.error("下载失败：" + (e as Error).message);
    } finally {
      setDl(null);
    }
  }

  async function remove(name: string) {
    if (!window.confirm(`删除备份「${name}」？这个动作不可撤销。`)) return;
    try {
      await api.kbBackupDelete(name);
      toast.success("已删除");
      await load();
    } catch (e) {
      toast.error("删除失败：" + (e as Error).message);
    }
  }

  // 从别人的备份包导入（增量合并，不覆盖本地已有条目）
  // ---- 分享 token（给别人一个只读凭据，对方配成知识源后点同步即可）----
  const [shareOpen, setShareOpen] = React.useState(false);
  // 本机对外地址：给对方填「对端地址」时用，不用他自己去查 IP
  const [localUrls, setLocalUrls] = React.useState<string[]>([]);

  React.useEffect(() => {
    if (!open) return;
    void api
      .systemNetwork()
      .then((n) => {
        const all = n?.local_urls ?? [];
        // 排序：真实局域网/公网 IP 优先，loopback 与 Clash 的 fake-ip 段（198.18.x）垫底。
        // 这几个地址是给对方填的，127.0.0.1 对他毫无意义，198.18.x 更是只在本机有效。
        const rank = (u: string) => {
          if (u.includes("127.0.0.1") || u.includes("localhost")) return 3;
          if (u.includes("198.18.")) return 2;
          return 0;
        };
        setLocalUrls([...all].sort((a, b) => rank(a) - rank(b)));
      })
      .catch(() => setLocalUrls([]));
  }, [open]);
  const [shareTokens, setShareTokens] = React.useState<Array<{
    id: string; name: string; created_at: string;
    expires_at?: string; last_used_at?: string; revoked?: boolean;
  }>>([]);
  const [newToken, setNewToken] = React.useState<string>("");
  const [newTokenMeta, setNewTokenMeta] = React.useState<{
    id: string;
    expiresAt?: string;
  } | null>(null);
  const [copied, setCopied] = React.useState<string>("");

  // copyText 统一处理复制 + 反馈。
  // 优先用 navigator.clipboard（https 和 localhost 才有），失败回退到
  // 临时 textarea + execCommand —— ARTEX 经常跑在内网 http 上，
  // clipboard API 在非安全上下文里直接是 undefined，不兜底的话按钮点了没反应。
  async function copyText(text: string, what: string) {
    let ok = false;
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(text);
        ok = true;
      }
    } catch {
      /* 走回退 */
    }
    if (!ok) {
      try {
        const ta = document.createElement("textarea");
        ta.value = text;
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        ok = document.execCommand("copy");
        ta.remove();
      } catch {
        ok = false;
      }
    }
    if (ok) {
      setCopied(what);
      toast.success("已复制" + what);
      setTimeout(() => setCopied(""), 2000);
    } else {
      toast.error("复制失败，请手动选中复制");
    }
  }

  // buildShareText 拼一段「拿去就能用」的说明。
  //
  // 为什么不只复制 token：对方拿到一串 kbshare_xxx 并不知道往哪填。
  // 把地址、token、填哪几个框、点哪里，全写清楚，一条消息发过去就行。
  function buildShareText(): string {
    // 换行符走 fromCharCode：直接在源码里写反斜杠-n 会被拼接层吃掉。
    const NL = String.fromCharCode(10);
    const origin = typeof window !== "undefined" ? window.location.origin : "";
    const exp = newTokenMeta?.expiresAt
      ? new Date(newTokenMeta.expiresAt).toLocaleString()
      : "永不过期";
    return [
      "【ARTEX 知识库分享】",
      "",
      "1. 打开你的 ARTEX → 武器库（知识库）→ 知识源 → 添加知识源",
      "2. 填写：",
      `   名称     任意，比如「对方机器」`,
      `   对端地址  ${origin}`,
      `   Token     ${newToken}`,
      "",
      `这个 token 有效期到：${exp}`,
      "它只能读取知识库导出（/api/kb/export），不能建任务、改配置、看资产。",
      "",
      "3. 保存后点「同步」—— 只会补你本地没有的 POC，按 code 去重，",
      "   已存在的条目和你自己验证过的状态都不会被覆盖。",
      "",
      "注意：对端地址必须是你那边能访问到的入口；",
      "如果你的 ARTEX 只监听 127.0.0.1，需要先在系统配置里打开「局域网访问」。",
    ].join(NL);
  }
  const [shareBusy, setShareBusy] = React.useState(false);
  // 有效期默认 1 小时 —— 分享 token 是「给对方同步一次」的临时凭据。
  const [ttl, setTtl] = React.useState<number>(60);

  // ---- 清空知识库（不可撤销）----
  const [clearOpen, setClearOpen] = React.useState(false);
  const [clearText, setClearText] = React.useState("");
  const [clearing, setClearing] = React.useState(false);
  const [total, setTotal] = React.useState<number | null>(null);

  React.useEffect(() => {
    if (!open) return;
    void api
      .kbStatus()
      .then((st) => setTotal(st.total ?? 0))
      .catch(() => setTotal(null));
  }, [open]);

  async function doClear() {
    if (clearText !== "清空知识库") {
      toast.error("请把确认文字原样输入：清空知识库");
      return;
    }
    setClearing(true);
    try {
      const r = await api.kbClear(clearText);
      toast.success(`已清空 ${r.cleared} 条`, {
        description: `正文目录 ${r.pocs_removed} 个已删 · ${r.sources_reset} 个知识源的同步游标已重置`,
      });
      setClearOpen(false);
      setClearText("");
      setTotal(0);
      await load();
    } catch (e) {
      toast.error("清空失败：" + (e as Error).message);
    } finally {
      setClearing(false);
    }
  }

  const loadShareTokens = React.useCallback(async () => {
    try {
      const r = await api.kbShareTokenList();
      setShareTokens(r.tokens ?? []);
    } catch {
      /* 未启用时忽略 */
    }
  }, []);

  React.useEffect(() => {
    if (shareOpen) void loadShareTokens();
  }, [shareOpen, loadShareTokens]);

  async function createShareToken() {
    setShareBusy(true);
    setNewToken("");
    try {
      const r = await api.kbShareTokenCreate(`分享 ${new Date().toLocaleString()}`, ttl);
      setNewToken(r.token);
      setNewTokenMeta({ id: r.id, expiresAt: r.expires_at });
      await loadShareTokens();
      toast.success("已生成分享 token（只在这次显示，请立刻复制）");
    } catch (e) {
      toast.error("生成失败：" + (e as Error).message);
    } finally {
      setShareBusy(false);
    }
  }

  async function revokeShareToken(id: string) {
    if (!window.confirm("撤销后对方立刻无法同步。确定？")) return;
    try {
      await api.kbShareTokenRevoke(id);
      toast.success("已撤销");
      await loadShareTokens();
    } catch (e) {
      toast.error("撤销失败：" + (e as Error).message);
    }
  }

  const fileRef = React.useRef<HTMLInputElement>(null);
  const [restoring, setRestoring] = React.useState(false);
  const [restoreResult, setRestoreResult] = React.useState<{
    total: number; created: number; skipped: number; failed: number;
    files_copied: number; files_skipped: number;
  } | null>(null);

  async function doRestore(f: File) {
    setRestoring(true);
    setRestoreResult(null);
    try {
      const r = await api.kbRestore(f);
      setRestoreResult(r);
      toast.success(
        `合并完成：新增 ${r.created} · 跳过 ${r.skipped}（本地已有）· 失败 ${r.failed}`,
        { description: r.files_copied > 0 ? `另补了 ${r.files_copied} 个正文文件` : undefined },
      );
    } catch (e) {
      toast.error("导入失败：" + (e as Error).message);
    } finally {
      setRestoring(false);
      if (fileRef.current) fileRef.current.value = "";
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base">
            <DatabaseIcon className="size-4 text-primary" />
            知识库分享
          </DialogTitle>
          <DialogDescription className="text-[12px] leading-relaxed">
            三种分享方式，按对方能不能连到你选：
            <span className="text-foreground">① 生成分享 token</span>
            （对方配成知识源，随时增量同步，需要他能访问到你）；
            <span className="text-foreground">② 打包成 zip 发给他</span>
            （他导入后增量合并，不受网络方向限制）；
            <span className="text-foreground">③ 导入别人的备份</span>（反向：他给你）。
            zip 用 SQLite 的 <code className="text-foreground">VACUUM INTO</code> 生成，
            不停服务、也不会拷到「WAL 还没落盘」的半截状态。
          </DialogDescription>
        </DialogHeader>

        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" disabled={busy} onClick={() => void createBackup()}>
            {busy ? <Loader2Icon className="size-3.5 animate-spin" /> : <DatabaseIcon className="size-3.5" />}
            立即分享
          </Button>
          <Button size="sm" variant="outline" disabled={loading} onClick={() => void load()}>
            <RefreshCwIcon className="size-3.5" />
            刷新
          </Button>
          <Button
            size="sm"
            variant="outline"
            className="border-rose-500/40 text-rose-600 hover:bg-rose-500/10 dark:text-rose-400"
            title="清空知识库全部条目与正文（不可撤销）"
            onClick={() => setClearOpen(true)}
          >
            <EraserIcon className="size-3.5" />
            清空知识库{total !== null && total > 0 ? `（${total}）` : ""}
          </Button>
          <input
            ref={fileRef}
            type="file"
            accept=".zip,.db"
            className="hidden"
            onChange={(e) => {
              const f = e.target.files?.[0];
              if (f) void doRestore(f);
            }}
          />
          <Button
            size="sm"
            variant="outline"
            title="生成一个只读分享 token，对方配成「知识源」后点同步就能增量更新"
            onClick={() => setShareOpen((v) => !v)}
          >
            <Share2Icon className="size-3.5" />
            分享给别人
          </Button>
          <Button
            size="sm"
            variant="outline"
            disabled={restoring}
            title="选一个别人给你的备份包（.zip），只补本地没有的条目，不覆盖已有内容"
            onClick={() => fileRef.current?.click()}
          >
            {restoring ? <Loader2Icon className="size-3.5 animate-spin" /> : <UploadIcon className="size-3.5" />}
            导入别人的备份
          </Button>
          {dir && (
            <span className="truncate text-[11px] text-muted-foreground" title={dir}>
              目录：{dir}
            </span>
          )}
        </div>

        {shareOpen && (
          <div className="grid gap-2 rounded-md border border-violet-400/40 bg-violet-500/5 px-3 py-2">
            <div className="grid gap-1.5 text-[12px] leading-relaxed">
              <div className="font-medium text-foreground">对方要怎么接你的知识库</div>
              <ol className="ml-4 list-decimal space-y-0.5 text-muted-foreground">
                <li>
                  打开他的 ARTEX → <b className="text-foreground">武器库（知识库）</b> →{" "}
                  <b className="text-foreground">知识源</b> → 添加知识源
                </li>
                <li>
                  填三个框：
                  <div className="mt-0.5 ml-1 grid gap-0.5 font-mono text-[11px]">
                    <div>名称　　　随便，比如「你的机器」</div>
                    <div>
                      对端地址　
                      <span className="text-emerald-600 dark:text-emerald-400">
                        {localUrls.find((u) => !u.includes("127.0.0.1") && !u.includes("198.18.")) ?? "（下面生成 token 后会自动带上）"}
                      </span>
                    </div>
                    <div>
                      Token　　 <span className="text-emerald-600 dark:text-emerald-400">kbshare_…（生成后复制给他）</span>
                    </div>
                  </div>
                </li>
                <li>
                  保存后点<b className="text-foreground">「同步」</b> —— 只补他没有的 POC，
                  按 <code className="text-foreground">code</code> 去重，他已有的和他自己验证过的状态一律不动
                </li>
              </ol>
              {localUrls.filter((u) => !u.includes("127.0.0.1") && !u.includes("198.18.")).length > 1 && (
                <div className="text-[11px] text-muted-foreground">
                  本机还有别的地址，看对方能访问哪个：
                  {localUrls
                    .filter((u) => !u.includes("127.0.0.1") && !u.includes("198.18."))
                    .slice(1, 4)
                    .map((u) => (
                      <div key={u} className="ml-1 font-mono">
                        {u}
                      </div>
                    ))}
                </div>
              )}
              <div className="text-[11px] text-muted-foreground">
                这个 token 只能读 <code className="text-foreground">/api/kb/export</code>，
                不能建任务、改配置、看资产；你随时可以撤销，也可以只给 1 小时。
              </div>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <select
                value={ttl}
                onChange={(e) => setTtl(Number(e.target.value))}
                className="h-7 rounded-md border border-border bg-background px-2 text-[12px]"
                title="过期后对方立刻无法同步，不用手工撤销"
              >
                <option value={15}>15 分钟</option>
                <option value={60}>1 小时</option>
                <option value={360}>6 小时</option>
                <option value={1440}>1 天</option>
                <option value={10080}>7 天</option>
                <option value={-1}>永不过期</option>
              </select>
              <Button size="sm" disabled={shareBusy} onClick={() => void createShareToken()}>
                {shareBusy ? <Loader2Icon className="size-3.5 animate-spin" /> : <KeyRoundIcon className="size-3.5" />}
                生成分享 token
              </Button>
            </div>
            {newToken && (
              <div className="grid gap-1.5 rounded border border-emerald-500/40 bg-emerald-500/5 px-2 py-1.5">
                <div className="text-[11px] text-emerald-600 dark:text-emerald-400">
                  只在这次显示，复制下来发给对方：
                </div>
                <code className="break-all rounded bg-background px-2 py-1 font-mono text-[11px]">
                  {newToken}
                </code>
                <div className="flex flex-wrap items-center gap-1.5">
                  <Button
                    size="sm"
                    variant="outline"
                    className="h-6 gap-1 px-1.5 text-[11px]"
                    onClick={() => void copyText(newToken, " token")}
                  >
                    {copied === " token" ? <CheckIcon className="size-3" /> : <CopyIcon className="size-3" />}
                    复制 token
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    className="h-6 gap-1 px-1.5 text-[11px]"
                    title="把地址、token、操作步骤一起复制，直接粘给对方"
                    onClick={() => void copyText(buildShareText(), "完整说明")}
                  >
                    {copied === "完整说明" ? <CheckIcon className="size-3" /> : <ClipboardCopyIcon className="size-3" />}
                    复制完整说明
                  </Button>
                </div>
              </div>
            )}
            {(() => {
              // 只列还活着的。撤销过的留在库里（要查「谁什么时候拿过」时还有用），
              // 但不该占着列表 —— 实测攒了七八条全灰的「已撤销」，把真正有效的那条淹了。
              const alive = shareTokens.filter((t) => !t.revoked);
              if (alive.length === 0) {
                return (
                  <div className="text-[11px] text-muted-foreground">
                    当前没有有效的分享 token。撤销过的记录留在库里，但不在这里列。
                  </div>
                );
              }
              return (
                <div className="grid gap-1">
                  {alive.map((t) => (
                    <div key={t.id} className="flex items-center gap-2 text-[11px]">
                      <span className="truncate">{t.name}</span>
                      <span className="text-muted-foreground">
                        {t.expires_at ? `至 ${fmtTime(t.expires_at)}` : "长期"}
                        {t.last_used_at && ` · 最近用 ${fmtTime(t.last_used_at)}`}
                      </span>
                      <Button
                        size="sm"
                        variant="ghost"
                        className="ml-auto h-6 px-1.5 text-[11px]"
                        onClick={() => void revokeShareToken(t.id)}
                      >
                        撤销
                      </Button>
                    </div>
                  ))}
                </div>
              );
            })()}
          </div>
        )}

        {restoreResult && (
          <div className="rounded-md border border-border/60 bg-muted/30 px-3 py-2 text-[11px]">
            <span className="font-medium">导入结果</span>
            <span className="ml-2 text-muted-foreground">
              共 {restoreResult.total} 条 · 新增 {restoreResult.created} · 跳过{" "}
              {restoreResult.skipped}（本地已有）· 失败 {restoreResult.failed}
              {restoreResult.files_copied > 0 && ` · 补正文 ${restoreResult.files_copied} 个`}
            </span>
          </div>
        )}

        {loading ? (
          <div className="flex items-center gap-2 py-4 text-[13px] text-muted-foreground">
            <Loader2Icon className="size-3.5 animate-spin" />
            读取中…
          </div>
        ) : backups.length === 0 ? (
          <div className="rounded-md border border-dashed border-border/60 px-3 py-6 text-center text-[13px] text-muted-foreground">
            还没有备份。点上面的「立即分享」生成第一份。
          </div>
        ) : (
          <div className="max-h-72 overflow-y-auto">
            <div className="grid gap-1">
              {backups.map((b) => (
                <div
                  key={b.name}
                  className="flex items-center gap-2 rounded-md border border-border/60 px-3 py-1.5"
                >
                  <div className="min-w-0 flex-1">
                    <div className="truncate font-mono text-[12px]">{b.name}</div>
                    <div className="text-[11px] text-muted-foreground">
                      {fmtSize(b.size)} · {fmtTime(b.created_at)}
                    </div>
                  </div>
                  {/* 下载是这个列表里最常用的动作（点它是为了把包发给别人），
                      原来用 ghost 样式，暗色主题下几乎看不见入口。
                      改成 outline + 主色描边，让它一眼能认出来。 */}
                  <Button
                    size="sm"
                    variant="outline"
                    className="h-7 min-w-[4.5rem] gap-1 border-primary/50 px-2 text-[11px] text-primary hover:bg-primary/10 hover:text-primary"
                    aria-label="下载"
                    title={
                      dl?.name === b.name
                        ? "正在接收文件，收完会弹出保存对话框"
                        : `下载这个包（${fmtSize(b.size)}）发给别人 / 存到本机`
                    }
                    disabled={!!dl && dl.name !== b.name}
                    onClick={() => void download(b.name)}
                  >
                    {dl?.name === b.name ? (
                      <>
                        <Loader2Icon className="size-3.5 animate-spin" />
                        <span className="tabular-nums">
                          {dl.pct > 0 ? `${dl.pct}%` : "接收中"}
                        </span>
                      </>
                    ) : (
                      <>
                        <DownloadIcon className="size-3.5" />
                        下载
                      </>
                    )}
                  </Button>
                  <Button
                    size="icon"
                    variant="ghost"
                    aria-label="删除"
                    title="删除这份备份"
                    onClick={() => void remove(b.name)}
                  >
                    <Trash2Icon className="size-3.5" />
                  </Button>
                </div>
              ))}
            </div>
          </div>
        )}

        <div className="rounded-md border border-amber-500/30 bg-amber-500/5 px-3 py-2 text-[11px] leading-relaxed text-muted-foreground">
          <div className="mb-1 font-medium text-amber-600 dark:text-amber-400">两条路，别搞混</div>
          <div className="mt-1 space-y-1">
            <div>
              <span className="font-medium text-foreground">① 给别人用 → 用上面的「导入别人的备份」</span>
              <div className="ml-4">
                增量合并：只补对方没有的条目，按 <code className="text-foreground">code</code> 去重，
                本地已有的（尤其他自己验证过的）一律不动。正文文件也只补缺的。可以反复导入同一份包，不会产生重复。
              </div>
            </div>
            <div>
              <span className="font-medium text-foreground">② 自己整库还原 → 手工替换（会覆盖）</span>
              <ol className="ml-4 list-decimal space-y-0.5">
                <li>停止 ARTEX（双击「停止ARTEX.bat」）</li>
                <li>解压备份 zip，把里面的 <code className="text-foreground">knowledge.db</code> 覆盖知识库目录下的同名文件</li>
                <li>顺手删掉旧的 <code className="text-foreground">knowledge.db-wal</code> 和 <code className="text-foreground">knowledge.db-shm</code>（否则 SQLite 会把旧 WAL 回放到新库上）</li>
                <li>备份里的 <code className="text-foreground">pocs/</code> 覆盖回知识库目录</li>
                <li>启动 ARTEX</li>
              </ol>
            </div>
          </div>
        </div>
      </DialogContent>

      {/* 清空知识库：二次确认，要求原样打出四个字之后按钮才可点 */}
      <Dialog
        open={clearOpen}
        onOpenChange={(o) => {
          setClearOpen(o);
          if (!o) setClearText("");
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle className="flex items-center gap-2 text-base text-rose-600 dark:text-rose-400">
              <AlertTriangleIcon className="size-4" />
              清空知识库
            </DialogTitle>
            <DialogDescription className="text-[12px] leading-relaxed">
              这会删掉<b className="text-foreground">全部条目和正文文件</b>，不可撤销。
              知识库本身（表结构、分类）会保留，功能仍可用。
              所有知识源的同步游标会被重置 —— 下次点同步会从对端全量拉一遍。
              <br />
              <br />
              想留后路的话，先点上面的「立即分享」。
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor="kb-clear-confirm" className="text-[12px]">
              输入 <code className="text-foreground">清空知识库</code> 确认
            </Label>
            <Input
              id="kb-clear-confirm"
              value={clearText}
              placeholder="清空知识库"
              autoComplete="off"
              onChange={(e) => setClearText(e.target.value)}
            />
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setClearOpen(false)}>
              取消
            </Button>
            <Button
              variant="destructive"
              disabled={clearing || clearText !== "清空知识库"}
              onClick={() => void doClear()}
            >
              {clearing ? <Loader2Icon className="size-3.5 animate-spin" /> : <EraserIcon className="size-3.5" />}
              确认清空
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </Dialog>
  );
}
