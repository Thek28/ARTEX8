"use client";

// 攻击图：把探索过程按「攻击阶段」分列画出来，并高亮最优 RCE 路径。
//
// 与 exploration-graph 的区别：
//   exploration-graph  按「探索关系」画（意图派生了哪些事实），是过程视图
//   attack-graph       按「攻击阶段」画（入口→服务→漏洞→立足点→终点），是战果视图
//
// 布局规则（决定这张图好不好读）：
//   · 横轴 = 攻击推进阶段，从左到右：目标 → 信息/服务 → 危险点 → 漏洞 → 凭据 → 立足点 → 终点
//   · 同列内按节点 id 纵向排开，保证位置稳定（刷新不跳）
//   · 最优 RCE 路径的边用橙色加粗，内网横向（PIVOTS_TO）用紫色虚线 —— 两者颜色不重叠，
//     避免"看起来是同一条线"
//
// 用 @xyflow/react（项目已有依赖），不引入新库。

import * as React from "react";
import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  useReactFlow,
  MarkerType,
  MiniMap,
  Panel,
  Position,
  ReactFlow,
  ReactFlowProvider,
  type Edge as RFEdge,
  type Node as RFNode,
  type NodeProps,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";

import { DownloadIcon, Maximize2Icon, Minimize2Icon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import type { AttackEdge, AttackGraphData, AttackNode, AttackNodeType } from "@/lib/types";

// ---- 视觉规范 ----

// 每种节点类型的颜色与中文名。颜色按"危险程度递增"排：灰 → 蓝 → 橙 → 红 → 紫 → 绿
const TYPE_STYLE: Record<AttackNodeType, { color: string; label: string; rank: number }> = {
  target: { color: "#3a3d42", label: "目标", rank: 0 },
  info: { color: "#7c8794", label: "信息", rank: 1 },
  service: { color: "#3fa9f5", label: "服务", rank: 1 },
  danger: { color: "#f5ad3c", label: "危险点", rank: 2 },
  vuln: { color: "#e5484d", label: "漏洞", rank: 3 },
  credential: { color: "#a97cf5", label: "凭据", rank: 4 },
  foothold: { color: "#3ddc97", label: "立足点", rank: 5 },
  goal: { color: "#7ee2b8", label: "终点", rank: 6 },
};

// 分列顺序：图表横轴
// shortLabel 把长标题压短。
//
// 探索图里的 label 常常是整段描述（"ThinkPHP 3.1.3 站群 CMS：Home/Order::get_html1
// 零凭证覆写线上模板文件"），直接画到图上会互相压住。这里取"冒号/括号前的产品名 +
// 后半段的首个关键词"，保证还能认出是什么。
function shortLabel(label: string): string {
  const raw = (label || "").trim();

  // 从长描述里提取"最像标识符"的片段：
  //   "源站复测 · 无匿名上传面 (umedi…"        → 无匿名上传面
  //   "ThinkPHP 3.1.3 站群 CMS：Home/Order::get_html1 零凭证…" → Home/Order::get_html1
  //   "80/443 端口开放，Server: nginx"         → 80/443 端口
  // 图上要的是"能认出是哪一个"，不是完整描述 —— 完整内容点开抽屉看。

  // 1) 优先取 URL 路径形态（/xxx/yyy）
  const path = raw.match(/\/[A-Za-z0-9_\-]+(?:\/[A-Za-z0-9_\-]+){0,2}/);
  // 2) 其次取「冒号后」的接口名（Home/Order::get_html1）
  const api = raw.match(/[A-Z][A-Za-z]*\/[A-Za-z_]+(?::::?[a-z_]+)?/);
  // 3) 端口/服务形态
  const port = raw.match(/\d{1,5}\/\d{1,5}|\d{2,5}\s*端口/);

  if (port) return trunc(port[0], 18);
  if (api && api[0].length >= 6) return trunc(api[0], 22);
  if (path) return trunc(path[0], 22);

  // 4) 兜底：冒号前的短语（取最具体的后半段）
  const parts = raw.split(/[：:]/).map((x) => x.trim()).filter(Boolean);
  if (parts.length >= 2) {
    return trunc(parts[parts.length - 1], 20);
  }
  // 5) 最后：按标点切第一个词组
  const seg = raw.split(/[，,。；;、\s]/)[0];
  return trunc(seg || raw, 20);
}

// fmtTime 把 unix 秒格式化成 "2026/11/10 04:40:15"，抽屉里展示发现时间用。
function fmtTime(unix: number): string {
  const d = new Date(unix * 1000);
  const p = (x: number) => String(x).padStart(2, '0');
  return `${d.getFullYear()}/${p(d.getMonth() + 1)}/${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

function trunc(s: string, n: number): string {
  const t = s.trim();
  return t.length > n ? t.slice(0, n) + "…" : t;
}


const COLUMN_ORDER: AttackNodeType[] = [
  "target",
  "service",
  "info",
  "danger",
  "vuln",
  "credential",
  "foothold",
  "goal",
];

// 力导向布局参数。
//
// 为什么不用严格网格：144 个节点排成列会互相压住、连线全糊在一起。
// 混合式更好读 —— 横轴仍按攻击阶段分列（看出推进顺序），纵轴让力导向自然散开
// （避免同列堆积）。StrikeAgent_AtkBrain-Flash 用的就是这个思路。
const COLUMN_GAP = 190;   // 标签改成垂直排列后，节点只占 112 宽，列距可收紧
const NODE_GAP_Y = 88;    // 圆点 30 + 两行文字 30 + 呼吸余量

// 每类最多画几个 —— 这是"乱不乱"的决定性因素。
//
// 144 个节点全画时，斥力再大也撑不开：屏幕就那么大，最后一定糊成一团。
// 按类型分配预算：战果（漏洞/立足点/终点）全留，过程信息（info/danger）砍到个位数。
// 砍掉的不是丢掉 —— 关掉「只看攻击链」仍能看到全部。
const TYPE_BUDGET: Record<AttackNodeType, number> = {
  target: 4,
  service: 6,
  info: 3,
  danger: 4,
  vuln: 99,
  credential: 5,
  foothold: 99,
  goal: 99,
};
const REPULSE = 9000;     // 节点间斥力强度（3000 撑不开 80 个节点）
const ATTRACT = 0.045;    // 相连节点的吸引力
const COLUMN_PULL = 0.14; // 拉回本列的水平力
const ITERATIONS = 320;   // 迭代次数（节点多时需要更多轮才收敛）

// 边样式（三类，互不混淆）
const EDGE_STYLE = {
  // 最优 RCE 路径：橙色实线加粗，永远最高优先级
  rcePath: { stroke: "#e2373d", strokeWidth: 2.6, dash: undefined },
  // 内网横向：紫色虚线
  pivot: { stroke: "#9aa0a6", strokeWidth: 2.2, dash: "6,4" },
  // 普通线索：中性灰线。
  // 原来 #2d3542 + 0.5px 在纯黑底上几乎看不见 —— 图上一片节点，却看不出
  // 它们之间怎么连的。提到 #46566b + 1px，与黑底对比度约 4.5:1：
  // 不抢橙色主路径的视觉优先级，但能看清走向。
  normal: { stroke: "#46566b", strokeWidth: 1, dash: undefined },
};

// ---- 自定义节点 ----

type AttackFlowNode = RFNode<{
  node: AttackNode;
  onPath: boolean;
  dim: boolean;
  onHover?: (id: number | null) => void;
}>;

function AttackNodeCard({ data }: NodeProps<AttackFlowNode>) {
  const { node, onPath, dim, onHover } = data;
  const t = (node.attack_type || "info") as AttackNodeType;
  const style = TYPE_STYLE[t] ?? TYPE_STYLE.info;

  // 圆点大小：路径上的 / 可收口的更大 —— 视觉上"打得越深越显眼"
  const isTerminal = node.is_rce || t === "foothold" || t === "goal";
  const r = isTerminal ? 13 : onPath ? 11 : 9;

  // 圆点容器尺寸固定 30×30，Handle 放进这个容器里 —— 这样连线端点精确落在
  // 圆心，而不是落在整个节点（圆点+两行文字）的垂直中点。
  // 早前把 Handle 放在节点根容器上，端点跑到标签的左右两侧，看起来"线没连到点"。
  const DOT_BOX = 38; // 容得下最大外圈：r=13 → 26 + 外扩 10 = 36，取 38 留余量

  return (
    <div
      className={
        "group flex flex-col items-center transition-all duration-150 " +
        (dim ? "opacity-20" : "opacity-100")
      }
      title={node.label}
      onMouseEnter={() => onHover?.(node.id)}
      onMouseLeave={() => onHover?.(null)}
    >
      {/* 圆点区。
          定位方式很重要：这里用「绝对定位铺满 + flex 居中」，**不用 translate**。
          因为 Tailwind v4 的 -translate-x-1/2 生成的是独立的 translate 属性，
          而 CSS animation 用的是 transform —— 两者会同时生效、叠加偏 50%，
          表现就是"圆点和外圈错位"。用 flex 居中就没有这个冲突。 */}
      <div className="relative" style={{ width: DOT_BOX, height: DOT_BOX }}>
        <Handle
          type="target"
          position={Position.Left}
          style={{ left: 0, top: DOT_BOX / 2, transform: "translate(-50%, -50%)" }}
          className="!size-1 !min-h-0 !min-w-0 !border-0 !bg-transparent"
        />
        <Handle
          type="source"
          position={Position.Right}
          style={{ left: DOT_BOX, top: DOT_BOX / 2, transform: "translate(-50%, -50%)" }}
          className="!size-1 !min-h-0 !min-w-0 !border-0 !bg-transparent"
        />

        {/* 路径外圈：flex 居中，同心包裹 */}
        {onPath && (
          <span className="absolute inset-0 flex items-center justify-center">
            <span
              className="rounded-full border-2 border-[#e2373d]/40"
              style={{
                width: r * 2 + 10,
                height: r * 2 + 10,
                boxShadow: "0 0 10px rgba(249,115,22,0.55)",
              }}
            />
          </span>
        )}

        {/* 圆点：flex 居中；动画只用 scale（独立属性，不与 transform 打架） */}
        <span className="absolute inset-0 flex items-center justify-center">
          <span
            className={"rounded-full " + (isTerminal ? "attack-dot-pulse" : "attack-dot-in")}
            style={{
              width: r * 2,
              height: r * 2,
              background: style.color,
              boxShadow: isTerminal ? `0 0 12px ${style.color}` : "none",
              border: "1.5px solid rgba(255,255,255,0.18)",
              animationDelay: `${(node.id % 20) * 40}ms`,
            }}
          />
        </span>
      </div>

      {/* 标签：圆点正下方，两行居中 */}
      <div className="-mt-0.5 flex w-[112px] min-w-0 flex-col items-center text-center">
        <div className="flex items-center justify-center gap-1">
          <span className="text-[9px] font-semibold tracking-wide" style={{ color: style.color }}>
            {style.label}
          </span>
          {node.is_rce && <span className="text-[8px] font-bold text-[#e2373d]">RCE</span>}
        </div>
        <div className="w-full truncate text-[10px] leading-tight text-foreground/75">
          {shortLabel(node.label)}
        </div>
      </div>
    </div>
  );
}

const nodeTypes = { attack: AttackNodeCard };

// ---- 分区布局 ----

// 计算每个节点的坐标：横轴按阶段分列，纵轴在同列内排开。
// ---- 分层布局（与探索图同款）----
//
// 早前用的是力导向 + 列约束，视觉上"活"但会漂：节点位置不稳定、连线交叉、
// 用户读不出结构。改成分层 DAG 布局后：
//   · 横轴 = 拓扑层级（入口在左、终点在右），语义和攻击推进顺序天然一致
//   · 同层内按「重要性 + id」排序，位置确定（刷新不变）
//   · 同层纵向居中对齐，整列看起来整齐
//
// 这是标准 Sugiyama 思路的简化版：先算层（最长路径），再层内排序，不做交叉最小化
// （攻击图的边本来就稀疏，实测排序后交叉已经可接受）。

const LAYER_GAP = 210; // 层之间的横向距离
const ROW_GAP = 92;    // 同层节点的纵向间距

// layerOf 用攻击语义定层号：保证「目标在左、终点在右」的语义顺序，
// 而不是纯拓扑（纯拓扑下手气不好会把漏洞排到目标左边）。
function layerOf(t: AttackNodeType): number {
  switch (t) {
    case "target":
      return 0;
    case "service":
    case "info":
      return 1;
    case "danger":
      return 2;
    case "vuln":
      return 3;
    case "credential":
      return 4;
    case "foothold":
      return 5;
    case "goal":
      return 6;
  }
  return 1;
}

function computeLayout(
  nodes: AttackNode[],
  priority: Set<number>,
): Map<number, { x: number; y: number }> {
  const pos = new Map<number, { x: number; y: number }>();

  // 按层分组
  const byLayer = new Map<number, AttackNode[]>();
  for (const n of nodes) {
    const layer = layerOf((n.attack_type || "info") as AttackNodeType);
    if (!byLayer.has(layer)) byLayer.set(layer, []);
    byLayer.get(layer)!.push(n);
  }

  // 层号压缩：中间空层不占位（比如没有凭据层时，立足点直接接在漏洞右边）
  const usedLayers = [...byLayer.keys()].sort((a, b) => a - b);
  const layerIndex = new Map<number, number>();
  usedLayers.forEach((l, i) => layerIndex.set(l, i));

  // 同层内排序：路径上的 / 可收口的在前，其次按 id（位置稳定）
  for (const [layer, list] of byLayer) {
    list.sort((a, b) => {
      const pa = priority.has(a.id) || a.is_rce ? 2 : 0;
      const pb = priority.has(b.id) || b.is_rce ? 2 : 0;
      if (pa !== pb) return pb - pa;
      return a.id - b.id;
    });
    const ci = layerIndex.get(layer)!;
    const totalH = (list.length - 1) * ROW_GAP;
    list.forEach((n, ri) => {
      pos.set(n.id, {
        x: ci * LAYER_GAP,
        // 纵向居中：整列相对 y=0 对称展开，视觉上整齐
        y: ri * ROW_GAP - totalH / 2,
      });
    });
  }

  return pos;
}



// ---- 主组件 ----

export function AttackGraphView({
  data,
  pathIds,
  focusOnly = true,
  className,
}: {
  data: AttackGraphData;
  pathIds: Set<number>;
  /** 只看攻击链：只画路径节点 + 它们的直接邻居（默认开 —— 全展开时 100+ 节点挤成一团没法读） */
  focusOnly?: boolean;
  className?: string;
}) {
  // 点节点看详情：图上看不到 payload 全貌，抽屉里给完整信息 + 关联边
  const [picked, setPicked] = React.useState<AttackNode | null>(null);
  // 导出 PNG 的状态（截图给客户做报告用）
  const [exporting, setExporting] = React.useState(false);
  // hover 某个节点时高亮它的关联链（上下游 2 跳），其余淡出 —— 这是"顺着一条线读下去"的关键
  const [hovered, setHovered] = React.useState<number | null>(null);
  // 时间回放：拖时间轴，只看「在该时刻之前出现」的节点。
  // t=null 表示不看时间（默认），t 有值时按 created_at 切片。
  const [replayT, setReplayT] = React.useState<number | null>(null);
  // 全屏：浏览器 Fullscreen API（不用 CSS 固定定位，避免和 React Flow 的
  // 尺寸监听打架 —— 它靠 ResizeObserver 重算视口，真全屏最稳）
  const [isFullscreen, setIsFullscreen] = React.useState(false);
  const wrapRef = React.useRef<HTMLDivElement | null>(null);

  React.useEffect(() => {
    const onFs = () => setIsFullscreen(!!document.fullscreenElement);
    document.addEventListener("fullscreenchange", onFs);
    return () => document.removeEventListener("fullscreenchange", onFs);
  }, []);

  // 一次性清掉早前存下的坐标（那批是布局错乱时期写的，留着只会让图更歪）
  React.useEffect(() => {
    try {
      for (const k of Object.keys(localStorage)) {
        if (k.startsWith("artex.attackgraph.")) localStorage.removeItem(k);
      }
    } catch {
      /* ignore */
    }
  }, []);

  const toggleFullscreen = React.useCallback(() => {
    const el = wrapRef.current;
    if (!el) return;
    if (document.fullscreenElement) {
      void document.exitFullscreen();
    } else {
      void el.requestFullscreen().catch(() => {
        alert("浏览器拒绝了全屏请求（可能需要在用户手势中触发）");
      });
    }
  }, []);

  // 把 SVG 序列化后画到 canvas 再导出 PNG。
  // React Flow 渲染的是 SVG，但它用了 foreignObject（HTML 节点），直接 drawImage
  // 会失败 —— 所以这里把 SVG 里的 foreignObject 替换成等价的纯文本 rect，
  // 保证导出的图能看清节点标题。
  const exportPNG = React.useCallback(async () => {
    const root = document.querySelector<SVGSVGElement>(".attack-graph-export svg.react-flow__renderer, .attack-graph-export .react-flow__viewport");
    const svg = root?.closest("svg") ?? document.querySelector<SVGSVGElement>(".attack-graph-export svg");
    if (!svg) {
      alert("没找到图，先让图渲染出来再导出");
      return;
    }
    setExporting(true);
    try {
      const clone = svg.cloneNode(true) as SVGSVGElement;
      // 补命名空间与尺寸
      const box = svg.getBoundingClientRect();
      clone.setAttribute("xmlns", "http://www.w3.org/2000/svg");
      clone.setAttribute("width", String(Math.max(800, box.width)));
      clone.setAttribute("height", String(Math.max(600, box.height)));

      // foreignObject → 纯文本（否则 canvas 画不出来）
      clone.querySelectorAll("foreignObject").forEach((fo) => {
        const text = (fo.textContent || "").replace(/\s+/g, " ").trim().slice(0, 60);
        const x = fo.getAttribute("x") || "0";
        const y = fo.getAttribute("y") || "0";
        const w = parseInt(fo.getAttribute("width") || "0", 10) || 180;
        const h = parseInt(fo.getAttribute("height") || "0", 10) || 40;
        const g = document.createElementNS("http://www.w3.org/2000/svg", "g");
        const rect = document.createElementNS("http://www.w3.org/2000/svg", "rect");
        rect.setAttribute("x", x);
        rect.setAttribute("y", y);
        rect.setAttribute("width", String(w));
        rect.setAttribute("height", String(h));
        rect.setAttribute("rx", "6");
        rect.setAttribute("fill", "#121821");
        rect.setAttribute("stroke", "#334155");
        const t = document.createElementNS("http://www.w3.org/2000/svg", "text");
        t.setAttribute("x", String(parseInt(x, 10) + 8));
        t.setAttribute("y", String(parseInt(y, 10) + h / 2 + 4));
        t.setAttribute("fill", "#e5e7eb");
        t.setAttribute("font-size", "11");
        t.setAttribute("font-family", "sans-serif");
        t.textContent = text;
        g.appendChild(rect);
        g.appendChild(t);
        fo.replaceWith(g);
      });

      // 背景铺底（SVG 透明导出的 PNG 在报告里很难看）
      const bg = document.createElementNS("http://www.w3.org/2000/svg", "rect");
      bg.setAttribute("width", "100%");
      bg.setAttribute("height", "100%");
      bg.setAttribute("fill", "#0b0f14");
      clone.insertBefore(bg, clone.firstChild);

      const xml = new XMLSerializer().serializeToString(clone);
      const blob = new Blob([xml], { type: "image/svg+xml;charset=utf-8" });
      const url = URL.createObjectURL(blob);
      const img = new Image();
      img.crossOrigin = "anonymous";
      await new Promise<void>((resolve, reject) => {
        img.onload = () => resolve();
        img.onerror = () => reject(new Error("SVG 转图片失败"));
        img.src = url;
      });

      const scale = 2; // 2x 高清，报告里放大不糊
      const canvas = document.createElement("canvas");
      canvas.width = img.width * scale;
      canvas.height = img.height * scale;
      const ctx = canvas.getContext("2d");
      if (!ctx) throw new Error("canvas 不可用");
      ctx.fillStyle = "#0b0f14";
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      ctx.drawImage(img, 0, 0, canvas.width, canvas.height);
      URL.revokeObjectURL(url);

      const a = document.createElement("a");
      const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-");
      a.download = `攻击图-${stamp}.png`;
      a.href = canvas.toDataURL("image/png");
      a.click();
    } catch (e) {
      alert("导出失败：" + (e instanceof Error ? e.message : String(e)));
    } finally {
      setExporting(false);
    }
  }, []);
  // 过滤 + 预算截断（只在数据变化时算一次）
  const visible = React.useMemo(() => {
    let valid = (data.nodes ?? []).filter((n) => n.attack_type !== "");

    // 时间回放：只留该时刻之前产生的节点
    if (replayT !== null) {
      valid = valid.filter((n) => (n.created_at ?? 0) <= replayT && (n.created_at ?? 0) > 0);
    }

    // 只看攻击链：保留路径节点 + 一跳邻居
    if (focusOnly && pathIds.size > 0) {
      const keep = new Set<number>(pathIds);
      for (const e of data.edges ?? []) {
        if (keep.has(e.src) || keep.has(e.dst)) {
          keep.add(e.src);
          keep.add(e.dst);
        }
      }
      valid = valid.filter((n) => keep.has(n.id));
    }

    const onPathSet = new Set<number>();
    for (const e of data.edges ?? []) {
      if (e.on_path) {
        onPathSet.add(e.src);
        onPathSet.add(e.dst);
      }
    }
    for (const id of pathIds) onPathSet.add(id);

    // 类型预算：80 个节点不砍就永远糊成一团
    const keepByType = new Map<AttackNodeType, AttackNode[]>();
    for (const n of valid) {
      const t = (n.attack_type || "info") as AttackNodeType;
      if (!keepByType.has(t)) keepByType.set(t, []);
      keepByType.get(t)!.push(n);
    }
    const kept = new Set<number>();
    for (const [t, list] of keepByType) {
      const budget = TYPE_BUDGET[t] ?? 6;
      const sorted = [...list].sort((a, b) => {
        const pa = onPathSet.has(a.id) || a.is_rce ? 2 : 0;
        const pb = onPathSet.has(b.id) || b.is_rce ? 2 : 0;
        if (pa !== pb) return pb - pa;
        return a.id - b.id;
      });
      for (const n of sorted.slice(0, budget)) kept.add(n.id);
    }
    const placed = valid.filter((n) => kept.has(n.id));

    // 只保留两端都画出来的边，并且**只画有信息量的**。
    //
    // 208 条边全画时，每两个节点之间都有线，图就成了一张蜘蛛网 —— 看不清谁连谁。
    // 保留三类：
    //   · 最优路径上的边（橙色，主叙事线）
    //   · 一端是「可收口/立足点/终点」的边（说明"这条线打穿了"）
    //   · 一端是 target 的边（入口相关的关键线索）
    const placedIds = new Set(placed.map((n) => n.id));
    const typeOf = new Map(placed.map((n) => [n.id, n.attack_type]));
    const terminal = new Set(
      placed
        .filter((n) => n.is_rce || n.attack_type === "foothold" || n.attack_type === "goal")
        .map((n) => n.id),
    );
    const keptEdges = (data.edges ?? []).filter((e) => {
      if (!placedIds.has(e.src) || !placedIds.has(e.dst)) return false;
      if (e.on_path) return true;
      if (terminal.has(e.src) || terminal.has(e.dst)) return true;
      if (typeOf.get(e.src) === "target" || typeOf.get(e.dst) === "target") return true;
      return false;
    });

    return { nodes: placed, edges: keptEdges, onPath: onPathSet };
  }, [data, pathIds, focusOnly, replayT]);

  // 时间范围：给回放滑块定 min/max
  const timeRange = React.useMemo(() => {
    const ts = (data.nodes ?? [])
      .map((n) => n.created_at ?? 0)
      .filter((t) => t > 0)
      .sort((a, b) => a - b);
    if (ts.length < 2) return null;
    return { min: ts[0], max: ts[ts.length - 1] };
  }, [data.nodes]);

  // hover 关联集合：自身 + 直接相连 + 二跳
  const hoverSet = React.useMemo<Set<number> | null>(() => {
    if (hovered === null) return null;
    const set = new Set<number>([hovered]);
    const edges = visible.edges;
    for (const e of edges) {
      if (e.src === hovered) set.add(e.dst);
      if (e.dst === hovered) set.add(e.src);
    }
    for (const e of edges) {
      if (set.has(e.src) && !set.has(e.dst)) set.add(e.dst);
      else if (set.has(e.dst) && !set.has(e.src)) set.add(e.src);
    }
    return set;
  }, [hovered, visible]);

  // AutoFit 需要读一个"布局是否稳定"的信号。分层布局天生稳定，
  // 直接给个常量让它在 2.5s 兜底触发即可。
  const simAlphaRef = React.useRef(0);

  // 布局：分层 DAG（静态，位置确定 —— 刷新不变、不漂移）
  const layout = React.useMemo(
    () => computeLayout(visible.nodes, visible.onPath),
    [visible],
  );

  // 拖拽偏移：用户拖过的节点记一个相对位移，叠加在分层坐标上。
  // 不重建布局，所以拖动不会让其他节点乱跑（这正是"整齐"的前提）。
  const [offsets, setOffsets] = React.useState<Record<string, { dx: number; dy: number }>>({});

  const rfNodes = React.useMemo<AttackFlowNode[]>(() => {
    return visible.nodes.map((n) => {
      const base = layout.get(n.id) ?? { x: 0, y: 0 };
      const off = offsets[String(n.id)];
      return {
        id: String(n.id),
        type: "attack",
        position: { x: base.x + (off?.dx ?? 0), y: base.y + (off?.dy ?? 0) },
        data: {
          node: n,
          onPath: visible.onPath.has(n.id),
          dim: hoverSet
            ? !hoverSet.has(n.id)
            : pathIds.size > 0 && !visible.onPath.has(n.id),
          onHover: setHovered,
        },
      };
    });
  }, [visible, layout, offsets, hoverSet, pathIds]);

  const rfEdges = React.useMemo<RFEdge[]>(
    () =>
      visible.edges.map((e) =>
        toRFEdge(e, (id) => visible.nodes.find((n) => n.id === id)?.attack_type || undefined),
      ),
    [visible],
  );

  return (
    <ReactFlowProvider>
      {/* 高度必须挂在这层：h-full 只有在父级有确定高度时才生效，
          而 CardContent(p-0) 本身没有高度 —— 之前把 h-[72vh] 放在 ReactFlow 上、
          外层用 h-full，结果外层塌成 0，图整个不见。 */}
      <div
        ref={wrapRef}
        className={"attack-graph-export relative w-full " + (className ?? "")}
        style={isFullscreen ? { height: "100vh", background: "var(--background)" } : undefined}
      >
      <AttackGraphStyles />
      <ReactFlow
        nodes={rfNodes}
        edges={rfEdges}
        nodeTypes={nodeTypes}
        fitView
        fitViewOptions={{ padding: 0.2, maxZoom: 0.85 }}
        minZoom={0.08}
        maxZoom={1.6}
        proOptions={{ hideAttribution: true }}
        nodesDraggable
        nodesConnectable={false}
        elementsSelectable
        onNodeClick={(_, n) => {
          const d = (n.data as { node?: AttackNode } | undefined)?.node;
          if (d) setPicked(d);
        }}
        // 拖拽：只记位移，不重排其他节点。
        // 分层布局是"整齐"的基础，一旦让拖动带动全局就回到力导向的乱。
        onNodeDragStop={(_, n) => {
          const id = String(n.id);
          const base = layout.get(Number(n.id)) ?? { x: 0, y: 0 };
          setOffsets((prev) => ({
            ...prev,
            [id]: { dx: n.position.x - base.x, dy: n.position.y - base.y },
          }));
        }}
        className="h-full w-full"
      >
        <AutoFit alphaRef={simAlphaRef} />
        <Background variant={BackgroundVariant.Dots} gap={18} size={1} className="!bg-background" />
        {/* 样式必须加在子按钮上：React Flow 的 .react-flow__controls-button 默认
            background:white，只给容器设背景的话按钮还是白的，图标就看不清了。 */}
        <Controls
          showInteractive={false}
          className="!rounded-lg !border !shadow-sm [&>button]:!border-border [&>button]:!bg-card [&>button:hover]:!bg-accent [&_svg]:!fill-foreground"
        />
        <MiniMap
          pannable
          zoomable
          className="!rounded-lg !border !bg-card [&_svg]:!fill-foreground"
          nodeColor={(n) => {
            const d = n.data as { node?: AttackNode } | undefined;
            const t = (d?.node?.attack_type || "info") as AttackNodeType;
            return TYPE_STYLE[t]?.color ?? "#64748b";
          }}
          maskColor="rgba(0,0,0,0.6)"
        />
        {/* 时间回放条：拖它看攻击图怎么一步步长出来 */}
        {timeRange && (
          <Panel position="bottom-center">
            <ReplayBar
              min={timeRange.min}
              max={timeRange.max}
              value={replayT}
              onChange={setReplayT}
              total={visible.nodes.length}
            />
          </Panel>
        )}
        <Panel position="top-right" className="!flex !flex-col !items-end !gap-2">
          <div className="flex items-center gap-1.5">
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 gap-1.5 bg-card/95 px-2.5 text-[11px] backdrop-blur"
              onClick={() => toggleFullscreen()}
            >
              {isFullscreen ? <Minimize2Icon className="size-3.5" /> : <Maximize2Icon className="size-3.5" />}
              {isFullscreen ? "退出全屏" : "全屏"}
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              className="h-7 gap-1.5 bg-card/95 px-2.5 text-[11px] backdrop-blur"
              disabled={exporting}
              onClick={() => void exportPNG()}
            >
              <DownloadIcon className="size-3.5" />
              {exporting ? "导出中…" : "导出 PNG"}
            </Button>
          </div>
          <Legend />
        </Panel>
      </ReactFlow>
      </div>

      <NodeDetailSheet
        node={picked}
        edges={data.edges ?? []}
        nodes={data.nodes ?? []}
        onClose={() => setPicked(null)}
      />
    </ReactFlowProvider>
  );
}

// ---- 节点详情抽屉 ----

function NodeDetailSheet({
  node,
  edges,
  nodes,
  onClose,
}: {
  node: AttackNode | null;
  edges: AttackEdge[];
  nodes: AttackNode[];
  onClose: () => void;
}) {
  const byId = React.useMemo(() => {
    const m = new Map<number, AttackNode>();
    for (const n of nodes) m.set(n.id, n);
    return m;
  }, [nodes]);

  // 与该节点相连的出入边
  const related = React.useMemo(() => {
    if (!node) return { in: [] as AttackEdge[], out: [] as AttackEdge[] };
    return {
      in: edges.filter((e) => e.dst === node.id),
      out: edges.filter((e) => e.src === node.id),
    };
  }, [node, edges]);

  const t = (node?.attack_type || "info") as AttackNodeType;
  const style = TYPE_STYLE[t] ?? TYPE_STYLE.info;

  return (
    <Sheet open={node !== null} onOpenChange={(o) => (!o ? onClose() : undefined)}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 overflow-y-auto p-0 data-[side=right]:sm:max-w-lg">
        {node && (
          <>
            <SheetHeader className="border-b p-4">
              <div className="flex items-center gap-2 pr-8">
                <span className="flex size-8 shrink-0 items-center justify-center rounded-lg" style={{ background: style.color }}>
                  <span className="size-2.5 rounded-full bg-white/90" />
                </span>
                <div className="min-w-0 flex-1">
                  <SheetTitle className="truncate text-sm">{style.label}</SheetTitle>
                  <div className="mt-1 flex flex-wrap items-center gap-1.5 text-[11px] text-muted-foreground">
                    <span>节点 #{node.id}</span>
                    {node.is_rce && (
                      <Badge variant="outline" className="border-[#e2373d]/40 text-[9px] text-[#e2373d]">
                        可收口
                      </Badge>
                    )}
                    {node.severity && (
                      <Badge variant="secondary" className="text-[9px]">
                        {node.severity}
                      </Badge>
                    )}
                    {node.status && (
                      <Badge variant="outline" className="text-[9px]">
                        {node.status}
                      </Badge>
                    )}
                    {typeof node.score === "number" && node.score > 0 && (
                      <span className="text-[10px] text-[#e2373d]">风险 {node.score}</span>
                    )}
                    {node.created_at ? (
                      <span className="text-[10px]">{fmtTime(node.created_at)}</span>
                    ) : null}
                  </div>
                </div>
              </div>
            </SheetHeader>

            <div className="space-y-4 p-4">
              {node.summary ? (
                <section>
                  <div className="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
                    摘要
                  </div>
                  <p className="whitespace-pre-wrap break-words rounded-md border border-border bg-muted/30 p-3 text-xs leading-relaxed">
                    {node.summary}
                  </p>
                </section>
              ) : (
                <section>
                  <div className="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
                    内容
                  </div>
                  <p className="whitespace-pre-wrap break-words rounded-md border border-border bg-muted/30 p-3 text-xs leading-relaxed">
                    {node.label || "（无描述）"}
                  </p>
                </section>
              )}

              {node.evidence && (
                <section>
                  <div className="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
                    证据
                  </div>
                  <pre className="max-h-56 overflow-auto whitespace-pre-wrap break-words rounded-md border border-border bg-[#0d131b] p-3 text-[11px] leading-relaxed text-foreground/80">
                    {node.evidence}
                  </pre>
                </section>
              )}

              {node.reproduction && (
                <section>
                  <div className="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
                    复现步骤
                  </div>
                  <pre className="max-h-80 overflow-auto whitespace-pre-wrap break-words rounded-md border border-border bg-[#0d131b] p-3 text-[11px] leading-relaxed text-foreground/80">
                    {node.reproduction}
                  </pre>
                </section>
              )}

              {node.vuln_class && (
                <section>
                  <div className="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
                    漏洞类别
                  </div>
                  <code className="rounded bg-muted px-1.5 py-0.5 text-xs">{node.vuln_class}</code>
                </section>
              )}

              {node.asset_ids && node.asset_ids.length > 0 && (
                <section>
                  <div className="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
                    关联资产
                  </div>
                  <div className="flex flex-wrap gap-1.5">
                    {node.asset_ids.map((a) => (
                      <Badge key={a} variant="outline" className="text-[10px]">
                        asset #{a}
                      </Badge>
                    ))}
                  </div>
                </section>
              )}

              <EdgeList title={`入边（${related.in.length}）`} list={related.in} byId={byId} side="in" />
              <EdgeList title={`出边（${related.out.length}）`} list={related.out} byId={byId} side="out" />
            </div>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

// 边列表：详情抽屉里展示这个节点连到谁。
function EdgeList({
  title,
  list,
  byId,
  side,
}: {
  title: string;
  list: AttackEdge[];
  byId: Map<number, AttackNode>;
  side: "in" | "out";
}) {
  if (list.length === 0) return null;
  return (
    <section>
      <div className="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-muted-foreground">
        {title}
      </div>
      <div className="space-y-1">
        {list.slice(0, 20).map((e) => {
          const otherId = side === "in" ? e.src : e.dst;
          const other = byId.get(otherId);
          const ot = (other?.attack_type || "info") as AttackNodeType;
          return (
            <div
              key={`${e.src}-${e.dst}-${e.rel}`}
              className={
                "flex items-center gap-2 rounded border px-2 py-1.5 text-[11px] " +
                (e.on_path ? "border-[#e2373d]/40 bg-[#e2373d]/5" : "border-border bg-muted/20")
              }
            >
              <span className="size-1.5 shrink-0 rounded-full" style={{ background: TYPE_STYLE[ot]?.color }} />
              <span className="shrink-0 text-muted-foreground">{TYPE_STYLE[ot]?.label ?? ot}</span>
              <span className="min-w-0 flex-1 truncate text-foreground/80" title={other?.label}>
                {other?.label ?? `#${otherId}`}
              </span>
              <span className="shrink-0 text-muted-foreground">{e.rel}</span>
              <span className="shrink-0 tabular-nums text-muted-foreground">{e.weight.toFixed(2)}</span>
              {e.on_path && <span className="shrink-0 text-[#e2373d]">路径</span>}
            </div>
          );
        })}
        {list.length > 20 && (
          <div className="text-[10px] text-muted-foreground">…还有 {list.length - 20} 条</div>
        )}
      </div>
    </section>
  );
}

