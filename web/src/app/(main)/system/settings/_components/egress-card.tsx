"use client";

// 「出口 IP」设置卡：顶栏显示的开关 + 全局代理连通性测试。
//
// 探测走 POST /api/settings/proxy/test（server/egress_probe.go），带**输入框里的
// 当前值**（未保存也能测），结果按 checks 列表渲染：① 直连 一行、② 经全局代理 一行。
// warnings 是后端算好的"看数字容易忽略"的提醒，必须显式展示，不能只放在 tooltip 里。

import * as React from "react";

import { CheckCircle2Icon, Globe2Icon, Loader2Icon, Trash2Icon, TriangleAlertIcon, XCircleIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import {
  EGRESS_CHANGED_EVENT,
  type EgressCheck,
  type EgressProxyList,
  type EgressReport,
  activateEgressProxy,
  createEgressProxy,
  deleteEgressProxy,
  listEgressProxies,
  maskProxy,
  notifyEgressChanged,
  readEgressSettings,
  saveEgressVisibility,
  testEgressProxy,
  updateEgressProxy,
} from "@/lib/egress";
import { cn } from "@/lib/utils";

// 一行结果的"小字说明"：跳过说原因，失败说 error，成功说 路径 + 延迟。
function checkMeta(check: EgressCheck): string {
  if (check.skipped) return check.skip_reason ?? "未测试";
  if (!check.result.ok) return check.result.error ?? "探测失败";
  return [check.result.via_label ?? check.result.via, `${check.result.latency_ms} ms`].filter(Boolean).join(" · ");
}

function checkValue(check: EgressCheck): string {
  if (check.skipped) return "未测试";
  if (!check.result.ok) return "失败";
  return check.result.exit_ip ?? "已连通";
}

function CheckRow({ check }: { check: EgressCheck }) {
  const ok = !check.skipped && check.result.ok;
  // 三态图标用 if/else 定，避免嵌套三元（biome noNestedTernary）。
  let StatusIcon = XCircleIcon;
  let statusClass = "text-destructive";
  if (check.skipped) {
    StatusIcon = TriangleAlertIcon;
    statusClass = "text-muted-foreground";
  } else if (ok) {
    StatusIcon = CheckCircle2Icon;
    statusClass = "text-emerald-600 dark:text-emerald-500";
  }
  return (
    <div className="flex items-start justify-between gap-3 rounded-md border px-3 py-2">
      <div className="flex min-w-0 items-start gap-2">
        <StatusIcon className={cn("mt-0.5 size-3.5 shrink-0", statusClass)} aria-hidden="true" />
        <div className="min-w-0">
          <p className="text-sm">{check.label}</p>
          <p className="text-muted-foreground text-xs">{checkMeta(check)}</p>
          {!check.skipped && check.path ? (
            <p className="text-muted-foreground text-xs">实际探测地址：{maskProxy(check.path)}</p>
          ) : null}
        </div>
      </div>
      <span
        className={cn(
          "shrink-0 font-mono text-sm tabular-nums",
          check.skipped && "text-muted-foreground",
          !check.skipped && !ok && "text-destructive",
        )}
      >
        {checkValue(check)}
      </span>
    </div>
  );
}

function Warnings({ warnings }: { warnings: string[] }) {
  if (!warnings.length) return null;
  return (
    <div className="flex flex-col gap-1.5 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-2">
      {warnings.map((warning) => (
        <p key={warning} className="flex items-start gap-1.5 text-xs text-amber-700 dark:text-amber-400">
          <TriangleAlertIcon className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
          <span className="min-w-0">{warning}</span>
        </p>
      ))}
    </div>
  );
}

export function EgressCard({ globalProxy, loaded }: { globalProxy: string; loaded: boolean }) {
  const [enabled, setEnabled] = React.useState(false);
  const [savingEnabled, setSavingEnabled] = React.useState(false);
  const [testing, setTesting] = React.useState(false);
  const [report, setReport] = React.useState<EgressReport | null>(null);
  const [error, setError] = React.useState<string | null>(null);

  // 开关的真相在后端 settings；卡片只做一次初始化，之后以 PUT 的回显为准。
  React.useEffect(() => {
    let cancelled = false;
    readEgressSettings()
      .then((next) => {
        if (!cancelled) setEnabled(next.enabled);
      })
      .catch(() => undefined);
    return () => {
      cancelled = true;
    };
  }, []);

  const toggleEnabled = (next: boolean) => {
    setSavingEnabled(true);
    saveEgressVisibility(next)
      .then((state) => {
        setEnabled(state.enabled);
        // 顶栏挂在 MainContent 里，这里广播一声让它立刻跟随。
        notifyEgressChanged();
        toast.success(state.enabled ? "已在顶栏显示出口 IP" : "已关闭顶栏出口 IP 显示");
      })
      .catch((e) => toast.error("保存顶栏出口 IP 设置失败：" + (e as Error).message))
      .finally(() => setSavingEnabled(false));
  };

  const runTest = () => {
    setTesting(true);
    setError(null);
    // 带当前输入框的值：未保存也能测（后端会再提示"尚未保存"）。
    testEgressProxy({ global_proxy: globalProxy.trim() })
      .then((next) => {
        setReport(next);
        if (next.ok) toast.success("出口探测完成");
        else toast.error("出口探测完成，但结果不可用");
      })
      .catch((e) => {
        setReport(null);
        setError((e as Error).message);
        toast.error("出口探测失败：" + (e as Error).message);
      })
      .finally(() => setTesting(false));
  };

  return (
    <Card className="min-w-0" id="egress-ip">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <Globe2Icon className="size-4" />
          出口 IP
        </CardTitle>
        <CardDescription className="text-[13px] leading-relaxed">
          用一次真实请求问"外界看到的源 IP 是多少"：① 直连 一行、② 经全局代理 一行。 两边不一样才说明代理真的生效。
          <br />
          开启下面的开关后，顶栏中部会常驻一个 <code>出口 x.x.x.x</code>，鼠标悬停看细节。
          <br />
          <b>探测会真实出网</b>：默认访问 <code>api.ipify.org</code> 等公共回显服务，失败自动换下一个。
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {/* 出口 IP 已改为强制常开（后端读取恒 true、写入忽略），开关撤掉。 */}
        <div className="flex items-center gap-2 rounded-md border px-3 py-2">
          <span className="size-2 shrink-0 rounded-full bg-emerald-500" aria-hidden="true" />
          <span className="text-sm">顶栏常驻出口 IP</span>
          <span className="text-muted-foreground text-xs">（内置固定开启，不可关闭）</span>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" variant="secondary" onClick={runTest} disabled={!loaded || testing}>
            {testing ? (
              <>
                <Loader2Icon className="size-3.5 animate-spin" aria-hidden="true" />
                测试中…
              </>
            ) : (
              "测试代理连通性"
            )}
          </Button>
          <span className="text-muted-foreground text-xs">
            {globalProxy.trim() ? `测试对象：${maskProxy(globalProxy.trim())}` : "输入框为空 → 只测直连"}
          </span>
        </div>

        {error ? <p className="text-destructive text-xs">探测请求失败：{error}</p> : null}

        {report ? (
          <div className="flex flex-col gap-2">
            {report.checks.map((check) => (
              <CheckRow key={check.key} check={check} />
            ))}
            <Warnings warnings={report.warnings ?? []} />
            <p className="text-muted-foreground text-xs leading-relaxed">
              流量捕获：{report.capture ? "已开启（② 可能经过记录代理）" : "已关闭"}
              {report.agent_proxy ? ` · Agent 实际出口：${report.agent_proxy}` : " · Agent 当前走直连"}
            </p>
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}

// ── 出口列表 ──────────────────────────────────────────────────────────

function EgressProxyPicker({ globalProxy, onSwitched }: { globalProxy: string; onSwitched?: () => void }) {
  const [list, setList] = React.useState<EgressProxyList | null>(null);
  const [busy, setBusy] = React.useState<string>("");
  const [err, setErr] = React.useState("");
  const [adding, setAdding] = React.useState(false);
  const [draft, setDraft] = React.useState({ name: "", url: "", note: "" });

  const reload = React.useCallback(async () => {
    try {
      setList(await listEgressProxies());
      setErr("");
    } catch (cause) {
      setErr(cause instanceof Error ? cause.message : "读取失败");
    }
  }, []);

  React.useEffect(() => {
    void reload();
  }, [reload]);

  // 别处（顶栏）切了出口也同步刷新
  React.useEffect(() => {
    const onChanged = () => void reload();
    window.addEventListener(EGRESS_CHANGED_EVENT, onChanged);
    return () => window.removeEventListener(EGRESS_CHANGED_EVENT, onChanged);
  }, [reload]);

  const activate = async (id: string) => {
    setBusy(id);
    try {
      await activateEgressProxy(id);
      await reload();
      onSwitched?.();
    } catch (cause) {
      setErr(cause instanceof Error ? cause.message : "切换失败");
    } finally {
      setBusy("");
    }
  };

  const add = async () => {
    if (!draft.name.trim()) {
      setErr("出口名称不能为空");
      return;
    }
    setBusy("new");
    try {
      await createEgressProxy({ name: draft.name.trim(), url: draft.url.trim(), note: draft.note.trim() });
      setDraft({ name: "", url: "", note: "" });
      setAdding(false);
      await reload();
    } catch (cause) {
      setErr(cause instanceof Error ? cause.message : "新增失败");
    } finally {
      setBusy("");
    }
  };

  const remove = async (id: string, name: string) => {
    if (!window.confirm(`确定删除出口「${name}」？`)) return;
    setBusy(id);
    try {
      await deleteEgressProxy(id);
      await reload();
    } catch (cause) {
      setErr(cause instanceof Error ? cause.message : "删除失败");
    } finally {
      setBusy("");
    }
  };

  const items = list?.items ?? [];
  const activeId = list?.active_id ?? "";
  const currentUrl = (list?.current_url ?? globalProxy).trim();

  return (
    <div className="flex flex-col gap-2 rounded-md border px-3 py-2">
      <div className="flex items-center justify-between gap-2">
        <Label className="text-sm font-normal">出口列表</Label>
        <Button type="button" variant="ghost" size="sm" onClick={() => setAdding((v) => !v)} disabled={!!busy}>
          {adding ? "取消" : "+ 新增出口"}
        </Button>
      </div>
      <p className="text-muted-foreground text-xs leading-relaxed">
        选中哪个，所有目标流量就走哪个。切换只改全局代理地址，正在跑的任务下一跳即生效。
      </p>

      {items.length === 0 ? (
        <p className="text-muted-foreground text-xs">{list ? "还没有出口，点右上角新增一条。" : "读取中…"}</p>
      ) : (
        <ul className="flex flex-col gap-1.5">
          {items.map((item) => {
            const isActive = activeId === item.id;
            // 没有 active_id 时（手工配的代理）退化成按地址比对，至少能标出"正在用"。
            const inUse = isActive || (!activeId && item.url.trim() === currentUrl);
            return (
              <li
                key={item.id}
                className={cn(
                  "flex items-center gap-2 rounded-md border px-2 py-1.5",
                  inUse && "border-emerald-500/40 bg-emerald-500/5",
                )}
              >
                <button
                  type="button"
                  onClick={() => void activate(item.id)}
                  disabled={!!busy || inUse}
                  className="min-w-0 flex-1 text-left"
                  title={inUse ? "当前生效" : "点击切换到这个出口"}
                >
                  <span className="flex items-center gap-2">
                    <span className="truncate text-sm font-medium">{item.name}</span>
                    {inUse ? (
                      <span className="shrink-0 rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] text-emerald-600 dark:text-emerald-400">
                        使用中
                      </span>
                    ) : null}
                    {busy === item.id ? <Loader2Icon className="size-3 animate-spin" /> : null}
                  </span>
                  <span className="mt-0.5 block truncate font-mono text-muted-foreground text-xs">
                    {item.url.trim() ? maskProxy(item.url) : "直连（不使用代理）"}
                    {item.note ? ` · ${item.note}` : ""}
                  </span>
                </button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  onClick={() => void remove(item.id, item.name)}
                  disabled={!!busy}
                  aria-label={`删除出口 ${item.name}`}
                >
                  <Trash2Icon className="size-3.5" />
                </Button>
              </li>
            );
          })}
        </ul>
      )}

      {adding ? (
        <div className="flex flex-col gap-1.5 rounded-md border border-dashed px-2 py-2">
          <Input
            value={draft.name}
            onChange={(e) => setDraft((d) => ({ ...d, name: e.target.value }))}
            placeholder="名称，如「香港 1」「本机 clash」"
            className="h-8"
          />
          <Input
            value={draft.url}
            onChange={(e) => setDraft((d) => ({ ...d, url: e.target.value }))}
            placeholder="http://127.0.0.1:7892 或 socks5://1.2.3.4:1080（留空 = 直连）"
            className="h-8 font-mono text-xs"
          />
          <Input
            value={draft.note}
            onChange={(e) => setDraft((d) => ({ ...d, note: e.target.value }))}
            placeholder="备注（可选）"
            className="h-8"
          />
          <Button type="button" size="sm" onClick={() => void add()} disabled={!!busy} className="self-start">
            {busy === "new" ? <Loader2Icon className="size-3.5 animate-spin" /> : "保存"}
          </Button>
        </div>
      ) : null}

      {err ? <p className="text-destructive text-xs">{err}</p> : null}
    </div>
  );
}
