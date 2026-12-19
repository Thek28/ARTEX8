"use client";

import * as React from "react";

import { ArrowRightIcon, NfcIcon } from "lucide-react";

/**
 * 两条线路的入口卡（大户人家 / SvenX）。
 *
 * 为什么不用图片：这张卡是「品牌门面」，图片一换就得重新出图、还要处理 DPI；
 * 这里全部用 CSS 渐变 + 内联 SVG 花纹画出来，颜色改一个变量就能换皮，
 * 也不会因为外链图片挂了变成裂图。
 *
 * 三种 tone：
 *   ink    深色底 + 金字（大户人家 自部署）
 *   gold   金色底 + 深字（预留，目前未用）
 *   violet 深靛靛底 + 青紫点缀（SvenX，配色取自它家图标：紫蓝渐变 + 青色亮点）
 *
 * 链接一律 target=_blank + rel=noreferrer：客户在面板里点开，不要把自己的
 * 登录态带过去，也避免对方站点通过 window.opener 反控当前页。
 */

type Tone = "ink" | "gold" | "violet";

type Portal = {
  id: string;
  brand: string;
  brandMark: string;
  title: string;
  subtitle: string;
  tag: string;
  desc: string;
  cta: string;
  href: string;
  tone: Tone;
};

const PORTALS: Portal[] = [
  {
    id: "self-host",
    brand: "大户人家",
    brandMark: "DAHURENJIA",
    title: "自部署模型",
    subtitle: "PRIVATE DEPLOYMENT",
    tag: "自营",
    desc: "自家服务器上跑的模型，适合长期、大量调用。",
    cta: "进入自部署站",
    href: "https://www.dahurj999.top/register?aff=RTD4ZAPBY7SZ",
    tone: "ink",
  },
  {
    id: "svenx",
    brand: "SvenX",
    brandMark: "SVENX",
    title: "自部署无审模型",
    subtitle: "UNRESTRICTED",
    tag: "老魏主推",
    desc: "SvenX 线路的模型接口转发，按折扣价计费。",
    cta: "进入 SvenX",
    href: "https://svenx.top/register?aff=238W4PAMV7R2",
    tone: "violet",
  },
];

/** 中文衬线栈：思源宋体 → Noto Serif SC → 华文宋体 → 宋体。品牌名/标题都用它。 */
const SERIF = {
  fontFamily:
    '"Source Han Serif SC","Source Han Serif CN","Noto Serif SC","Songti SC",STSong,"SimSun",serif',
} as const;

/** 卡片花纹：同心花瓣。12 圈。 */
function Rosette({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 200 200" className={className} aria-hidden="true">
      <g fill="none" stroke="currentColor" strokeWidth="0.9">
        {Array.from({ length: 12 }).map((_, i) => (
          <ellipse
            key={i}
            cx="100"
            cy="100"
            rx="88"
            ry="26"
            transform={`rotate(${i * 15} 100 100)`}
          />
        ))}
        <circle cx="100" cy="100" r="20" />
      </g>
    </svg>
  );
}

/** 芯片：圆角方块 + 内部网格。配色跟着卡片 tone 走。 */
function Chip({ tone }: { tone: Tone }) {
  const base =
    tone === "gold"
      ? "from-[#b48a3f] via-[#e6c887] to-[#8f6a2c] text-[#4a3712]"
      : tone === "violet"
        ? "from-[#8b7cf6] via-[#a78bfa] to-[#5eead4] text-[#221d3f]"
        : "from-[#d9b978] via-[#f0d9a5] to-[#b8934f] text-[#6b5320]";
  return (
    <div
      className={`relative size-11 overflow-hidden rounded-md bg-gradient-to-br ${base} shadow-[inset_0_1px_0_rgba(255,255,255,.45)]`}
    >
      <div className="absolute inset-[3px] rounded-[2px] border border-current opacity-40" />
      <div className="absolute inset-0 grid grid-cols-2 grid-rows-3">
        {Array.from({ length: 6 }).map((_, i) => (
          <div key={i} className="border border-current opacity-25" />
        ))}
      </div>
    </div>
  );
}

