/**
 * 背景装饰层：叠在 WebGL 动态背景（右下角红色光晕）之上，让一位回眸的女孩、
 * 一只跃起的黑猫和一枚金铃铛像从红晕里长出来。
 *
 * 素材：Cindy 首页底部 CTA 的三张原图（red-girl / red-cat / red-bell），
 * 红底已做色键抠图 + 半透明边缘反解前景色（去红溢），转成带 alpha 的 WebP，
 * 放在 /public/artex/glow/。
 *
 * 约束：
 *  - 纯装饰：aria-hidden + pointer-events:none，不拦截任何交互、不进入无障碍树；
 *  - 层级 z-index:-9：在 WebGL 背景（-z-10）之上、页面内容之下；
 *    登录页 / 初始化页有不透明底色，会自然盖住它，所以只出现在主站；
 *  - 仅深色主题显示（浅色主题页面没有红色光晕，不叠加）；
 *  - 桌面端：角色有极慢的呼吸 / 漂浮 / 铃铛轻摆，光晕缓慢明暗呼吸；
 *    移动端人物保持静止、整体透明度降到 66%，只保留光晕的明暗呼吸（省电、省 GPU）。
 */

import "./glow-characters.css";

export function GlowCharacters() {
  return (
    <div className="gc-layer" aria-hidden="true">
      {/* 压暗原光晕的过曝亮核，保留外圈红雾 */}
      <div className="gc-tame" />
      {/* 女孩身后的红色逆光 */}
      <div className="gc-halo" />

      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img className="gc-cat" src="/artex/glow/cat.webp" alt="" draggable={false} decoding="async" />
      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img className="gc-bell" src="/artex/glow/bell.webp" alt="" draggable={false} decoding="async" />

      <div className="gc-girl-wrap">
        {/* eslint-disable-next-line @next/next/no-img-element */}
        <img className="gc-girl" src="/artex/glow/girl.webp" alt="" draggable={false} decoding="async" />
      </div>

      {/* 红晕从底部回打到她身上的暖光 */}
      <div className="gc-spill" />
      {/* 底部收边 */}
      <div className="gc-vignette" />
    </div>
  );
}
