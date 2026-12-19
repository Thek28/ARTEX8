/**
 * 登录 / 初始化页的视觉组件。
 *
 * 三个导出：
 *   AuthPanel   —— 左面板外壳（深底 + 三色光晕 + 雾色雨 + 终端）
 *   AuthVisual  —— 左面板里的雷达/logo
 *   AuthRain    —— 矩阵雨本体，可复用。variant="full" 给左边（浓），"mist" 给右边（雾）
 *
 * # 为什么不用 Math.random()
 *
 * 这些元素是服务端渲染进 HTML 的。随机数会让 SSR 与 CSR 算出不同的字符/位置，
 * React 报 hydration mismatch 并整页重渲染（画面会闪一下）。所以用 `prnd(i)`
 * 纯函数按索引生成伪随机 —— 两端结果必然一致。
 *
 * # 为什么不用 primary-foreground 画线条
 *
 * 它在暗色主题下是黑色（原本要在亮 primary 上当文字色），画出来等于黑线画亮底。
 * 所以底色固定深色，线条固定白色低透明度，只有光晕 / 雨 / 扫描 / 回波点用主题色。
 */

/** 确定性伪随机：同一个 i 永远返回同一个 [0,1) 小数，SSR 与 CSR 一致。 */
export function prnd(i: number): number {
  const x = Math.sin(i * 12.9898) * 43758.5453;
  return x - Math.floor(x);
}

/** 霓虹色板。 */
const NEON = {
  violet: "#cf3f42",   // 主强调：深红
  blue: "#8c2b2f",     // 次强调：暗红
  magenta: "#e0524d", // 亮红
  green: "#4f9e6e",    // 成功绿（低饱和）
  amber: "#c9963c",    // 警告（低饱和）
};

/** 雾色基色：把霓虹往灰蓝里压，得到低饱和的"雾"效果。 */
const MIST = "#8f8f95";

const RAIN_GLYPHS = "01アイウエオカキクケコサシスセソタチツテトナニヌネノ0123456789ABCDEFabcdef$#@%&*+=/\\|<>[]{}";

/** 左边的雨：浓、四色、字符大一点。 */
const RAIN_FULL_COLORS = ["var(--primary)", NEON.violet, NEON.blue, NEON.magenta];
/** 右边的雨：雾、低饱和，把主色和霓虹都往灰里调。 */
const RAIN_MIST_COLORS = [
  `color-mix(in oklab, var(--primary) 34%, ${MIST})`,
  `color-mix(in oklab, ${NEON.violet} 32%, ${MIST})`,
  `color-mix(in oklab, ${NEON.blue} 30%, ${MIST})`,
];

const RAIN_CSS = `
@keyframes auth-rain-fall {
  from { transform: translate3d(0, -110%, 0); }
  to   { transform: translate3d(0, 130%, 0); }
}
/* 注意：这里**不能**加 will-change: transform。
   一行 24 个字符 × 18 列（左侧）+ 26 列（右侧）≈ 1100 个元素，每个都会因此被提升
   成独立的 GPU 合成层，显存直接爆掉，浏览器表现为卡顿、掉帧、甚至整页闪退。
   transform 动画本身已经走合成，不需要这个提示。 */
.auth-rain-col {
  position: absolute;
  top: 0;
  display: flex;
  flex-direction: column;
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  animation-name: auth-rain-fall;
  animation-timing-function: linear;
  animation-iteration-count: infinite;
  /* 遮罩提到「列」级别，一列一个，而不是每个字符一个 */
  -webkit-mask-image: linear-gradient(to bottom, #000 0%, #000 52%, transparent 100%);
  mask-image: linear-gradient(to bottom, #000 0%, #000 52%, transparent 100%);
}
.auth-rain-col > i {
  font-style: normal;
  opacity: 0.16;
}
.auth-rain-col > i:nth-last-child(-n+4) { opacity: 0.45; }
.auth-rain-col > i:last-child {
  opacity: 1;
  filter: brightness(1.5) saturate(1.2);
  text-shadow: 0 0 7px currentColor;
}
/* 雾版：更淡，结尾只轻微提亮。不用 blur 滤镜 —— 每列一个模糊滤镜同样很吃 GPU。 */
.auth-rain-mist .auth-rain-col > i {
  opacity: 0.09;
}
.auth-rain-mist .auth-rain-col > i:nth-last-child(-n+4) { opacity: 0.20; }
.auth-rain-mist .auth-rain-col > i:last-child {
  opacity: 0.5;
  filter: brightness(1.25);
  text-shadow: none;
}
@media (prefers-reduced-motion: reduce) {
  .auth-rain-col { animation: none !important; opacity: 0.28; }
}
`;

/**
 * 矩阵雨。
 *
 * @param variant "full" 左侧（18 列 / 11px / 浓色）；"mist" 右侧（26 列 / 9px / 雾色）
 */
