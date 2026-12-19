"use client";

/**
 * 全屏隐藏水印。
 *
 * 为什么用 SVG 平铺背景而不是渲染一堆 span:
 *  - 一个节点、一次绘制，几千个字符也不占 DOM（大屏/长时间开着不掉帧）；
 *  - 用 data URI 背景，文字不进可访问性树、不被选中、不被复制；
 *  - 指向性 pointer-events:none，完全不挡交互；
 *  - 不随主题变化（浅色底上稍微加深一档，保证两种主题下都能看见但不刺眼）。
 *
 * 视觉要求是"满屏、但要几乎看不出来"：默认透明度 0.045，深色主题 0.03。
 * 属于版权/溯源标记，不参与任何业务逻辑，也不做任何网络请求。
 */

const TEXT = "@facai112113114";

/** 一块平铺单元：斜着写一行水印，做成 420×220 的瓦片。 */
function tileSvg(): string {
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" width="420" height="220">
    <text x="10" y="120" font-family="-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,'Helvetica Neue',Arial,sans-serif"
      font-size="20" font-weight="600" fill="currentColor" opacity="0.85"
      transform="rotate(-24 10 120)">${TEXT}</text>
    <text x="230" y="210" font-family="-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,'Helvetica Neue',Arial,sans-serif"
      font-size="20" font-weight="600" fill="currentColor" opacity="0.85"
      transform="rotate(-24 230 210)">${TEXT}</text>
  </svg>`;
  return `url("data:image/svg+xml;utf8,${encodeURIComponent(svg)}")`;
}

export function ScreenWatermark() {
  return (
    <div
      aria-hidden="true"
      data-artex-watermark="1"
      className="pointer-events-none fixed inset-0 z-[60] select-none"
      style={{
        backgroundImage: tileSvg(),
        backgroundRepeat: "repeat",
        // 深色主题下调得更淡：黑底上同样的白色更容易被注意到
        opacity: 0.045,
        mixBlendMode: "normal",
        color: "rgb(120 120 120)",
      }}
    />
  );
}