// ReplayBar 时间回放条。
//
// 拖到最左 = 只有最早那个节点；拖到最右 = 全部。中间按 created_at 切片，
// 能看出"侦察 → 发现 → 打穿"的推进节奏。
function ReplayBar({
  min,
  max,
  value,
  onChange,
  total,
}: {
  min: number;
  max: number;
  value: number | null;
  onChange: (v: number | null) => void;
  total: number;
}) {
  const cur = value ?? max;
  const span = Math.max(1, max - min);
  const pct = Math.round(((cur - min) / span) * 100);

  const fmt = (t: number) => {
    const d = new Date(t * 1000);
    return `${String(d.getMonth() + 1).padStart(2, "0")}-${String(d.getDate()).padStart(2, "0")} ${String(d.getHours()).padStart(2, "0")}:${String(d.getMinutes()).padStart(2, "0")}`;
  };

  return (
    <div className="flex w-[min(560px,80vw)] items-center gap-3 rounded-lg border border-border bg-card/95 px-3 py-2 text-[11px] backdrop-blur">
      <span className="shrink-0 text-muted-foreground">回放</span>
      <input
        type="range"
        min={min}
        max={max}
        value={cur}
        onChange={(e) => onChange(Number(e.target.value))}
        className="h-1 flex-1 cursor-pointer accent-[#e2373d]"
      />
      <span className="w-24 shrink-0 tabular-nums text-muted-foreground">{fmt(cur)}</span>
      <span className="shrink-0 tabular-nums text-foreground/70">
        {value === null ? "全部" : `${pct}%`}
      </span>
      <button
        type="button"
        className="shrink-0 rounded px-1.5 py-0.5 text-muted-foreground hover:bg-muted hover:text-foreground"
        onClick={() => onChange(null)}
        title="回到全部节点"
      >
        复位
      </button>
    </div>
  );
}

