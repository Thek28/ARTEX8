"use client";

// 知识源卡片：配置其他 ARTEX 实例作为知识库同步源。
//
// 为什么需要：多台机器上各自验证出来的 POC 互不可见，原来只能手工导出 JSON 再上传。
// 这里配好对端地址 + token，点一次「全部同步」就把对端新增/更新的条目合并进来。
//
// 合并语义（后端 kb.ImportOptions.ProtectLocal 实现）：
//   本地没有的      → 完整插入
//   本地已有的      → 内容字段按对端更新，但保留本地 verified / verified_note /
//                     hit_count / used_on —— 本机验证过的结论不会被对端「没验过」降级。

import * as React from "react";

import { DownloadCloudIcon, Loader2Icon, PlusIcon, RefreshCwIcon, Trash2Icon, WifiIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";

type KBSource = {
  id: string;
  name: string;
  url: string;
  token: string;
  enabled: boolean;
  last_sync_at?: string;
  last_result?: string;
  insecure?: boolean;
};

type SyncItemResult = {
  id: string;
  name: string;
  ok: boolean;
  error?: string;
  fetched: number;
  created: number;
  updated: number;
  skipped: number;
  failed: number;
};

const emptySource = (): KBSource => ({
  id: "",
  name: "",
  url: "",
  token: "",
  enabled: true,
  insecure: false,
});

export function KBSourcesDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (v: boolean) => void }) {
  const [sources, setSources] = React.useState<KBSource[]>([]);
  const [loading, setLoading] = React.useState(true);
  const [saving, setSaving] = React.useState(false);
  const [syncing, setSyncing] = React.useState(false);
  const [editing, setEditing] = React.useState<KBSource | null>(null);
  const [isNew, setIsNew] = React.useState(false);
  const [results, setResults] = React.useState<SyncItemResult[] | null>(null);
  // 连通性自检
  const [probing, setProbing] = React.useState(false);
  const [probe, setProbe] = React.useState<{
    ok: boolean; stage?: string; status?: number; count?: number;
    error?: string; hint?: string; elapsed_ms?: number;
  } | null>(null);
  // 本机的可达地址（帮用户判断该让对方填什么）
  const [localAddrs, setLocalAddrs] = React.useState<string[]>([]);

  React.useEffect(() => {
    if (!editing) {
      setProbe(null);
      return;
    }
    void api
      .systemNetwork?.()
      .then((n) => setLocalAddrs(n?.local_urls ?? []))
      .catch(() => setLocalAddrs([]));
  }, [editing]);

  async function runProbe() {
    if (!editing) return;
    setProbing(true);
    setProbe(null);
    try {
      const r = await api.kbProbeSource({
        url: editing.url,
        token: editing.token,
        insecure: !!editing.insecure,
      });
      setProbe(r);
      if (r.ok) toast.success(`连通正常，对端有 ${r.count ?? 0} 条`);
      else toast.error(r.error?.slice(0, 80) || "自检失败");
    } catch (e) {
      setProbe({ ok: false, error: (e as Error).message });
    } finally {
      setProbing(false);
    }
  }

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const r = await api.kbListSources();
      setSources(r.sources?.length ? r.sources : []);
    } catch (e) {
      // 知识库未启用时后端回 503，这里不打扰用户
      console.warn("[kb-sources] 读取失败", e);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function persist(next: KBSource[]) {
    setSaving(true);
    try {
      await api.kbSaveSources(next);
      await load();
      toast.success("知识源已保存");
    } catch (e) {
      toast.error("保存失败：" + (e as Error).message);
    } finally {
      setSaving(false);
    }
  }

  async function syncAll(ids?: string[]) {
    setSyncing(true);
    setResults(null);
    try {
      const r = await api.kbSync({ ids, full: false });
      setResults(r.results ?? []);
      const t = r.total ?? { created: 0, updated: 0, skipped: 0, failed: 0 };
      if ((r.results ?? []).every((x) => x.ok)) {
        toast.success(`同步完成：新增 ${t.created} · 更新 ${t.updated} · 跳过 ${t.skipped}`);
      } else {
        toast.warning("部分知识源同步失败，看下面的结果");
      }
      await load();
    } catch (e) {
      toast.error("同步失败：" + (e as Error).message);
    } finally {
      setSyncing(false);
    }
  }

  function submitEdit() {
    if (!editing) return;
    const url = editing.url.trim();
    if (!url) {
      toast.error("请填写对端地址");
      return;
    }
    if (!/^https?:\/\//.test(url)) {
      toast.error("地址要以 http:// 或 https:// 开头");
      return;
    }
    const next = isNew
      ? [...sources, { ...editing, url }]
      : sources.map((s) => (s.id === editing.id ? { ...editing, url } : s));
    setEditing(null);
    void persist(next);
  }

  function toggle(id: string, enabled: boolean) {
    void persist(sources.map((s) => (s.id === id ? { ...s, enabled } : s)));
  }

  function remove(id: string, name: string) {
    if (!window.confirm(`删除知识源「${name}」？本地已有的条目不受影响。`)) return;
    void persist(sources.filter((s) => s.id !== id));
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-2xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 text-base">
            <DownloadCloudIcon className="size-4 text-primary" />
            知识源
            {sources.length > 0 && (
              <Badge variant="secondary" className="text-[10px]">
                {sources.length}
              </Badge>
            )}
          </DialogTitle>
        </DialogHeader>
        <p className="text-[12px] leading-relaxed text-muted-foreground">
          配置其他 ARTEX 实例作为同步源。同步时按 <code className="text-foreground">code</code> 合并：
          本地已有的条目会更新内容，但<b className="text-foreground">保留本地的验证状态与使用计数</b>
          （本地验过的不会被对端「没验过」降级）。
        </p>
        <div className="grid gap-3">
        {loading ? (
          <div className="flex items-center gap-2 text-[13px] text-muted-foreground">
            <Loader2Icon className="size-3.5 animate-spin" />
            读取中…
          </div>
        ) : sources.length === 0 ? (
          <div className="rounded-md border border-dashed border-border/60 px-3 py-6 text-center text-[13px] text-muted-foreground">
            还没有配置知识源。可以在另一台 ARTEX 上用同一个账号密码登录，把它的地址和 token 填进来。
          </div>
        ) : (
          <div className="grid gap-2">
            {sources.map((s) => (
              <div
                key={s.id}
                className="flex flex-wrap items-center gap-2 rounded-md border border-border/60 px-3 py-2"
              >
                <Switch
                  checked={s.enabled}
                  disabled={saving}
                  onCheckedChange={(v) => toggle(s.id, v)}
                />
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-1.5 text-[13px] font-medium">
                    <span className="truncate">{s.name || s.url}</span>
                    {s.insecure && (
                      <Badge variant="outline" className="text-[10px]">
                        自签证书
                      </Badge>
                    )}
                  </div>
                  <div className="truncate text-[11px] text-muted-foreground">{s.url}</div>
                  {s.last_result && (
                    <div className="mt-0.5 text-[11px] text-muted-foreground">
                      {s.last_result}
                      {s.last_sync_at && (
                        <span className="ml-1 opacity-70">
                          · {s.last_sync_at.slice(0, 16).replace("T", " ")}
                        </span>
                      )}
                    </div>
                  )}
                </div>
                <Button
                  size="sm"
                  variant="outline"
                  disabled={syncing || !s.enabled}
                  onClick={() => void syncAll([s.id])}
                >
                  <RefreshCwIcon className="size-3.5" />
                  同步
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  aria-label="编辑"
                  onClick={() => {
                    setEditing({ ...s });
                    setIsNew(false);
                  }}
                >
                  ⋯
                </Button>
                <Button
                  size="icon"
                  variant="ghost"
                  aria-label="删除"
                  onClick={() => remove(s.id, s.name || s.url)}
                >
                  <Trash2Icon className="size-3.5" />
                </Button>
              </div>
            ))}
          </div>
        )}

        <div className="flex flex-wrap items-center gap-2">
          <Button
            size="sm"
            variant="outline"
            disabled={saving}
            onClick={() => {
              setEditing(emptySource());
              setIsNew(true);
            }}
          >
            <PlusIcon className="size-3.5" />
            添加知识源
          </Button>
          <Button
            size="sm"
            disabled={syncing || sources.filter((s) => s.enabled).length === 0}
            onClick={() => void syncAll()}
          >
            {syncing ? <Loader2Icon className="size-3.5 animate-spin" /> : <RefreshCwIcon className="size-3.5" />}
            全部同步
          </Button>
        </div>

        {results && results.length > 0 && (
          <div className="grid gap-1 rounded-md border border-border/60 bg-muted/30 px-3 py-2">
            <div className="text-[11px] font-medium text-muted-foreground">本次同步结果</div>
            {results.map((r) => (
              <div key={r.id} className="text-[11px]">
                <span className={r.ok ? "text-emerald-600 dark:text-emerald-400" : "text-rose-600 dark:text-rose-400"}>
                  {r.ok ? "✓" : "✕"} {r.name}
                </span>
                {r.ok ? (
                  <span className="text-muted-foreground">
                    {" "}
                    拉取 {r.fetched} · 新增 {r.created} · 更新 {r.updated} · 跳过 {r.skipped}
                    {r.failed > 0 && ` · 失败 ${r.failed}`}
                  </span>
                ) : (
                  <span className="text-muted-foreground"> {r.error}</span>
                )}
              </div>
            ))}
          </div>
        )}
        </div>

      <Dialog open={editing !== null} onOpenChange={(o) => !o && setEditing(null)}>
        <DialogContent className="sm:max-w-lg">
          <DialogHeader>
            <DialogTitle>{isNew ? "添加知识源" : "编辑知识源"}</DialogTitle>
          </DialogHeader>
          {editing && (
            <div className="grid gap-3">
              <div className="grid gap-1.5">
                <Label htmlFor="kb-src-name">名称（随便起，用于辨认）</Label>
                <Input
                  id="kb-src-name"
                  value={editing.name}
                  placeholder="例如 195 服务器"
                  onChange={(e) => setEditing({ ...editing, name: e.target.value })}
                />
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="kb-src-url">对端地址</Label>
                <Input
                  id="kb-src-url"
                  value={editing.url}
                  placeholder="http://195.72.188.127:8787"
                  onChange={(e) => setEditing({ ...editing, url: e.target.value })}
                />
                <p className="text-[11px] text-muted-foreground">
                  填<b className="text-foreground">对方</b>的 ARTEX 地址（不带 /api）。域名或 IP 都行，
                  例：<code>http://195.72.188.127:8787</code>、<code>https://kb.example.com</code>。
                </p>
                {localAddrs.length > 0 && (
                  <div className="rounded-md border border-border/50 bg-muted/20 px-2 py-1.5 text-[11px] leading-relaxed text-muted-foreground">
                    <div className="mb-0.5 font-medium text-foreground">
                      本机对外的地址（让对方填这个，别填 127.0.0.1）
                    </div>
                    {localAddrs.slice(0, 4).map((u) => (
                      <div key={u} className="font-mono">
                        {u}
                      </div>
                    ))}
                  </div>
                )}
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="kb-src-token">Token</Label>
                <Input
                  id="kb-src-token"
                  value={editing.token}
                  placeholder={isNew ? "kbshare_xxx（推荐）或对端登录 JWT" : "留空保持不变"}
                  onChange={(e) => setEditing({ ...editing, token: e.target.value })}
                />
                <div className="rounded-md border border-border/50 bg-muted/20 px-2 py-1.5 text-[11px] leading-relaxed text-muted-foreground">
                  <div className="mb-1 font-medium text-foreground">填什么（两种，推荐第一种）</div>
                  <div>
                    <b className="text-foreground">① 分享 token</b>（<code>kbshare_</code> 开头）——
                    让对端在「备份 → 分享给别人」里生成，只能读导出，不交账号。对方随时能撤销。
                  </div>
                  <div className="mt-1">
                    <b className="text-foreground">② 登录 JWT</b> ——
                    对端 <code>POST /api/auth/login</code> 拿到的那个。
                    <span className="text-rose-600 dark:text-rose-400">
                      等于把整个账号给对方，只在临时排障时用。
                    </span>
                  </div>
                </div>
              </div>
              <div className="flex flex-wrap items-center gap-2">
                <Button size="sm" variant="outline" disabled={probing} onClick={() => void runProbe()}>
                  {probing ? <Loader2Icon className="size-3.5 animate-spin" /> : <WifiIcon className="size-3.5" />}
                  测试连通
                </Button>
                <span className="text-[11px] text-muted-foreground">
                  只拉一次导出验凭据，不写入任何数据
                </span>
              </div>

              {probe && (
                <div
                  className={
                    "grid gap-0.5 rounded-md border px-3 py-2 text-[11px] leading-relaxed " +
                    (probe.ok
                      ? "border-emerald-500/40 bg-emerald-500/5"
                      : "border-rose-500/40 bg-rose-500/5")
                  }
                >
                  <div className={probe.ok ? "font-medium text-emerald-600 dark:text-emerald-400" : "font-medium text-rose-600 dark:text-rose-400"}>
                    {probe.ok ? "✓ 连通正常" : "✕ " + (probe.error || "自检失败")}
                  </div>
                  {probe.ok && (
                    <div className="text-muted-foreground">
                      对端有 {probe.count ?? 0} 条 · 耗时 {probe.elapsed_ms ?? 0} ms
                    </div>
                  )}
                  {!probe.ok && probe.hint && (
                    <div className="text-muted-foreground">→ {probe.hint}</div>
                  )}
                  {!probe.ok && probe.status && (
                    <div className="text-muted-foreground">HTTP {probe.status}</div>
                  )}
                </div>
              )}

              <div className="flex items-center justify-between gap-3 rounded-md border border-border/60 px-3 py-2">
                <div>
                  <div className="text-[13px]">允许自签证书</div>
                  <div className="text-[11px] text-muted-foreground">
                    对端是 https 且用自签证书时打开，否则同步会因证书校验失败
                  </div>
                </div>
                <Switch
                  checked={!!editing.insecure}
                  onCheckedChange={(v) => setEditing({ ...editing, insecure: v })}
                />
              </div>
            </div>
          )}
          <DialogFooter>
            <Button variant="outline" onClick={() => setEditing(null)}>
              取消
            </Button>
            <Button disabled={saving} onClick={submitEdit}>
              {saving ? <Loader2Icon className="size-3.5 animate-spin" /> : null}
              保存
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      </DialogContent>
    </Dialog>
  );
}