export function AuthRain({
  variant = "full",
  className = "",
}: {
  variant?: "full" | "mist";
  className?: string;
}) {
  const isMist = variant === "mist";
  // 节点数刻意压得比较低：每个字符都是一个 DOM 节点 + 一段 CSS 动画。
  // 早期版本用 18×24 + 26×26 ≈ 1100 个，在低配机器上直接把浏览器拖到闪退。
  // 12×14 + 16×14 = 392 个，视觉密度几乎不变，GPU 压力降到三分之一。
  const cols = isMist ? 16 : 12;
  const rows = isMist ? 14 : 14;
  const fontSize = isMist ? 9 : 11;
  const colors = isMist ? RAIN_MIST_COLORS : RAIN_FULL_COLORS;
  const seedBase = isMist ? 400 : 0;

  return (
    <>
      <style dangerouslySetInnerHTML={{ __html: RAIN_CSS }} />
      <div
        className={`pointer-events-none absolute inset-0 overflow-hidden ${
          isMist ? "auth-rain-mist opacity-[0.40]" : "opacity-80"
        } ${className}`}
        style={
          isMist
            ? {
                // 中心（表单区）挖空，四周才有雾 —— 不然字压在输入框下面会碍眼
                maskImage:
                  "radial-gradient(ellipse 62% 58% at 50% 44%, transparent 6%, #000 78%)",
                WebkitMaskImage:
                  "radial-gradient(ellipse 62% 58% at 50% 44%, transparent 6%, #000 78%)",
              }
            : undefined
        }
      >
        {Array.from({ length: cols }).map((_, c) => {
          const s = seedBase + c;
          const left = (c / cols) * 100 + prnd(s) * 2.6;
          const duration = (isMist ? 7 : 5.5) + prnd(s + 100) * (isMist ? 9 : 7.5);
          const delay = -prnd(s + 200) * (isMist ? 16 : 12);
          const color = colors[c % colors.length];
          return (
            <div
              key={c}
              className="auth-rain-col"
              style={{
                left: `${left}%`,
                color,
                fontSize: `${fontSize}px`,
                lineHeight: isMist ? 1.7 : 1.45,
                animationDuration: `${duration.toFixed(2)}s`,
                animationDelay: `${delay.toFixed(2)}s`,
              }}
            >
              {Array.from({ length: rows }).map((_, r) => (
                <i key={r}>{RAIN_GLYPHS[Math.floor(prnd(s * 71 + r * 13) * RAIN_GLYPHS.length)]}</i>
              ))}
            </div>
          );
        })}
      </div>
    </>
  );
}

const VISUAL_CSS = `
@keyframes auth-sweep { to { transform: rotate(360deg); } }
@keyframes auth-ring-pulse {
  0%, 100% { opacity: 0.42; transform: scale(1); }
  50%      { opacity: 1;    transform: scale(1.028); }
}
@keyframes auth-cross-spin { to { transform: rotate(360deg); } }
@keyframes auth-blip {
  0%, 90%, 100% { opacity: 0; transform: scale(0.8); }
  45%, 62%      { opacity: 1; transform: scale(1); }
}
@keyframes auth-logo-breath {
  0%, 100% { opacity: 1;   transform: scale(1); }
  50%      { opacity: 0.9; transform: scale(1.02); }
}
.auth-sweep {
  background: conic-gradient(
    from 0deg,
    transparent 0deg,
    transparent 288deg,
    color-mix(in oklab, var(--primary) 10%, transparent) 312deg,
    color-mix(in oklab, ${NEON.violet} 34%, transparent) 338deg,
    color-mix(in oklab, var(--primary) 54%, transparent) 353deg,
    transparent 360deg
  );
  animation: auth-sweep 4.2s linear infinite;
}
.auth-ring { animation: auth-ring-pulse 3.2s ease-in-out infinite; }
.auth-cross { animation: auth-cross-spin 34s linear infinite reverse; }
.auth-blip { animation: auth-blip 2.6s ease-in-out infinite; }
.auth-logo {
  filter: brightness(0) invert(1)
          drop-shadow(0 0 10px color-mix(in oklab, var(--primary) 70%, transparent))
          drop-shadow(0 0 26px color-mix(in oklab, ${NEON.violet} 55%, transparent));
  animation: auth-logo-breath 3.6s ease-in-out infinite;
}
@keyframes auth-type { from { max-width: 0; } to { max-width: 100%; } }
@keyframes auth-caret {
  0%, 49%   { opacity: 1; }
  50%, 100% { opacity: 0; }
}
.auth-term {
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  font-size: 10px;
  line-height: 1.75;
  text-align: left;
  opacity: 0.92;
}
.auth-term-line {
  display: flex;
  align-items: center;
  gap: 6px;
  white-space: nowrap;
  overflow: hidden;
}
.auth-term-line > b {
  font-weight: 500;
  color: ${NEON.violet};
  flex: none;
  text-shadow: 0 0 8px color-mix(in oklab, ${NEON.violet} 75%, transparent);
}
.auth-term-line > span {
  display: inline-block;
  overflow: hidden;
  white-space: nowrap;
  width: fit-content;
  color: #edeef0;
  animation: auth-type 3.4s steps(34, end) infinite;
}
.auth-term-caret {
  display: inline-block;
  width: 5px;
  height: 10px;
  background: ${NEON.blue};
  box-shadow: 0 0 8px ${NEON.blue};
  animation: auth-caret 1s steps(1) infinite;
  flex: none;
}
.auth-term-ok { color: ${NEON.green}; }
.auth-term-note { color: ${NEON.amber}; }
.auth-term-dim { color: #8f8f95; }
@media (prefers-reduced-motion: reduce) {
  .auth-sweep, .auth-ring, .auth-cross, .auth-blip, .auth-logo,
  .auth-term-line > span, .auth-term-caret { animation: none !important; }
  .auth-sweep { transform: rotate(45deg); }
  .auth-blip  { opacity: 0.75; }
}
`;