// AutoFit 在模拟收敛后自动适配视野。
//
// 为什么需要：模拟跑起来节点会散开，初始 fitView 是按"刚算出的位置"定的，
// 收敛后分布变了，视野就偏了 —— 用户得手动点一次「适配」。这里自动补上。
function AutoFit({ alphaRef }: { alphaRef: React.MutableRefObject<number> }) {
  const { fitView } = useReactFlow();
  const doneRef = React.useRef(false);
  const [tick, setTick] = React.useState(0);

  const doFit = React.useCallback(() => {
    if (doneRef.current) return;
    doneRef.current = true;
    // 稍等一帧让 DOM 位置落定，否则 fit 用的是旧包围盒
    requestAnimationFrame(() => {
      void fitView({ padding: 0.22, duration: 500, maxZoom: 0.9 });
    });
  }, [fitView]);

  // 轮询：alpha 收敛 → 适配
  React.useEffect(() => {
    const timer = setInterval(() => setTick((t) => t + 1), 400);
    return () => clearInterval(timer);
  }, []);

  React.useEffect(() => {
    if (doneRef.current) return;
    if (alphaRef.current < 0.05) doFit();
  }, [tick, alphaRef, doFit]);

  // 兜底：2.5 秒后无论 alpha 如何都适配一次。
  // 节点少时模拟几十毫秒就停，轮询可能错过那个瞬间 —— 有兜底就不会出现
  // "图偏在左上角、左边节点被切掉"这种看着像 bug 的状态。
  React.useEffect(() => {
    const t = setTimeout(doFit, 2500);
    return () => clearTimeout(t);
  }, [doFit]);

  return null;
}

