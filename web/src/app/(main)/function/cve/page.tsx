"use client";

import * as React from "react";

import { DatabaseIcon, ExternalLinkIcon, RefreshCwIcon, SearchIcon, SquareIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { api, type CveItem, type CveStatus } from "@/lib/api";

// CVE 语料：与 18200 旧版相同的位置（侧边栏「资产情报 → 资产拦截」下方）与用法。
// 数据来自本地 redteam/cve.db（NVD 公共数据）；只读检索，不联网；更新由「更新语料」按钮
// 或宿主每日 04:20 的 cron 触发（NVD API 增量）。
export default function CveCorpusPage() {
  const [status, setStatus] = React.useState<CveStatus | null>(null);
  const [items, setItems] = React.useState<CveItem[] | null>(null);
  const [loading, setLoading] = React.useState(false);
  const [error, setError] = React.useState("");
  const [q, setQ] = React.useState("");
  const [vendor, setVendor] = React.useState("");
  const [year, setYear] = React.useState("");
  const [note, setNote] = React.useState("");
  const [syncing, setSyncing] = React.useState(false);

  const runSearch = React.useCallback(async (kw: string, vend: string, yr: string) => {
    setLoading(true);
    setError("");
    try {
      const r = await api.cveSearch({ q: kw.trim(), vendor: vend.trim(), year: yr.trim(), limit: 100 });
      setItems(r.items ?? []);
    } catch (e) {
      setError(e instanceof Error ? e.message : "检索失败");
      setItems([]);
    } finally {
      setLoading(false);
    }
  }, []);

  const refreshStatus = React.useCallback(async () => {
    try {
      const st = await api.cveStatus();
      setStatus(st);
      if (st.enabled && st.syncing) setSyncing(true);
      return st;
    } catch (e) {
      setStatus({ enabled: false, hint: "CVE 语料状态读取失败：" + (e instanceof Error ? e.message : "未知错误") });
      return null;
    }
  }, []);

  React.useEffect(() => {
    let alive = true;
    (async () => {
      const st = await refreshStatus();
      if (alive && st?.enabled) await runSearch("", "", "");
    })();
    return () => {
      alive = false;
    };
  }, [refreshStatus, runSearch]);

  // 同步进行中：每 3 秒轮询一次；结束（完成或停止）后刷新状态与列表。
  React.useEffect(() => {
    if (!syncing) return;
    let stopped = false;
    const timer = window.setInterval(async () => {
      try {
        const s = await api.cveSyncStatus();
        if (stopped) return;
        if (s.message) setNote(s.message);
        if (!s.running) {
          window.clearInterval(timer);
          setSyncing(false);
          setNote(s.message || "同步结束");
          await refreshStatus();
          await runSearch(q, vendor, year);
        }
      } catch {
        // 轮询偶发失败不打断；下一轮继续
      }
    }, 3000);
    return () => {
      stopped = true;
      window.clearInterval(timer);
    };
  }, [syncing, q, vendor, year, refreshStatus, runSearch]);

  async function handleSearch() {
    setNote("");
    await runSearch(q, vendor, year);
  }

  async function handleSync() {
    setError("");
    setNote("正在从 NVD 拉取增量（无 API key 时限速约 6 秒/页，一般 10~60 秒）…");
    try {
      await api.cveSyncStart();
      setSyncing(true);
    } catch (e) {
      const msg = e instanceof Error ? e.message : "启动同步失败";
      if (msg.includes("已有同步")) {
        setSyncing(true);
        setNote("已有同步任务在运行，正在等待它完成…");
      } else {
        setNote("");
        setError("启动同步失败：" + msg);
      }
    }
  }

  async function handleStop() {
    try {
      await api.cveSyncStop();
      setNote("正在停止…");
    } catch (e) {
      setError("停止失败：" + (e instanceof Error ? e.message : "未知错误"));
    }
  }

  const years = status?.years ?? [];

  return (
    <div data-content-padding="false" className="flex min-h-0 flex-1 flex-col overflow-hidden">
      {/* 头部：标题 + 总数 + 年份分布 + 同步控制 */}
      <div className="border-b px-4 py-3 md:px-6 md:py-4">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
          <h1 className="text-base font-semibold tracking-tight">CVE 语料</h1>
          {status?.enabled && status.total ? (
            <Badge variant="secondary" className="text-xs font-normal tabular-nums">
              {status.total.toLocaleString()} 条
            </Badge>
          ) : null}
          <div className="ml-auto flex flex-wrap items-center gap-2">
            {status?.enabled ? (
              <>
                {syncing ? (
                  <Button size="sm" variant="outline" className="h-7 gap-1 px-2.5 text-xs" onClick={handleStop}>
                    <SquareIcon className="size-3" /> 停止同步
                  </Button>
                ) : (
                  <Button
                    size="sm"
                    variant="outline"
                    className="h-7 gap-1 px-2.5 text-xs"
                    onClick={handleSync}
                    title={status.last_sync ? `上次同步：${status.last_sync}` : "从 NVD 官方 API 拉取最近的变更"}
                  >
                    <RefreshCwIcon className="size-3" /> 更新语料
                  </Button>
                )}
                <span
                  className="hidden items-center rounded-md border border-emerald-500/40 bg-emerald-50 px-2 py-0.5 text-xs text-emerald-700 sm:inline-flex dark:bg-emerald-950/30 dark:text-emerald-400"
                  title="宿主 cron 每日 04:20 自动增量；也可点「更新语料」手动触发"
                >
                  自动·每日 04:20
                </span>
              </>
            ) : null}
            {years.map((y) => {
              const [yr, cnt] = y.split(":");
              return (
                <span
                  key={y}
                  className="hidden rounded-md border border-border px-2 py-0.5 font-mono text-xs text-muted-foreground sm:inline-flex"
                >
                  {yr}
                  <span className="ml-1 text-muted-foreground/60">{cnt}</span>
                </span>
              );
            })}
          </div>
        </div>
        <p className="mt-1.5 text-xs leading-relaxed text-muted-foreground">
          公开 CVE（NVD 官方数据）· 本地离线检索，不联网 · 只有描述和参考链接，不含利用代码
          {status?.last_sync ? ` · 最近同步 ${status.last_sync.replace("T", " ").replace("Z", " UTC")}` : ""}
        </p>
      </div>

      {status && !status.enabled ? (
        <div className="flex flex-1 items-center justify-center p-6">
          <div className="max-w-md text-center">
            <DatabaseIcon className="mx-auto mb-3 size-8 text-muted-foreground" />
            <p className="text-sm font-medium">本部署未附带 CVE 语料</p>
            <p className="mt-2 text-sm leading-relaxed text-muted-foreground">
              {status.hint || "把 cve.db 放到 redteam/ 目录下，重启 ARTEX 即可。"}
            </p>
          </div>
        </div>
      ) : (
        <>
          {/* 筛选栏 */}
          <div className="flex flex-wrap items-center gap-2 border-b px-4 py-3 md:px-6">
            <div className="relative min-w-[220px] flex-1">
              <SearchIcon className="pointer-events-none absolute top-1/2 left-3 size-4 -translate-y-1/2 text-muted-foreground" />
              <Input
                className="h-9 pl-9 text-sm"
                placeholder="产品名 / 组件 / 漏洞类型，如 PAN-OS、Struts2、command injection，回车"
                value={q}
                onChange={(e) => setQ(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter") void handleSearch();
                }}
              />
            </div>
            <Input
              className="h-9 w-36 text-sm"
              placeholder="厂商（可选）"
              value={vendor}
              onChange={(e) => setVendor(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void handleSearch();
              }}
            />
            <Input
              className="h-9 w-24 text-sm"
              placeholder="年份"
              inputMode="numeric"
              value={year}
              onChange={(e) => setYear(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") void handleSearch();
              }}
            />
            <Button size="sm" className="h-9 px-4 text-sm" onClick={() => void handleSearch()} disabled={loading}>
              {loading ? "查询中…" : "检索"}
            </Button>
          </div>

          {error ? (
            <div className="border-b bg-red-50 px-4 py-2.5 text-sm text-red-700 md:px-6 dark:bg-red-950/30 dark:text-red-400">
              {error}
            </div>
          ) : null}
          {note ? (
            <div className="border-b bg-muted/50 px-4 py-2 text-sm text-muted-foreground md:px-6">{note}</div>
          ) : null}

          {/* 结果区 */}
          <div className="min-h-0 flex-1 overflow-y-auto">
            {loading && items === null ? (
              <div className="flex items-center justify-center gap-2 p-10 text-sm text-muted-foreground">
                <Spinner /> 正在加载…
              </div>
            ) : items === null ? (
              <div className="p-10 text-center text-sm leading-7 text-muted-foreground">正在加载…</div>
            ) : items.length === 0 ? (
              <div className="p-10 text-center text-sm leading-7 text-muted-foreground">
                没有命中。换个写法试试：
                <br />
                · 产品名去掉版本号（&quot;Log4j&quot; 而不是 &quot;Log4j 2.14.1&quot;）
                <br />
                · 用厂商名（厂商填 &quot;Apache&quot;）
                <br />
                · 只留一个关键词
              </div>
            ) : (
              <div>
                <div className="sticky top-0 z-10 border-b bg-muted/80 px-4 py-2 text-xs text-muted-foreground backdrop-blur md:px-6">
                  命中 {items.length} 条{items.length >= 100 ? "（已截断到 100 条，加条件缩小范围）" : ""}
                </div>
                {items.map((it) => {
                  const refs = it.refs ?? [];
                  const desc = it.desc.length > 240 ? it.desc.slice(0, 240) + "…" : it.desc;
                  return (
                    <div
                      key={it.id}
                      className="border-b px-4 py-4 transition-colors last:border-b-0 hover:bg-muted/30 md:px-6"
                    >
                      <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
                        <span className="font-mono text-sm font-semibold tracking-tight">{it.id}</span>
                        {it.published ? (
                          <span className="font-mono text-xs text-muted-foreground">{it.published}</span>
                        ) : null}
                        {it.vendor ? (
                          <Badge variant="secondary" className="max-w-[280px] truncate text-xs font-normal" title={it.vendor}>
                            {it.vendor}
                          </Badge>
                        ) : null}
                        {it.products ? (
                          <span className="text-xs text-muted-foreground" title={it.products}>
                            {it.products.length > 120 ? it.products.slice(0, 120) + "…" : it.products}
                          </span>
                        ) : null}
                      </div>
                      <p
                        className="mt-2 text-[13px] leading-6 text-foreground/85"
                        style={{
                          display: "-webkit-box",
                          WebkitLineClamp: 3,
                          WebkitBoxOrient: "vertical",
                          overflow: "hidden",
                        }}
                        title={it.desc}
                      >
                        {desc}
                      </p>
                      {refs.length ? (
                        <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1.5">
                          {refs.slice(0, 2).map((u) => (
                            <a
                              key={u}
                              href={u}
                              target="_blank"
                              rel="noreferrer"
                              className="inline-flex max-w-[340px] items-center gap-1 truncate text-xs text-muted-foreground hover:text-foreground hover:underline"
                              title={u}
                            >
                              <ExternalLinkIcon className="size-3 shrink-0" />
                              {u.replace(/^https?:\/\//, "")}
                            </a>
                          ))}
                          {refs.length > 2 ? (
                            <span className="text-xs text-muted-foreground/70">+{refs.length - 2} 个参考</span>
                          ) : null}
                        </div>
                      ) : null}
                    </div>
                  );
                })}
              </div>
            )}
          </div>
        </>
      )}
    </div>
  );
}