/** 左面板外壳：深底 + 三色光晕 + 浓雨 + 终端。 */
export function AuthPanel({ children }: { children: React.ReactNode }) {
  return (
    <div className="relative hidden overflow-hidden bg-[#08080a] lg:flex lg:w-1/2">
      <style dangerouslySetInnerHTML={{ __html: VISUAL_CSS }} />

      {/* 三色光晕 */}
      <div
        className="pointer-events-none absolute inset-0"
        style={{
          background: [
            "radial-gradient(circle at 50% 44%, color-mix(in oklab, var(--primary) 26%, transparent), transparent 56%)",
            `radial-gradient(circle at 80% 16%, color-mix(in oklab, ${NEON.violet} 24%, transparent), transparent 48%)`,
            `radial-gradient(circle at 16% 84%, color-mix(in oklab, ${NEON.blue} 20%, transparent), transparent 50%)`,
          ].join(", "),
        }}
      />

      {/* 矩阵雨（浓） */}
      <AuthRain variant="full" />



      {/* 内容 */}
      <div className="relative flex w-full flex-col items-center justify-center p-12 text-center">
        {children}
        <div className="auth-term pointer-events-none mt-10 w-full max-w-[17rem]">
          <div>
            <span className="auth-term-ok">[+]</span> <span className="auth-term-dim">23 hosts up · 118 open ports</span>
          </div>
          <div className="auth-term-line">
            <b>root@artex:~#</b>
            <span>nmap -sV --top-ports 1000 …</span>
            <i className="auth-term-caret" />
          </div>
          <div>
            <span className="auth-term-note">[*]</span> <span className="auth-term-dim">正在解析指纹…</span>
          </div>
        </div>
      </div>
    </div>
  );
}

export function AuthVisual() {
  return (
    <div className="relative flex items-center justify-center">
      {/* 雷达扫描 */}
      <div className="pointer-events-none absolute size-80 overflow-hidden rounded-full">
        <div className="auth-sweep absolute inset-0" />
      </div>

      {/* 三圈：白 / 紫 / 蓝 */}
      <div className="auth-ring absolute size-80 rounded-full border border-white/12" />
      <div
        className="auth-ring absolute size-60 rounded-full border"
        style={{ animationDelay: "-1.05s", borderColor: `color-mix(in oklab, ${NEON.violet} 26%, transparent)` }}
      />
      <div
        className="auth-ring absolute size-40 rounded-full border"
        style={{ animationDelay: "-2.1s", borderColor: `color-mix(in oklab, ${NEON.blue} 30%, transparent)` }}
      />

      {/* 十字准星 */}
      <div className="auth-cross pointer-events-none absolute size-80">
        <span className="absolute left-1/2 top-0 h-1/2 w-px -translate-x-1/2 bg-white/10" />
        <span className="absolute bottom-0 left-1/2 h-1/2 w-px -translate-x-1/2 bg-white/10" />
        <span className="absolute left-0 top-1/2 h-px w-1/2 -translate-y-1/2 bg-white/10" />
        <span className="absolute right-0 top-1/2 h-px w-1/2 -translate-y-1/2 bg-white/10" />
      </div>

      {/* 回波点 */}
      {[
        { top: "10%", left: "66%", size: 6, delay: "0s", color: "var(--primary)" },
        { top: "72%", left: "18%", size: 5, delay: "0.9s", color: NEON.violet },
        { top: "44%", left: "92%", size: 5, delay: "1.7s", color: NEON.blue },
        { top: "86%", left: "56%", size: 4, delay: "2.2s", color: NEON.magenta },
      ].map((p, i) => (
        <span
          key={i}
          className="auth-blip pointer-events-none absolute rounded-full"
          style={{
            top: p.top,
            left: p.left,
            width: p.size,
            height: p.size,
            animationDelay: p.delay,
            background: p.color,
            boxShadow: `0 0 8px ${p.color}, 0 0 18px color-mix(in oklab, ${p.color} 45%, transparent)`,
          }}
        />
      ))}

      {/* logo */}
      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img src="/logo.png" alt="ARTEX" width={160} height={160} className="auth-logo relative" />
    </div>
  );
}