// 把后端边转成 React Flow 边，按优先级选样式。
function toRFEdge(e: AttackEdge, typeOf?: (id: number) => AttackNodeType | undefined): RFEdge {
  const isPivot = e.rel === "PIVOTS_TO";
  // 最优路径优先于横向线：即便某条横向边也在路径上，也用橙色（它才是"打穿"的那条）
  const style = e.on_path ? EDGE_STYLE.rcePath : isPivot ? EDGE_STYLE.pivot : EDGE_STYLE.normal;

  // 普通线索按**源节点**的类型色走 —— 从服务连出去的线是服务那个色，
  // 从漏洞连出去的是漏洞的红。这样一眼能看出"这条线是谁指向谁的"，
  // 不用来回看两端节点。路径/横向仍用固定色，它们是全局语义，不跟着节点变。
  const srcTypeColor = typeOf && TYPE_STYLE[typeOf(e.src) || "info"]?.color;
  const color = e.on_path
    ? EDGE_STYLE.rcePath.stroke
    : isPivot
      ? EDGE_STYLE.pivot.stroke
      : (srcTypeColor ?? EDGE_STYLE.normal.stroke);

  const stroke = e.on_path || isPivot ? style.stroke : color;

  // 路径边用虚线 + CSS 动画做"流动"（粒子沿路径跑）
  const isPath = e.on_path;
  return {
    id: `${e.src}-${e.dst}-${e.rel}`,
    source: String(e.src),
    target: String(e.dst),
    animated: isPath,
    style: {
      stroke,
      strokeWidth: style.strokeWidth,
      // 路径边固定虚线间隔，交给 CSS 滚动 dashoffset 产生流动感
      strokeDasharray: isPath ? "8 5" : style.dash,
      // 普通线索不该抢主路径的注意力，但也不能看不见。
      // 原来 0.4 —— 叠上 #2d3542 和 0.5px 线宽，在纯黑底上基本是隐形的，
      // 用户看到一屏节点却读不出它们怎么连。现在 0.75：走向清楚，
      // 仍然明显弱于橙色主路径（1.0）和紫色横向（0.85）。
      opacity: isPath ? 1 : isPivot ? 0.85 : 0.75,
    },
    className: isPath ? "attack-edge-flow" : undefined,
    markerEnd: { type: MarkerType.ArrowClosed, color, width: 14, height: 14 },
    // 权重越高，线越不透明 —— 让"靠谱的路"比"猜的路"更显眼
    label: e.on_path ? undefined : undefined,
  };
}

