"use client";

// 仪表盘的「系统资源」卡片：CPU / 内存 / 磁盘 三个环形进度 + 近 1 分钟走势。
//
// 为什么带走势：单看一个瞬时百分比分不清"一直这么高"和"正在爬升"。
// 内存从 40% 涨到 75% 意味着可能泄漏，长期 75% 只是配置如此 ——
// 这条迷你线就是给这个判断用的。
//
// 不引图表库：三个环 + 一条折线用 SVG 手画，省掉一个几百 KB 的依赖，
// 而且样式能和主题变量完全对齐。

import * as React from "react";

import { CpuIcon, HardDriveIcon, MemoryStickIcon } from "lucide-react";

import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api, type ResourceSample, type SystemResources } from "@/lib/api";
import { cn } from "@/lib/utils";

// ── 格式化 ──

function fmtBytes(n: number): string {
  if (!n || n <= 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${v >= 100 ? v.toFixed(0) : v.toFixed(1)} ${units[i]}`;
}

function fmtUptime(sec: number): string {
  if (!sec) return "—";
  const d = Math.floor(sec / 86400);
  const h = Math.floor((sec % 86400) / 3600);
  const m = Math.floor((sec % 3600) / 60);
  if (d > 0) return `${d}天 ${h}小时`;
  if (h > 0) return `${h}小时 ${m}分`;
  return `${m}分钟`;
}

// ── 配色：按占用率分档，越紧张越红 ──

function toneFor(pct: number): { stroke: string; text: string; bg: string } {
  // 配色对齐 DeepAudit：正常态用主色橙，警戒用琥珀，危险用红。
  // 原来正常态是绿 #5db872，在一屏黑橙里太跳 —— DeepAudit 的环形图
  // 一律走 primary / warning / destructive 三色，不用绿。
  if (pct >= 90) return { stroke: "#ef4444", text: "#ef4444", bg: "rgba(239,68,68,0.10)" };
  if (pct >= 75) return { stroke: "#f59e0b", text: "#f59e0b", bg: "rgba(245,158,11,0.10)" };
  return { stroke: "#cf3f42", text: "#cf3f42", bg: "rgba(110,125,255,0.10)" };
}

// ── 环形进度 ──

function Ring({
  percent,
  size = 92,
  stroke = 8,
  color,
  label,
  sub,
}: {
  percent: number;
  size?: number;
  stroke?: number;
  color: string;
  label: React.ReactNode;
  sub?: React.ReactNode;
}) {
  const r = (size - stroke) / 2;
  const c = 2 * Math.PI * r;
  const pct = Math.max(0, Math.min(100, percent));
  const offset = c - (pct / 100) * c;

  return (
    <div className="relative shrink-0" style={{ width: size, height: size }}>
      <svg width={size} height={size} className="-rotate-90">
        {/* 底环 */}
        <circle
          cx={size / 2}
          cy={size / 2}
          r={r}
          fill="none"
          stroke="currentColor"
          strokeWidth={stroke}
          className="text-muted/60"
        />
        {/* 进度环 */}
        <circle
          cx={size / 2}
          cy={size / 2}
          r={r}
          fill="none"
          stroke={color}
          strokeWidth={stroke}
          strokeLinecap="round"
          strokeDasharray={c}
          strokeDashoffset={offset}
          style={{ transition: "stroke-dashoffset 600ms ease, stroke 300ms ease" }}
        />
      </svg>
      <div className="absolute inset-0 flex flex-col items-center justify-center">
        <span className="text-base font-semibold tabular-nums leading-none">{label}</span>
        {sub ? (
          <span className="text-muted-foreground mt-1 text-[10px] leading-none">{sub}</span>
        ) : null}
      </div>
    </div>
  );
}

// ── 迷你走势线 ──

function Sparkline({
  points,
  color,
  height = 28,
}: {
  points: number[];
  color: string;
  height?: number;
}) {
  if (points.length < 2) {
    return <div className="text-muted-foreground/50 text-[10px]" style={{ height }}>采样中…</div>;
  }
  const w = 120;
  const max = Math.max(100, ...points);
  const step = w / (points.length - 1);
  const y = (v: number) => height - (v / max) * height;

  const line = points.map((v, i) => `${i === 0 ? "M" : "L"}${(i * step).toFixed(1)},${y(v).toFixed(1)}`).join(" ");
  const area = `${line} L${w},${height} L0,${height} Z`;

  return (
    <svg width={w} height={height} className="overflow-visible">
      <path d={area} fill={color} opacity={0.12} />
      <path d={line} fill="none" stroke={color} strokeWidth={1.5} strokeLinejoin="round" />
      {/* 末端点：标出当前值的位置 */}
      <circle cx={w} cy={y(points[points.length - 1])} r={2} fill={color} />
    </svg>
  );
}

// ── 单项：环 + 文字 + 走势 ──

function ResourceItem({
  icon,
  title,
  percent,
  detail,
  extra,
  points,
}: {
  icon: React.ReactNode;
  title: string;
  percent: number;
  detail: React.ReactNode;
  extra?: React.ReactNode;
  points: number[];
}) {
  const tone = toneFor(percent);
  return (
    <div className="flex flex-col items-center gap-1 text-center">
      <div className="flex items-center gap-1.5">
        {icon}
        <span className="text-xs font-medium">{title}</span>
      </div>
      <Ring
        percent={percent}
        size={84}
        color={tone.stroke}
        label={<span style={{ color: tone.text }}>{percent.toFixed(0)}%</span>}
        sub={null}
      />
      <div className="text-muted-foreground text-[11px] leading-tight">{detail}</div>
      {extra ? (
        <div className="text-muted-foreground/80 truncate text-[10px] leading-tight">{extra}</div>
      ) : null}
      <Sparkline points={points} color={tone.stroke} height={22} />
    </div>
  );
}

// ── 卡片 ──

export function SystemResourcesCard({ className }: { className?: string }) {
  const [res, setRes] = React.useState<SystemResources | null>(null);
  const [err, setErr] = React.useState<string | null>(null);

  React.useEffect(() => {
    let alive = true;
    const load = async () => {
      try {
        const r = await api.systemResources();
        if (alive) {
          setRes(r);
          setErr(null);
        }
      } catch (e) {
        if (alive) setErr((e as Error).message);
      }
    };
    void load();
    // 5 秒对齐后端的采样间隔；再密也拿不到新点
    const iv = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(iv);
    };
  }, []);

  const hist: ResourceSample[] = res?.history ?? [];
  const cpuPts = hist.map((h) => h.cpu);
  const memPts = hist.map((h) => h.memory);
  const diskPts = hist.map((h) => h.disk);

  return (
    <Card className={className}>
      <CardHeader className="pb-2">
        <CardTitle className="flex items-center justify-between text-base">
          <span>系统资源</span>
          {res ? (
            <span className="text-muted-foreground text-[10px] font-normal">
              {res.host.hostname} · 已运行 {fmtUptime(res.host.uptime)}
            </span>
          ) : null}
        </CardTitle>
      </CardHeader>
      <CardContent>
        {err ? (
          <div className="text-destructive text-xs">读取失败：{err}</div>
        ) : !res ? (
          <div className="text-muted-foreground py-8 text-center text-xs">加载中…</div>
        ) : (
          <div className="grid grid-cols-3 gap-2 divide-x">
            <ResourceItem
              icon={<CpuIcon className="text-muted-foreground size-3" />}
              title="CPU"
              percent={res.cpu.percent}
              detail={`${res.cpu.cores} 核`}
              points={cpuPts}
            />
            <ResourceItem
              icon={<MemoryStickIcon className="text-muted-foreground size-3" />}
              title="内存"
              percent={res.memory.percent}
              detail={`${fmtBytes(res.memory.used)} / ${fmtBytes(res.memory.total)}`}
              points={memPts}
            />
            <ResourceItem
              icon={<HardDriveIcon className="text-muted-foreground size-3" />}
              title="磁盘"
              percent={res.disk.percent}
              detail={`剩 ${fmtBytes(res.disk.free)} / ${fmtBytes(res.disk.total)}`}
              extra={`${res.disk.path} 余 ${fmtBytes(res.disk.free)}`}
              points={diskPts}
            />
          </div>
        )}
      </CardContent>
    </Card>
  );
}
