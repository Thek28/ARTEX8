import {
  Activity,
  Bot,
  Brain,
  Bug,
  LayoutDashboard,
  LifeBuoy,
  type LucideIcon,
  MessageSquare,
  Radar,
  RadioTower,
  Settings2,
  ShieldAlert,
  Target,
  Terminal,
  FolderSync,
  Sparkles,
  SquareTerminal,
  Globe2,
  SwordIcon,
  Plug,
  ServerIcon,
  Wrench,
  FileText,
} from "lucide-react";

import { GunIcon } from "@/components/icons/gun-icon";

// color 是每个菜单项的主色，驱动：图标 hover 着色、选中态文字加粗提亮。
// 注意：选中态背景与左竖条由 globals.css 的 [data-active="true"] 规则统一走
// --primary（橙），不取 item.color —— 焦点色保持唯一，避免满屏彩色打架。
// 这里按「分组」给色：同组同色调，一屏扫下来能靠颜色区分区块。
//
// 亮色主题下这些霓虹色对比度不足，所以渲染时不直接写死 item.color，
// 而是写进 --navc 这个 CSS 变量，由 globals.css 按主题模式压深/提亮。

export type NavBadge = "new" | "soon";

export interface NavSubItem {
  id: string;
  title: string;
  url: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
}

interface NavItemBase {
  id: string;
  title: string;
  /** 该项专属色（hex）。侧栏图标 hover 与选中态文字都取这个值。 */
  color?: string;
  icon?: LucideIcon;
  badge?: NavBadge;
  disabled?: boolean;
  newTab?: boolean;
}

export interface NavMainLinkItem extends NavItemBase {
  url: string;
  subItems?: never;
}

export interface NavMainParentItem extends NavItemBase {
  subItems: NavSubItem[];
}

export type NavMainItem = NavMainLinkItem | NavMainParentItem;

export interface NavGroup {
  id: number;
  label?: string;
  items: NavMainItem[];
}

// ── 分组配色（同组同色）──
// 分组配色：保留每组的辨识度，但整体压到暗底友好的低饱和区，
// 与黑红主色（#e2373d）不打架。
const C = {
  op: "#e5484d", // 作战台 · 主色红
  foothold: "#3ddc97", // 立足点 · 苔绿
  recon: "#3fa9f5", // 资产情报 · 钢蓝
  arsenal: "#a97cf5", // 武器库 · 淡紫
  tunnel: "#2fd8cd", // 通道 · 青
  exec: "#f5ad3c", // 执行台 · 琥珀
  ai: "#f0648c", // 智能体 · 玫瑰
  guard: "#6cb2f5", // 安全策略 · 雾蓝
  sys: "#8d9196", // 系统 · 中性灰
};