// 图例：把六色节点 + 两种线型说清楚，否则图看不懂。
function Legend() {
  return (
    <div className="rounded-lg border border-border bg-card/95 px-3 py-2.5 text-[10px] backdrop-blur">
      <div className="mb-1.5 font-medium text-muted-foreground">节点</div>
      <div className="grid grid-cols-2 gap-x-3 gap-y-1">
        {COLUMN_ORDER.map((t) => (
          <div key={t} className="flex items-center gap-1.5">
            <span className="size-2 rounded-full" style={{ background: TYPE_STYLE[t].color }} />
            <span className="text-foreground/80">{TYPE_STYLE[t].label}</span>
          </div>
        ))}
      </div>
      <div className="mt-2.5 mb-1.5 font-medium text-muted-foreground">连线</div>
      <div className="space-y-1">
        <div className="flex items-center gap-1.5">
          <svg width="22" height="6">
            <line x1="0" y1="3" x2="22" y2="3" stroke={EDGE_STYLE.rcePath.stroke} strokeWidth="2.6" />
          </svg>
          <span className="text-foreground/80">RCE 最优路径</span>
        </div>
        <div className="flex items-center gap-1.5">
          <svg width="22" height="6">
            <line
              x1="0"
              y1="3"
              x2="22"
              y2="3"
              stroke={EDGE_STYLE.pivot.stroke}
              strokeWidth="2.2"
              strokeDasharray="5,3"
            />
          </svg>
          <span className="text-foreground/80">内网横向</span>
        </div>
        <div className="flex items-center gap-1.5">
          <svg width="22" height="6">
            <line x1="0" y1="3" x2="22" y2="3" stroke={EDGE_STYLE.normal.stroke} strokeWidth="1.2" />
          </svg>
          <span className="text-foreground/80">线索</span>
        </div>
      </div>
    </div>
  );
}