/** 品牌角标：大户人家是红印四字，SvenX 是紫色方块 + X（跟它家图标一致）。 */
function Mark({ tone }: { tone: Tone }) {
  if (tone === "violet") {
    // 跟大户人家的红印对位：同一个方框，里面换成英文 SvenX（Sven / X 两行）
    return (
      <div className="grid size-11 shrink-0 place-items-center rounded-[6px] bg-[linear-gradient(150deg,#3a3566,#241f45)] px-1 shadow-[0_2px_10px_rgba(139,124,246,.35)] ring-1 ring-[#8b7cf6]/40">
        <div className="text-center leading-[1.05]">
          <div className="bg-[linear-gradient(135deg,#a78bfa,#6ee7f5)] bg-clip-text text-[8px] font-semibold tracking-[0.02em] text-transparent">
            Sven
          </div>
          <div className="bg-[linear-gradient(135deg,#6ee7f5,#a78bfa)] bg-clip-text text-[10px] font-bold tracking-[0.02em] text-transparent">
            X
          </div>
        </div>
      </div>
    );
  }
  return (
    <div className="grid size-11 shrink-0 place-items-center rounded-[3px] bg-[#b4241f] shadow-[0_2px_6px_rgba(0,0,0,.35)]">
      <div className="grid grid-cols-2 gap-[1px] px-[3px] text-[9px] leading-[1] font-semibold text-[#fde9c8]">
        <span>人</span>
        <span>大</span>
        <span>家</span>
        <span>户</span>
      </div>
    </div>
  );
}

function PortalCard({ p }: { p: Portal }) {
  const gold = p.tone === "gold";
  const violet = p.tone === "violet";

  return (
    <div className="group flex min-w-0 flex-col items-center gap-4">
      <div className={cnCard(p.tone)}>
        <Rosette
          className={
            violet
              ? "pointer-events-none absolute -top-8 -right-8 size-56 text-[#8b7cf6]/[0.18]"
              : gold
                ? "pointer-events-none absolute -top-8 -right-8 size-56 text-[#8a6a2a]/25"
                : "pointer-events-none absolute -top-8 -right-8 size-56 text-[#e8c887]/[0.08]"
          }
        />
        {/* 左下角氛围光：深色卡是暗红，SvenX 卡是青紫 */}
        {!gold && (
          <div
            className={
              violet
                ? "pointer-events-none absolute inset-x-0 bottom-0 h-20 bg-[linear-gradient(180deg,transparent,rgba(94,234,212,.10))]"
                : "pointer-events-none absolute inset-x-0 bottom-0 h-14 bg-[linear-gradient(180deg,transparent,rgba(180,36,31,.16))]"
            }
          />
        )}
        {/* hover 时一道高光从左划到右 */}
        <div className="pointer-events-none absolute inset-0 -translate-x-full bg-[linear-gradient(105deg,transparent_35%,rgba(255,255,255,.22)_50%,transparent_65%)] transition-transform duration-700 ease-out group-hover:translate-x-full" />

        <div className="relative flex h-full flex-col gap-5">
          {/* 品牌行 */}
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0">
              <div className="text-[16px] tracking-[0.16em]" style={SERIF}>
                {p.brand}
              </div>
              <div className="mt-1 text-[9px] tracking-[0.3em] opacity-55">{p.brandMark}</div>
            </div>
            <Mark tone={p.tone} />
          </div>

          {/* 芯片 + 感应波 */}
          <div className="flex items-center gap-2">
            <Chip tone={p.tone} />
            <NfcIcon
              className={
                violet
                  ? "size-4 text-[#a78bfa]/60"
                  : gold
                    ? "size-4 text-[#6b5320]/70"
                    : "size-4 text-[#e8c887]/45"
              }
            />
          </div>

          {/* 标题 */}
          <div>
            <div className="text-[21px] leading-tight tracking-[0.05em]" style={SERIF}>
              {p.title}
            </div>
            <div className="mt-1.5 text-[9px] tracking-[0.3em] opacity-50">{p.subtitle}</div>
          </div>

          {/* 角标（贴底） */}
          <span
            className={
              violet
                ? "w-fit rounded-sm border border-[#8b7cf6]/45 px-2 py-[2px] text-[10px] tracking-widest text-[#c7c2f5]"
                : gold
                  ? "w-fit rounded-sm border border-[#7a5c22]/50 px-2 py-[2px] text-[10px] tracking-widest"
                  : "w-fit rounded-sm border border-[#e8c887]/35 px-2 py-[2px] text-[10px] tracking-widest"
            }
          >
            {p.tag}
          </span>
        </div>
      </div>

      {/* 说明 + 按钮：按钮在卡外，居中 */}
      <div className="flex w-full flex-col items-center gap-2.5">
        <p className="text-center text-[12.5px] text-muted-foreground">{p.desc}</p>
        <a
          href={p.href}
          target="_blank"
          rel="noreferrer noopener"
          className={cnCta(p.tone)}
        >
          {p.cta}
          <ArrowRightIcon className="size-4" />
        </a>
      </div>
    </div>
  );
}

