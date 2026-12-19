"use client";

// MCP 安装说明 —— 四组常见 MCP 的接入步骤，每组带可复制的配置和连通性检测。
//
// 为什么放在页面里而不是外部文档：配 MCP 的人正在这个表单前面，跳出去看文档
// 再回来是最容易出错的环节（复制漏一个字段、token 少一段）。这里直接给能
// 粘的 JSON，粘完点「测试连接」当场知道通不通。
//
// 内容刻意做浅：ScopeSentry 只说「先去把平台跑起来，再回来填 URL 和 Key」，
// 不写 docker compose 和反代配置 —— 那部分随版本变，写在产品里很快过时。

import * as React from "react";
import {
  ChevronDownIcon,
  CopyIcon,
  CheckIcon,
  Loader2Icon,
  PlugZapIcon,
  CircleCheckIcon,
  CircleXIcon,
  CornerDownLeftIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { api } from "@/lib/api";
import type { MCPServer } from "@/lib/types";
import { cn } from "@/lib/utils";

type ProbeState =
  | { status: "idle" }
  | { status: "running" }
  | { status: "ok"; ms: number; count: number; tools: string[] }
  | { status: "fail"; error: string };

type Guide = {
  key: string;
  title: string;
  tag: string;
  summary: string;
  steps: string[];
  /** 可以直接粘进「新建 MCP」表单的配置；stdio 用 command/args，http 用 url/env */
  config: {
    name: string;
    transport: "http" | "sse" | "stdio";
    command?: string;
    args?: string[];
    url?: string;
    env?: Record<string, string>;
  };
  /** 连上之后应该看到哪些工具名，用来确认「不是连上了别的服务」 */
  expectTools?: string[];
  /** 探的是已保存的那条记录，而不是卡片里的占位配置（内置 fofa 就是这种） */
  probeSavedName?: string;
  note?: string;
};

const GUIDES: Guide[] = [
  {
    key: "scopesentry",
    title: "ScopeSentry",
    tag: "需先部署平台",
    summary:
      "ScopeSentry 是独立的资产测绘与扫描平台，MCP 端点是它自带的。所以顺序是：先把平台跑起来 → 在它的 Web 界面建 API Key → 再回来这里填 URL 和 Key。它自己要有 MongoDB、Redis、服务端和扫描节点，完整步骤见它仓库里的《部署说明》。",
    steps: [
      "部署 ScopeSentry 并启动（MongoDB + Redis + 服务端 + 扫描节点，详见它仓库的《部署说明》）",
      "登录它的 Web 界面 → 配置中心 → API Key 管理 → 新建，起个名字，复制返回的 ssk_... 字符串（只显示一次）",
      "回到这里「新建 MCP」，传输方式选 HTTP，URL 填 http://<主机>:8082/mcp",
      "在「环境变量」里加一条：X-API-Key = ssk_你的密钥",
      "点下面的「测试连接」，连上后再保存",
    ],
    config: {
      name: "scopesentry",
      transport: "http",
      url: "http://<主机>:8082/mcp",
      env: { "X-API-Key": "ssk_你的密钥" },
    },
    expectTools: ["list_projects", "list_assets", "create_scan_task"],
    note: "端口不一定是 8082，以实际监听为准。能走 https 就走（Key 是明文头，走公网会裸奔），路径也要按反代的来。Key 没有权限分级，一把就是全权——建任务、加资产都能干，泄漏了要立刻在那边删掉。",
  },
  {
    key: "fofa",
    title: "FOFA（内置）",
    tag: "已自动注册",
    summary:
      "随程序自带，启动时自动注册，不需要手动新建。只要把 FOFA 的邮箱和 Key 填进去就能用。",
    steps: [
      "在上面列表里找到名为 fofa 的那条（已经存在，不用新建）",
      "点编辑，把环境变量 FOFA_EMAIL 和 FOFA_KEY 填成你自己的",
      "保存后点「刷新工具」，能看到 fofa_search 之类的工具就通了",
    ],
    config: {
      name: "fofa",
      transport: "stdio",
      command: "python",
      args: ["<部署根>/data/tools/mcp/fofa_mcp.py"],
      env: { FOFA_EMAIL: "你的邮箱", FOFA_KEY: "你的Key" },
    },
    probeSavedName: "fofa",
    note: "列表里那条已经指向本机的真实解释器和脚本路径，所以这里是「测试连接」现有那条，不用照抄下面的占位符。python 在 Linux / macOS 上一般叫 python3。",
  },
  {
    key: "playwright",
    title: "Playwright",
    tag: "浏览器自动化",
    summary:
      "让 Agent 能真的开浏览器点页面。用 npx 起一个本地 stdio 进程，需要在机器上装好 Node.js。",
    steps: [
      "确认机器上能用 node 和 npx（node -v 有输出即可）",
      "新建 MCP，传输方式选 STDIO，命令填 npx",
      "参数依次填：-y、@playwright/mcp@latest、--headless",
      "保存后点「刷新工具」，出现 browser_navigate 之类就通了",
    ],
    config: {
      name: "playwright",
      transport: "stdio",
      command: "npx",
      args: ["-y", "@playwright/mcp@latest", "--headless"],
    },
    expectTools: ["browser_navigate", "browser_click", "browser_snapshot"],
    note: "第一次运行会下载浏览器内核（几百 MB），所以第一次「测试连接」常常一分多钟还在转 —— 那是在下载，不是网络不通。本机已有 browser 那条（同源）的话，不装也能用。",
  },
  {
    key: "custom",
    title: "其他 MCP",
    tag: "通用模板",
    summary:
      "任何标准 MCP 服务都能接。按它文档里给的启动方式选一种：HTTP/SSE 填 URL，STDIO 填命令和参数。",
    steps: [
      "看对方文档说用什么传输：给了 URL 就是 HTTP 或 SSE，给的是命令行就是 STDIO",
      "需要鉴权的，把凭据按它要求的形式放进「环境变量」——HTTP 通常是一条 Authorization 头",
      "STDIO 的命令要用绝对路径或已在 PATH 里的名字，参数一行一个",
      "保存前先点「测试连接」，确认能握手再保存",
    ],
    config: {
      name: "my-mcp",
      transport: "http",
      url: "http://127.0.0.1:3000/mcp",
      env: { Authorization: "Bearer <token>" },
    },
    note: "私有 CA 或自签证书的 HTTPS 端点，勾上「跳过证书校验」。",
  },
];

function CopyBtn({ text, label }: { text: string; label?: string }) {
  const [done, setDone] = React.useState(false);
  return (
    <Button
      type="button"
      variant="ghost"
      size="xs"
      className="h-6 shrink-0 px-1.5 text-[11px]"
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(text);
          setDone(true);
          setTimeout(() => setDone(false), 1500);
          toast.success("已复制");
        } catch {
          toast.error("复制失败，请手动选中");
        }
      }}
    >
      {done ? <CheckIcon className="size-3" /> : <CopyIcon className="size-3" />}
      {label ?? "复制"}
    </Button>
  );
}

