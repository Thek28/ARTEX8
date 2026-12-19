import * as React from "react";

import type { LucideIcon } from "lucide-react";

/**
 * 枪形图标（狙击步枪轮廓）。
 *
 * 为什么自己画：lucide 出于内容政策不收录枪械图标，而「武器库（知识库）」用书架
 * `Library` 语义不贴。这个图形按 lucide 的规格做（24×24 viewBox、stroke 2、
 * round cap/join、currentColor），所以能和侧栏其它图标混排而不突兀。
 *
 * 造型取「多段线条」而不是闭合多边形：24px 甚至 16px 下，块状手枪会糊成一个方块，
 * 而长枪管＋机匣＋握把＋枪托这几笔即使缩到 16px 仍能看出是枪。
 *
 * 用法与 lucide 图标一致：
 *   <GunIcon className="size-4" style={{ color: "#d4a017" }} />
 *
 * 导出时断言成 LucideIcon，这样可以直接塞进 sidebar-items 的 icon 字段。
 */
const GunIconImpl = React.forwardRef<SVGSVGElement, React.SVGProps<SVGSVGElement>>(
  (props, ref) => (
    <svg
      ref={ref}
      xmlns="http://www.w3.org/2000/svg"
      width="24"
      height="24"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      {...props}
    >
      {/* 枪管 */}
      <path d="M2 10h18" />
      {/* 枪口 */}
      <path d="M20 9v2" />
      {/* 机匣（枪身） */}
      <path d="M8 10v4h9v-4" />
      {/* 握把 */}
      <path d="M12 14l-1.5 6" />
      {/* 枪托 */}
      <path d="M8 14l-4 3" />
      {/* 瞄具 */}
      <path d="M10 10V7" />
    </svg>
  ),
);
GunIconImpl.displayName = "GunIcon";

export const GunIcon = GunIconImpl as unknown as LucideIcon;