// ---- 动画（内联 style 标签，避免动全局 globals.css）----
//
// 入场：圆点从小到大淡入（错峰，看起来像"节点一个个浮现"）
// 呼吸：可收口节点持续轻微脉动（暗示"这里打穿了"）
// 流动：路径边用虚线偏移滚动，视觉上像粒子在跑
const ATTACK_GRAPH_CSS = `
@keyframes attackDotIn {
  from { scale: 0.2; opacity: 0; }
  to   { scale: 1;   opacity: 1; }
}
@keyframes attackDotPulse {
  0%, 100% { scale: 1;    opacity: 1; }
  50%      { scale: 1.12; opacity: 0.88; }
}
@keyframes attackEdgeFlow {
  from { stroke-dashoffset: 26; }
  to   { stroke-dashoffset: 0; }
}
.attack-dot-in {
  animation: attackDotIn 420ms cubic-bezier(0.34, 1.56, 0.64, 1) both;
}
.attack-dot-pulse {
  animation: attackDotPulse 2.4s ease-in-out infinite;
}
.attack-edge-flow path,
.attack-edge-flow {
  animation: attackEdgeFlow 1.1s linear infinite;
  filter: drop-shadow(0 0 4px rgba(249, 115, 22, 0.65));
}
`;

function AttackGraphStyles() {
  return <style dangerouslySetInnerHTML={{ __html: ATTACK_GRAPH_CSS }} />;
}