function GuideCard({
  g,
  saved,
  onFill,
}: {
  g: Guide;
  saved?: MCPServer;
  onFill: (c: Guide["config"]) => void;
}) {
  const [open, setOpen] = React.useState(false);
  const [probe, setProbe] = React.useState<ProbeState>({ status: "idle" });

  const cfgJSON = React.useMemo(() => {
    const c = g.config;
    const o: Record<string, unknown> = { name: c.name, transport: c.transport };
    if (c.url) o.url = c.url;
    if (c.command) o.command = c.command;
    if (c.args?.length) o.args = c.args;
    if (c.env && Object.keys(c.env).length) o.env = c.env;
    return JSON.stringify(o, null, 2);
  }, [g.config]);

  async function runProbe() {
    // 内置 fofa 那条已经指向本机真实路径，探它比探卡片里的占位符有意义。
    if (g.probeSavedName) {
      if (!saved) {
        setProbe({ status: "fail", error: `列表里没有 ${g.probeSavedName} 这一条，先看页面顶部的提示` });
        return;
      }
    }
    setProbe({ status: "running" });
    try {
      const r = g.probeSavedName
        ? await api.refreshMcpServer(saved!.id).then(
            (t) =>
              ({
                ok: true,
                latency_ms: 0,
                tool_count: t.length,
                tools: t.map((x) => x.name),
                error: undefined as string | undefined,
              }),
          )
        : await api.probeMcp({
            name: g.config.name,
            transport: g.config.transport,
            command: g.config.command,
            args: g.config.args,
            env: g.config.env,
            url: g.config.url,
          });
      if (r.ok) {
        setProbe({
          status: "ok",
          ms: r.latency_ms ?? 0,
          count: r.tool_count ?? 0,
          tools: r.tools ?? [],
        });
      } else {
        setProbe({ status: "fail", error: r.error || "未知错误" });
      }
    } catch (e) {
      setProbe({ status: "fail", error: (e as Error).message });
    }
  }

  return (
    <div className="rounded-lg border">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center gap-2 px-3 py-2.5 text-left hover:bg-muted/40"
      >
        <ChevronDownIcon
          className={cn("size-4 shrink-0 text-muted-foreground transition-transform", open && "rotate-180")}
        />
        <span className="shrink-0 text-sm font-medium whitespace-nowrap">{g.title}</span>
        <span className="shrink-0 rounded bg-muted px-1.5 py-0.5 text-[10px] whitespace-nowrap text-muted-foreground">
          {g.tag}
        </span>
        {!open && <span className="ml-auto truncate text-xs text-muted-foreground">{g.summary.slice(0, 40)}…</span>}
      </button>

      {open && (
        <div className="border-t px-3 py-3">
          <p className="text-xs leading-relaxed text-muted-foreground">{g.summary}</p>

          <ol className="mt-2.5 flex flex-col gap-1">
            {g.steps.map((s, i) => (
              <li key={i} className="flex gap-2 text-xs leading-relaxed">
                <span className="mt-px shrink-0 font-mono text-muted-foreground/70">{i + 1}.</span>
                <span>{s}</span>
              </li>
            ))}
          </ol>

          <div className="mt-3 rounded-md border bg-muted/30">
            <div className="flex items-center justify-between border-b px-2 py-1">
              <span className="text-[11px] font-medium text-muted-foreground">
                配置
                {cfgJSON.includes("<") && (
                  <span className="ml-1.5 text-amber-600 dark:text-amber-400">
                    &lt;&gt; 内是占位符，粘进去要替换成实际值
                  </span>
                )}
              </span>
              <CopyBtn text={cfgJSON} />
            </div>
            <pre className="max-h-64 overflow-auto px-2 py-1.5 text-[11px] leading-relaxed">
              <code className="font-mono whitespace-pre">{cfgJSON}</code>
            </pre>
          </div>

          {g.note && (
            <p className="mt-2 text-[11px] leading-relaxed text-amber-600 dark:text-amber-400">{g.note}</p>
          )}

          <div className="mt-3 flex items-center gap-2">
            <Button type="button" variant="outline" size="sm" onClick={() => onFill(g.config)}>
              <CornerDownLeftIcon className="size-3.5" />
              填入表单
            </Button>
            <Button
              type="button"
              variant="outline"
              size="sm"
              disabled={probe.status === "running"}
              onClick={() => void runProbe()}
            >
              {probe.status === "running" ? (
                <Loader2Icon className="size-3.5 animate-spin" />
              ) : (
                <PlugZapIcon className="size-3.5" />
              )}
              测试连接
            </Button>
            {probe.status === "ok" && (
              <span className="flex items-center gap-1 text-xs text-emerald-600 dark:text-emerald-400">
                <CircleCheckIcon className="size-3.5" />
                通 · {g.probeSavedName ? "已刷新 · " : `${probe.ms}ms · `}发现 {probe.count} 个工具
              </span>
            )}
            {probe.status === "fail" && (
              <span className="flex min-w-0 items-center gap-1 text-xs text-destructive">
                <CircleXIcon className="size-3.5 shrink-0" />
                连不上
              </span>
            )}
          </div>

          {probe.status === "fail" && (
            <p className="mt-1.5 rounded border border-destructive/30 bg-destructive/5 px-2 py-1.5 text-[11px] leading-relaxed break-words text-destructive">
              {probe.error}
            </p>
          )}

          {probe.status === "ok" && probe.tools.length > 0 && (
            <>
              <div className="mt-2 flex flex-wrap gap-1">
                {probe.tools.slice(0, 20).map((t) => (
                  <span key={t} className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px]">
                    {t}
                  </span>
                ))}
                {probe.tools.length > 20 && (
                  <span className="text-[10px] text-muted-foreground">等 {probe.tools.length} 个</span>
                )}
              </div>
              <p className="mt-1.5 text-[11px] leading-relaxed text-muted-foreground">
                工具名会自动加 <code className="font-mono">mcp__{g.config.name}__</code> 前缀，
                插件里按这个全名引用。
                {g.expectTools?.length ? (
                  <>
                    {" "}
                    应至少能看到{" "}
                    {g.expectTools.map((e, i) => (
                      <React.Fragment key={e}>
                        {i > 0 && "、"}
                        <code className="font-mono">{e}</code>
                      </React.Fragment>
                    ))}
                    {probe.tools.some((t) => g.expectTools!.some((e) => t.endsWith(e))) ? " ✓" : " ——当前一个都没看到，确认连的是不是目标服务。"}
                  </>
                ) : null}
              </p>
            </>
          )}
        </div>
      )}
    </div>
  );
}

export function MCPInstallGuide({
  savedServers,
  onFill,
}: {
  savedServers: MCPServer[];
  onFill: (c: Guide["config"]) => void;
}) {
  return (
    <div className="flex flex-col gap-3">
      <p className="text-xs leading-relaxed text-muted-foreground">
        「填入表单」会带着这一组的配置打开新建表单，改掉 &lt;&gt; 里的占位符就能连着点「测试连接」。
        连不上的配置建议别保存，否则每个 worker 启动时都会重试一遍握手。
      </p>
      {GUIDES.map((g) => (
        <GuideCard
          key={g.key}
          g={g}
          saved={savedServers.find((s) => s.name === g.probeSavedName)}
          onFill={onFill}
        />
      ))}
      <p className="mt-1 text-[11px] leading-relaxed text-muted-foreground">
        「测试连接」由服务端发起请求（浏览器直连会有跨域和混合内容限制）。HTTP 12 秒、stdio 60 秒，超过按超时算。
      </p>
    </div>
  );
}
