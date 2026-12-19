"use client";

import * as React from "react";

/**
 * 登录页左侧场景：三幕循环（对齐 cyber.chainreactors.cn/login 的叙事式动画）。
 *
 * 参考站点的左侧不是一张静态图，而是一段循环叙事：等距城市 → 战术地图 → 巨字/光柱，
 * 每幕之间淡入淡出。这里按同样节奏做三幕：
 *
 *   第 1 幕（0–10s）  等距赛博城市：楼群线框、两栋红塔（脉冲信标 + 地面红雾）、顶部斜射光柱
 *   第 2 幕（10–20s） 战术地图：细网格、虚线雷达环、F-01…F-04 节点、节点连线、红色目标点
 *   第 3 幕（20–30s） 巨字「魏」：白色描边 + 刻度环 + 中心光柱，缓慢明暗
 *
 * 全部 Canvas 2D 程序化绘制：无图片、无三方库、确定性随机（刷新后城市布局不变）。
 * 性能：DPR ≤1.5、页面隐藏停 rAF、prefers-reduced-motion 直接画第 1 幕的静止帧。
 */

function mulberry32(a: number) {
  return () => {
    a |= 0;
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

type Building = { gx: number; gy: number; h: number; kind: "normal" | "tall" | "red" | "hero"; seed: number };
type Node = { x: number; y: number; label: string; red?: boolean };

const ACT_LEN = 10; // 每幕秒数
const ACTS = 3;

export function CityScene() {
  const ref = React.useRef<HTMLCanvasElement | null>(null);

  React.useEffect(() => {
    const canvas = ref.current;
    if (!canvas) return;
    const ctx = canvas.getContext("2d");
    if (!ctx) return;

    // ── 城市布局（固定种子） ────────────────────────────────────────────
    const rand = mulberry32(20261203);
    const N = 26;
    const cells: Building[] = [];
    for (let gx = 0; gx < N; gx++) {
      for (let gy = 0; gy < N; gy++) {
        if (gx === 12 || gy === 13 || (gx % 9 === 4 && gy % 5 === 2)) continue;
        const r = rand();
        let h = 0.5 + r * 3.2;
        let kind: Building["kind"] = "normal";
        if (r > 0.972) { h = 5.5 + rand() * 5; kind = "tall"; }
        cells.push({ gx, gy, h, kind, seed: rand() });
      }
    }
    const redA = cells.find((c) => c.gx === 11 && c.gy === 15);
    const redB = cells.find((c) => c.gx === 17 && c.gy === 9);
    const hero = cells.find((c) => c.gx === 8 && c.gy === 19);
    if (redA) { redA.kind = "red"; redA.h = 7.0; }
    if (redB) { redB.kind = "red"; redB.h = 5.0; }
    if (hero) { hero.kind = "hero"; hero.h = 3.8; }
    const sorted = [...cells].sort((a, b) => a.gx + a.gy - (b.gx + b.gy));

    // ── 地图节点（第 2 幕） ────────────────────────────────────────────
    const nodes: Node[] = [
      { x: 0.16, y: 0.72, label: "F-01" },
      { x: 0.30, y: 0.62, label: "F-02" },
      { x: 0.38, y: 0.47, label: "F-03" },
      { x: 0.62, y: 0.40, label: "", red: true },
      { x: 0.46, y: 0.36, label: "F-04", red: true },
    ];

    let W = 0;
    let H = 0;
    let raf = 0;

    const resize = () => {
      const dpr = Math.min(window.devicePixelRatio || 1, 1.5);
      W = canvas.clientWidth;
      H = canvas.clientHeight;
      canvas.width = Math.max(1, Math.floor(W * dpr));
      canvas.height = Math.max(1, Math.floor(H * dpr));
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    };

    const iso = (gx: number, gy: number, z: number, tw: number, th: number, ox: number, oy: number) =>
      [(gx - gy) * tw + ox, (gx + gy) * th - z * th * 1.75 + oy] as const;

    // ── 通用底层：底色 + 顶部光柱 + 暗角 ───────────────────────────────
    const drawBase = (t: number) => {
      const bg = ctx.createLinearGradient(0, 0, 0, H);
      bg.addColorStop(0, "#03050a");
      bg.addColorStop(0.45, "#060910");
      bg.addColorStop(1, "#04060a");
      ctx.fillStyle = bg;
      ctx.fillRect(0, 0, W, H);

      for (let i = 0; i < 4; i++) {
        const bx = W * (0.16 + i * 0.22);
        const g = ctx.createLinearGradient(bx - 40, -60, bx + 130, H);
        g.addColorStop(0, `rgba(186,210,240,${0.14 + 0.03 * Math.sin(t * 0.6 + i)})`);
        g.addColorStop(0.5, "rgba(150,180,215,0.045)");
        g.addColorStop(1, "rgba(120,150,190,0)");
        ctx.fillStyle = g;
        ctx.beginPath();
        ctx.moveTo(bx - 22, -60);
        ctx.lineTo(bx + 18, -60);
        ctx.lineTo(bx + 180, H);
        ctx.lineTo(bx + 50, H);
        ctx.closePath();
        ctx.fill();
      }
    };

    const drawVignette = () => {
      const fog = ctx.createLinearGradient(0, H * 0.4, 0, H);
      fog.addColorStop(0, "rgba(4,6,10,0)");
      fog.addColorStop(0.6, "rgba(4,6,10,0.42)");
      fog.addColorStop(1, "rgba(4,6,10,0.86)");
      ctx.fillStyle = fog;
      ctx.fillRect(0, H * 0.4, W, H * 0.6);

      const vig = ctx.createRadialGradient(W * 0.5, H * 0.45, Math.min(W, H) * 0.22, W * 0.5, H * 0.45, Math.max(W, H) * 0.72);
      vig.addColorStop(0, "rgba(0,0,0,0)");
      vig.addColorStop(1, "rgba(0,0,0,0.62)");
      ctx.fillStyle = vig;
      ctx.fillRect(0, 0, W, H);
    };

    // ── 第 1 幕：等距城市 ─────────────────────────────────────────────
    const drawCity = (t: number, alpha: number) => {
      ctx.save();
      ctx.globalAlpha = alpha;

      const tw = Math.max(16, W / 34);
      const th = tw * 0.52;
      const ox = W * 0.5 + Math.sin(t * 0.12) * 6;
      const oy = H * 0.46 + Math.cos(t * 0.1) * 4;

      for (const b of sorted) {
        const Hp = b.h * th * 1.75;
        const [tx, ty] = iso(b.gx, b.gy, b.h, tw, th, ox, oy);
        const hw = tw * 0.82;
        const hh = th * 0.82;
        const ly = ty + Hp;
        const isRed = b.kind === "red";
        const isHero = b.kind === "hero";
        const isTall = b.kind === "tall";

        if (isRed) {
          const gl = ctx.createRadialGradient(tx, ly + hh * 0.5, 2, tx, ly + hh * 0.5, tw * 6);
          gl.addColorStop(0, "rgba(255,46,46,0.14)");
          gl.addColorStop(1, "rgba(255,46,46,0)");
          ctx.fillStyle = gl;
          ctx.beginPath();
          ctx.ellipse(tx, ly + hh * 0.5, tw * 6, tw * 2.6, 0, 0, Math.PI * 2);
          ctx.fill();
        }

        ctx.beginPath();
        ctx.moveTo(tx - hw, ty); ctx.lineTo(tx, ty + hh); ctx.lineTo(tx, ly + hh); ctx.lineTo(tx - hw, ly);
        ctx.closePath();
        ctx.fillStyle = isRed ? "rgba(96,18,20,0.95)" : isHero ? "#0d141d" : "#080d14";
        ctx.fill();

        ctx.beginPath();
        ctx.moveTo(tx, ty + hh); ctx.lineTo(tx + hw, ty); ctx.lineTo(tx + hw, ly); ctx.lineTo(tx, ly + hh);
        ctx.closePath();
        ctx.fillStyle = isRed ? "rgba(132,26,28,0.95)" : isHero ? "#111a24" : "#0b1119";
        ctx.fill();

        ctx.beginPath();
        ctx.moveTo(tx - hw, ty); ctx.lineTo(tx, ty - hh); ctx.lineTo(tx + hw, ty); ctx.lineTo(tx, ty + hh);
        ctx.closePath();
        ctx.fillStyle = isRed ? "rgba(168,34,36,0.95)" : isHero ? "#16202c" : "#0f1620";
        ctx.fill();

        if (isRed) {
          ctx.strokeStyle = "rgba(255,86,86,0.9)";
          ctx.lineWidth = 1.2;
          ctx.shadowColor = "rgba(255,60,60,0.6)";
          ctx.shadowBlur = 14;
        } else if (isHero) {
          ctx.strokeStyle = "rgba(226,236,248,0.9)";
          ctx.lineWidth = 1.3;
          ctx.shadowColor = "rgba(200,220,255,0.4)";
          ctx.shadowBlur = 12;
        } else if (isTall) {
          ctx.strokeStyle = "rgba(158,184,220,0.5)";
          ctx.lineWidth = 0.9;
          ctx.shadowBlur = 0;
        } else {
          ctx.strokeStyle = "rgba(126,152,188,0.34)";
          ctx.lineWidth = 0.7;
          ctx.shadowBlur = 0;
        }
        ctx.beginPath();
        ctx.moveTo(tx - hw, ty); ctx.lineTo(tx, ty - hh); ctx.lineTo(tx + hw, ty); ctx.lineTo(tx, ty + hh);
        ctx.closePath();
        ctx.stroke();
        ctx.beginPath();
        ctx.moveTo(tx - hw, ty); ctx.lineTo(tx - hw, ly);
        ctx.moveTo(tx + hw, ty); ctx.lineTo(tx + hw, ly);
        ctx.moveTo(tx, ty + hh); ctx.lineTo(tx, ly + hh);
        ctx.stroke();
        ctx.shadowBlur = 0;

        if (isRed) {
          const pulse = 0.55 + 0.45 * Math.sin(t * 3 + b.seed * 6.28);
          ctx.fillStyle = `rgba(255,96,96,${0.6 + 0.4 * pulse})`;
          ctx.beginPath();
          ctx.arc(tx, ty - hh - 4, 2.6, 0, Math.PI * 2);
          ctx.fill();
          ctx.fillStyle = `rgba(255,70,70,${0.16 * pulse})`;
          ctx.beginPath();
          ctx.arc(tx, ty - hh - 4, 13, 0, Math.PI * 2);
          ctx.fill();
        }

        if (isHero) {
          ctx.fillStyle = "rgba(214,228,246,0.9)";
          ctx.font = `${Math.max(10, tw * 0.4)}px ui-monospace, SFMono-Regular, Menlo, monospace`;
          ctx.fillText("F-04", tx + hw + 7, ty + 3);
          ctx.strokeStyle = "rgba(214,228,246,0.45)";
          ctx.lineWidth = 0.8;
          ctx.beginPath();
          ctx.moveTo(tx + hw + 3, ty);
          ctx.lineTo(tx + hw + 18, ty);
          ctx.stroke();
        }
      }
      ctx.restore();
    };

    // ── 第 2 幕：战术地图 ─────────────────────────────────────────────
    const drawMap = (t: number, alpha: number) => {
      ctx.save();
      ctx.globalAlpha = alpha;
      const cell = Math.max(44, W / 22);

      // 网格
      ctx.strokeStyle = "rgba(120,140,170,0.10)";
      ctx.lineWidth = 1;
      for (let x = -cell; x < W + cell; x += cell) {
        ctx.beginPath();
        ctx.moveTo(x, 0);
        ctx.lineTo(x, H);
        ctx.stroke();
      }
      for (let y = -cell; y < H + cell; y += cell) {
        ctx.beginPath();
        ctx.moveTo(0, y);
        ctx.lineTo(W, y);
        ctx.stroke();
      }

      const P = (n: Node) => [n.x * W, n.y * H] as const;

      // 虚线雷达环（三层，缓慢扩张）
      const rings = [
        { r: W * 0.11, c: nodes[1] },
        { r: W * 0.075, c: nodes[2] },
        { r: W * 0.06, c: nodes[3] },
      ];
      ctx.setLineDash([4, 6]);
      for (const rg of rings) {
        const [cx, cy] = P(rg.c);
        const breathe = rg.r * (1 + 0.05 * Math.sin(t * 0.8 + rg.r));
        ctx.strokeStyle = "rgba(160,180,210,0.35)";
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.arc(cx, cy, breathe, 0, Math.PI * 2);
        ctx.stroke();
      }
      // 右上大环
      ctx.strokeStyle = "rgba(150,170,200,0.22)";
      ctx.beginPath();
      ctx.arc(W * 0.6, H * 0.33, W * 0.13, 0, Math.PI * 2);
      ctx.stroke();
      ctx.setLineDash([]);

      // 节点连线
      const links: [number, number, boolean][] = [
        [0, 1, false],
        [1, 2, false],
        [2, 3, true],
        [2, 4, true],
        [1, 4, true],
      ];
      for (const [a, b, red] of links) {
        const [x1, y1] = P(nodes[a]);
        const [x2, y2] = P(nodes[b]);
        const g = ctx.createLinearGradient(x1, y1, x2, y2);
        g.addColorStop(0, red ? "rgba(255,80,80,0.55)" : "rgba(220,232,248,0.55)");
        g.addColorStop(1, red ? "rgba(255,60,60,0.12)" : "rgba(220,232,248,0.12)");
        ctx.strokeStyle = g;
        ctx.lineWidth = red ? 1.2 : 1.6;
        ctx.setLineDash(red ? [5, 4] : []);
        ctx.beginPath();
        ctx.moveTo(x1, y1);
        ctx.lineTo(x2, y2);
        ctx.stroke();
      }
      ctx.setLineDash([]);

      // 节点
      for (const n of nodes) {
        const [x, y] = P(n);
        const r = n.red ? 4 : 3;
        ctx.fillStyle = n.red ? "rgba(255,80,80,0.9)" : "rgba(235,242,252,0.95)";
        ctx.shadowColor = n.red ? "rgba(255,60,60,0.8)" : "rgba(220,235,255,0.7)";
        ctx.shadowBlur = 14;
        ctx.beginPath();
        ctx.arc(x, y, r, 0, Math.PI * 2);
        ctx.fill();
        ctx.shadowBlur = 0;
        if (n.label) {
          ctx.fillStyle = "rgba(206,220,240,0.8)";
          ctx.font = "11px ui-monospace, SFMono-Regular, Menlo, monospace";
          ctx.fillText(n.label, x + 8, y - 6);
        }
      }

      // 目标点（呼吸红光）
      const [rx, ry] = [W * 0.44, H * 0.42];
      const pulse = 0.5 + 0.5 * Math.sin(t * 2.2);
      const rg2 = ctx.createRadialGradient(rx, ry, 0, rx, ry, 26 + pulse * 10);
      rg2.addColorStop(0, `rgba(255,70,70,${0.55 * (0.6 + 0.4 * pulse)})`);
      rg2.addColorStop(1, "rgba(255,60,60,0)");
      ctx.fillStyle = rg2;
      ctx.beginPath();
      ctx.arc(rx, ry, 26 + pulse * 10, 0, Math.PI * 2);
      ctx.fill();
      ctx.fillStyle = "rgba(255,90,90,0.95)";
      ctx.beginPath();
      ctx.arc(rx, ry, 3, 0, Math.PI * 2);
      ctx.fill();
      ctx.restore();
    };

    // ── 第 3 幕：巨字「魏」 ───────────────────────────────────────────
    const drawGlyph = (t: number, alpha: number) => {
      ctx.save();
      ctx.globalAlpha = alpha;
      const cx = W * 0.47;
      const cy = H * 0.47;
      const size = Math.min(W * 0.20, H * 0.28);
      const pulse = 0.72 + 0.28 * Math.sin(t * 1.0);

      // 中心光柱
      const beam = ctx.createLinearGradient(cx, 0, cx, H);
      beam.addColorStop(0, "rgba(200,220,245,0)");
      beam.addColorStop(0.5, `rgba(200,220,245,${0.05 * pulse})`);
      beam.addColorStop(1, "rgba(200,220,245,0)");
      ctx.fillStyle = beam;
      ctx.fillRect(cx - W * 0.09, 0, W * 0.18, H);

      ctx.translate(cx, cy);

      // 刻度环
      for (let i = 0; i < 84; i++) {
        const a = (i / 84) * Math.PI * 2 - t * 0.04;
        const r1 = size * 0.72;
        const r2 = i % 6 === 0 ? size * 0.80 : size * 0.755;
        ctx.beginPath();
        ctx.moveTo(Math.cos(a) * r1, Math.sin(a) * r1);
        ctx.lineTo(Math.cos(a) * r2, Math.sin(a) * r2);
        ctx.strokeStyle = `rgba(206,222,244,${i % 6 === 0 ? 0.3 : 0.14})`;
        ctx.lineWidth = 1;
        ctx.stroke();
      }

      ctx.textAlign = "center";
      ctx.textBaseline = "middle";
      ctx.font = `700 ${size}px "Microsoft YaHei", "PingFang SC", "Noto Sans SC", sans-serif`;

      // 整个字先用白色描一遍（左右两半的公共底）
      ctx.shadowColor = `rgba(206,226,255,${0.5 * pulse})`;
      ctx.shadowBlur = 40;
      ctx.strokeStyle = "rgba(238,245,255,0.9)";
      ctx.lineWidth = Math.max(1.6, size * 0.006);
      ctx.strokeText("魏", 0, 0);
      ctx.shadowBlur = 0;
      ctx.fillStyle = "rgba(226,236,250,0.03)";
      ctx.fillText("魏", 0, 0);

      // 右半边（鬼）改成红色：左侧裁掉，只重描右半区
      ctx.save();
      ctx.beginPath();
      ctx.rect(size * 0.12, -size, size, size * 2);
      ctx.clip();
      ctx.shadowColor = `rgba(255,70,70,${0.55 * pulse})`;
      ctx.shadowBlur = 34;
      ctx.strokeStyle = "rgba(255,86,86,0.95)";
      ctx.lineWidth = Math.max(1.6, size * 0.006);
      ctx.strokeText("魏", 0, 0);
      ctx.shadowBlur = 0;
      ctx.fillStyle = "rgba(255,60,60,0.055)";
      ctx.fillText("魏", 0, 0);
      ctx.restore();

      ctx.restore();
    };

    const draw = (now: number) => {
      const t = now / 1000;
      const phase = (t / ACT_LEN) % ACTS;          // 0..3
      const idx = Math.floor(phase);
      const local = phase - idx;                    // 0..1
      // 淡入淡出：每幕前后 12% 做交叉
      const fade = (p: number) => Math.min(1, Math.min(p, 1 - p) / 0.12);
      const cur = Math.min(1, Math.max(0, fade(local)));
      const next = Math.min(1, Math.max(0, 1 - fade(local))) * 0.9;

      drawBase(t);

      if (idx === 0) { drawCity(t, cur); drawGlyph(t, cur * 0.5); }
      else if (idx === 1) { drawMap(t, cur); drawGlyph(t, cur * 0.5); }
      else { drawCity(t, cur * 0.5); drawGlyph(t, cur); }

      // 下一幕淡入
      const nx = (idx + 1) % ACTS;
      if (next > 0.01) {
        if (nx === 0) { drawCity(t, next); drawGlyph(t, next * 0.5); }
        else if (nx === 1) { drawMap(t, next); drawGlyph(t, next * 0.5); }
        else { drawCity(t, next * 0.5); drawGlyph(t, next); }
      }

      drawVignette();
    };

    const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    const loop = (now: number) => {
      draw(now);
      raf = requestAnimationFrame(loop);
    };

    resize();
    if (reduce) draw(2000);
    else raf = requestAnimationFrame(loop);

    const onVis = () => {
      if (reduce) return;
      if (document.hidden) { cancelAnimationFrame(raf); raf = 0; }
      else if (!raf) raf = requestAnimationFrame(loop);
    };
    document.addEventListener("visibilitychange", onVis);
    window.addEventListener("resize", resize);

    return () => {
      cancelAnimationFrame(raf);
      document.removeEventListener("visibilitychange", onVis);
      window.removeEventListener("resize", resize);
    };
  }, []);

  return <canvas ref={ref} aria-hidden className="pointer-events-none absolute inset-0 h-full w-full" />;
}