/** 卡面样式：按 tone 取渐变与描边。 */
function cnCard(tone: Tone) {
  const base =
    "relative flex h-full w-[360px] max-w-full min-h-[200px] flex-col overflow-hidden rounded-xl p-5 transition-transform duration-300 will-change-transform group-hover:-translate-y-1";
  if (tone === "violet") {
    // 取自 SvenX 图标：深靛底 + 紫→青的渐变点缀
    return `${base} border border-[#8b7cf6]/30 bg-[linear-gradient(135deg,#1c1b33_0%,#191733_45%,#12122a_100%)] text-[#cfd0ee] shadow-[0_14px_36px_-20px_rgba(139,124,246,.55)]`;
  }
  if (tone === "gold") {
    return `${base} border border-[#c8a45c]/60 bg-[linear-gradient(135deg,#f6e7c1_0%,#e8cf98_38%,#d8b871_62%,#f2e0b4_100%)] text-[#2a2113] shadow-[0_14px_36px_-20px_rgba(200,164,92,.8)]`;
  }
  return `${base} border border-[#c8a45c]/25 bg-[linear-gradient(135deg,#1a1512_0%,#0e0c0b_45%,#201814_100%)] text-[#e8c887] shadow-[0_14px_36px_-20px_rgba(0,0,0,.9)]`;
}

/** 按钮样式：跟卡片同一套色。 */
function cnCta(tone: Tone) {
  const base =
    "inline-flex h-10 items-center justify-center gap-2 rounded-full px-6 text-sm font-medium transition-all active:translate-y-px";
  if (tone === "violet") {
    return `${base} bg-[linear-gradient(100deg,#8b7cf6,#6ee7f5)] text-[#161433] shadow-[0_8px_22px_-10px_rgba(139,124,246,.9)] hover:brightness-110`;
  }
  if (tone === "gold") {
    return `${base} bg-[linear-gradient(180deg,#f0d9a5,#cba85f)] text-[#2a2113] shadow-[0_8px_20px_-10px_rgba(203,168,95,.9)] hover:brightness-105`;
  }
  return `${base} border border-[#c8a45c]/45 bg-[linear-gradient(180deg,rgba(232,200,135,.18),rgba(232,200,135,.06))] text-[#f1dcaa] hover:bg-[rgba(232,200,135,.24)]`;
}

export function PortalsCards() {
  return (
    <section className="flex w-full flex-col gap-3 border-t border-white/5 pt-5">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h2 className="text-[15px] tracking-[0.24em] text-[#e8c887]" style={SERIF}>
          线路入口
        </h2>
        <span className="text-[11px] text-muted-foreground">两条线路分开运营，按需选择</span>
      </div>
      <div className="flex w-full flex-wrap gap-6">
        {PORTALS.map((p) => (
          <PortalCard key={p.id} p={p} />
        ))}
      </div>
    </section>
  );
}