export const sidebarItems: NavGroup[] = [
  // ── 按「工作流阶段」分组 ──
  //
  // 之前是 19 项平铺 + 4 个折叠组，找功能要来回扫（用户反馈「找功能找半天」）。
  // 现在按作战流程分 9 段，每组 2-5 项，靠分组标题 + 同色图标区分。
  // 全部展开不折叠 —— 折叠会让人「忘了里面有什么」，一屏扫全反而好找；
  // SidebarContent 本身 overflow-auto，放不下会滚动。

  // 作战台：开一局第一眼看的地方
  {
    id: 1,
    label: "作战台",
    items: [
      { id: "dashboard", title: "仪表盘", url: "/dashboard", icon: LayoutDashboard, color: C.op },
      { id: "tasks", title: "任务", url: "/function/tasks", icon: Target, color: C.op },
      { id: "chat", title: "对话", url: "/chat", icon: MessageSquare, color: C.op },
      { id: "intranet", title: "内网作战", url: "/intranet", icon: Radar, color: C.op },
      { id: "findings", title: "漏洞", url: "/function/findings", icon: Bug, color: C.op },
    ],
  },
  // 立足点：打进去之后的入口管理
  {
    id: 2,
    label: "立足点",
    items: [
      { id: "webshell", title: "Shell 管理", url: "/webshell", icon: SquareTerminal, color: C.foothold },
      { id: "c2", title: "C2 后门", url: "/c2", icon: RadioTower, color: C.foothold },
      { id: "traffic", title: "流量", url: "/function/traffic", icon: Activity, color: C.foothold },
    ],
  },
  // 资产情报：侦察阶段
  {
    id: 3,
    label: "资产情报",
    items: [
      { id: "sync", title: "资产同步", url: "/function/sync", icon: FolderSync, color: C.recon },
      { id: "assets", title: "资产", url: "/function/assets", icon: Globe2, color: C.recon },
      { id: "asset-intercept", title: "资产拦截", url: "/system/intercept/assets", icon: ShieldAlert, color: C.recon },
    ],
  },
  // 武器库：知识与工具
  {
    id: 4,
    label: "武器库",
    items: [
      { id: "kb", title: "知识库", url: "/system/kb", icon: GunIcon, color: C.arsenal },
      { id: "skills", title: "技能库", url: "/system/skills", icon: Sparkles, color: C.arsenal },
      { id: "tools", title: "工具库", url: "/system/tools", icon: Wrench, color: C.arsenal },
    ],
  },
  // 通道：网络基础设施
  {
    id: 5,
    label: "通道",
    items: [
      { id: "proxy-pool", title: "IP 代理池", url: "/proxy-pool", icon: Globe2, color: C.tunnel },
      { id: "vps", title: "VPS", url: "/vps", icon: ServerIcon, color: C.tunnel },
      { id: "mcp", title: "MCP", url: "/system/mcp", icon: Plug, color: C.tunnel },
    ],
  },
  // 执行台：手动操作
  {
    id: 6,
    label: "执行台",
    items: [
      { id: "commands", title: "命令台", url: "/function/commands", icon: Terminal, color: C.exec },
      { id: "llm-records", title: "LLM 记录", url: "/function/llm-records", icon: FileText, color: C.exec },
      { id: "workspace", title: "工作空间", url: "/function/workspace", icon: FolderSync, color: C.exec },
    ],
  },
  // 智能体：模型 / Agent / 破甲
  {
    id: 7,
    label: "智能体",
    items: [
      { id: "agents", title: "Agent", url: "/system/agents", icon: Bot, color: C.ai },
      { id: "llm", title: "API KEY 配置", url: "/system/llm", icon: Brain, color: C.ai },
      { id: "judge", title: "模型审批", url: "/system/intercept/judge", icon: ShieldAlert, color: C.ai },
      { id: "armor", title: "破甲", url: "/armor", icon: SwordIcon, color: C.ai },
    ],
  },
  // 安全策略
  {
    id: 8,
    label: "安全策略",
    items: [
      { id: "intercept", title: "拦截规则", url: "/system/intercept", icon: ShieldAlert, color: C.guard },
      { id: "notify", title: "通知推送", url: "/system/notify", icon: MessageSquare, color: C.guard },
    ],
  },
  // 系统：一周碰一次
  {
    id: 9,
    label: "系统",
    items: [
      { id: "logs", title: "日志", url: "/system/logs", icon: FileText, color: C.sys },
      { id: "approvals", title: "审批记录", url: "/system/intercept/approvals", icon: ShieldAlert, color: C.sys },
      { id: "cleanup", title: "垃圾清理", url: "/system/cleanup", icon: Settings2, color: C.sys },
      { id: "settings", title: "系统配置", url: "/system/settings", icon: Settings2, color: C.sys },
    ],
  },
  // 无 label：不渲染组标题，「上手说明」独立落在最底部
  {
    id: 10,
    items: [
      { id: "help", title: "上手说明", url: "/help", icon: LifeBuoy, color: C.sys },
    ],
  },
];
