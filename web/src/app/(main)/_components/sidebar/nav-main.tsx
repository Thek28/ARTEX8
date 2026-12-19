"use client";

import * as React from "react";
import Link from "next/link";
import { usePathname } from "next/navigation";

import { ChevronRight, MailIcon, PlusCircleIcon } from "lucide-react";
import { api, type SidebarStatus } from "@/lib/api";

import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuSub,
  SidebarMenuSubButton,
  SidebarMenuSubItem,
  useSidebar,
} from "@/components/ui/sidebar";
import { cn } from "@/lib/utils";
import type {
  NavBadge,
  NavGroup,
  NavMainItem,
  NavMainLinkItem,
  NavMainParentItem,
} from "@/navigation/sidebar/sidebar-items";

interface NavMainProps {
  readonly items: readonly NavGroup[];
}
interface NavItemProps {
  readonly item: NavMainItem;
  readonly isItemActive: (item: NavMainItem) => boolean;
  readonly isSubItemActive: (url: string) => boolean;
  readonly isSubmenuOpen: (item: NavMainParentItem) => boolean;
  readonly status?: SidebarStatus | null;
}

interface NavLinkItemProps {
  readonly item: NavMainLinkItem;
  readonly isActive: boolean;
  readonly showIconFallback: boolean;
  readonly status?: SidebarStatus | null;
}

interface NavLinkIconProps {
  readonly item: NavMainLinkItem;
  readonly showFallback: boolean;
  readonly active?: boolean;
}

interface NavDropdownItemProps {
  readonly item: NavMainParentItem;
  readonly isActive: boolean;
  readonly isSubItemActive: (url: string) => boolean;
}

interface NavCollapsibleItemProps {
  readonly item: NavMainParentItem;
  readonly isActive: boolean;
  readonly defaultOpen: boolean;
  readonly isSubItemActive: (url: string) => boolean;
}

function CollapsedIconFallback({ title }: { title: string }) {
  return (
    <span className="flex size-4 shrink-0 items-center justify-center rounded-xs font-medium text-[10px] outline">
      {title.slice(0, 1)}
    </span>
  );
}

function hasSubItems(item: NavMainItem): item is NavMainParentItem {
  return Boolean(item.subItems?.length);
}

export function NavMain({ items }: NavMainProps) {
  const status = useSidebarStatus();
  const rawPath = usePathname();
  // 路由段含中文，pathname 可能是百分号编码，解码后再与导航 url 比较，保证高亮命中。
  // Next 静态导出的 pathname 带尾斜杠（/dashboard/），sidebar-items 里的 url 不带，
  // 严格相等永远不命中——这就是选中态色条/图标发光一直出不来的原因。统一剥除再比。
  const path = (() => {
    let p: string;
    try {
      p = decodeURIComponent(rawPath);
    } catch {
      p = rawPath;
    }
    return p !== "/" ? p.replace(/\/+$/, "") : p;
  })();
  const stripTrail = (u: string) => u.replace(/\/+$/, "");

  const isItemActive = (item: NavMainItem) => {
    if (hasSubItems(item)) {
      return item.subItems.some((sub) => path.startsWith(stripTrail(sub.url)));
    }

    // 详情页（/function/tasks/detail、/intranet/xxx 这类）也要让父项保持
    // 高亮，所以用前缀匹配而不是严格相等。加 "/" 是为了避免
    // /function/tasks-archive 这种同前缀不同路径被误判成 tasks。
    const base = stripTrail(item.url);
    if (base === "/") return path === "/";
    return path === base || path.startsWith(base + "/");
  };

  const isSubItemActive = (url: string) => {
    return path === stripTrail(url);
  };

  const isSubmenuOpen = (item: NavMainParentItem) => {
    return item.subItems.some((sub) => path.startsWith(stripTrail(sub.url)));
  };

  return (
    <>
      {items.map((group) => (
        <SidebarGroup key={group.id} className="py-0 first:pt-1">
          {group.label && (
            // 分组标题：主色小圆点 + 短横线，纯黑底上能一眼看出分段边界。
            // 之前是 opacity-60 的纯灰小字，暗到几乎看不见，等于白分组。
            <SidebarGroupLabel className="mt-1 h-3.5 shrink-0 gap-2 text-[10px] font-semibold tracking-[0.14em] group-data-[collapsible=icon]:pointer-events-none group-data-[collapsible=icon]:mt-0">
              <span className="shrink-0">{group.label}</span>
            </SidebarGroupLabel>
          )}
          <SidebarGroupContent>
            <SidebarMenu>
              {group.items.map((item) => (
                <NavItem
                  key={item.id}
                  item={item}
                  isItemActive={isItemActive}
                  isSubItemActive={isSubItemActive}
                  isSubmenuOpen={isSubmenuOpen}
                  status={status}
                />
              ))}
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
      ))}
    </>
  );
}

function NavItem({ item, isItemActive, isSubItemActive, isSubmenuOpen, status }: NavItemProps) {
  const { state, isMobile } = useSidebar();
  const isCollapsedDesktop = state === "collapsed" && !isMobile;

  if (!hasSubItems(item)) {
    return <NavLinkItem item={item} isActive={isItemActive(item)} showIconFallback={isCollapsedDesktop} status={status} />;
  }

  if (isCollapsedDesktop) {
    return <NavDropdownItem item={item} isActive={isItemActive(item)} isSubItemActive={isSubItemActive} />;
  }

  return (
    <NavCollapsibleItem
      item={item}
      isActive={isItemActive(item)}
      defaultOpen={isSubmenuOpen(item)}
      isSubItemActive={isSubItemActive}
    />
  );
}

// InterceptPendingBadge polls /api/intercept/pending every 5 s and shows a red
// count badge when there are unresolved approval requests.
function InterceptPendingBadge() {
  const [count, setCount] = React.useState(0);
  React.useEffect(() => {
    let live = true;
    async function poll() {
      try {
        const list = await api.interceptPending();
        if (live) setCount(list.length);
      } catch { /* ignore */ }
    }
    poll();
    const t = setInterval(poll, 5000);
    return () => { live = false; clearInterval(t); };
  }, []);
  if (count === 0) return null;
  return (
    <SidebarMenuBadge className="flex h-4.5 min-w-[18px] items-center justify-center rounded-full bg-amber-500 px-1 text-[10px] font-semibold leading-none text-white shadow-sm ring-1 ring-amber-400/40">
      {count > 99 ? "99+" : count}
    </SidebarMenuBadge>
  );
}

// useSidebarStatus 轮询聚合状态，8 秒一次。
//
// 为什么单独一个接口而不是分别拉 tasks/c2/proxy-pool：
//   · 侧栏每页都渲染，开销要小
//   · /api/tasks 返回全量任务（含 goal 等大字段），只为算"几个在跑"太浪费
//   · 一次往返 vs 三次并发
function useSidebarStatus(): SidebarStatus | null {
  const [st, setSt] = React.useState<SidebarStatus | null>(null);
  React.useEffect(() => {
    let live = true;
    async function poll() {
      try {
        const r = await api.sidebarStatus();
        if (live) setSt(r);
      } catch {
        /* 侧栏徽章失败不该影响页面 */
      }
    }
    void poll();
    const t = setInterval(poll, 8000);
    return () => {
      live = false;
      clearInterval(t);
    };
  }, []);
  return st;
}

// SidebarStatusBadge 按 item.id 显示对应的状态提示。
// 只对"有实时含义"的项显示，其余返回 null —— 满屏数字反而没信息量。
function SidebarStatusBadge({ id, st }: { id: string; st: SidebarStatus | null }) {
  if (!st) return null;

  if (id === "tasks" && st.tasks_running > 0) {
    return (
      <SidebarMenuBadge className="flex h-4.5 min-w-[18px] items-center justify-center rounded-full bg-blue-500/90 px-1 text-[10px] font-semibold leading-none text-white">
        {st.tasks_running > 99 ? "99+" : st.tasks_running}
      </SidebarMenuBadge>
    );
  }

  if (id === "c2" && st.c2_sessions > 0) {
    return (
      <SidebarMenuBadge className="flex h-4.5 min-w-[18px] items-center justify-center gap-1 rounded-full bg-emerald-500/90 px-1.5 text-[10px] font-semibold leading-none text-white">
        {st.c2_sessions}
      </SidebarMenuBadge>
    );
  }

  // 代理池：启用显示绿点，启用了但不健康（mihomo 挂了）显示琥珀点
  if (id === "proxy-pool" && st.pool_enabled) {
    return (
      <span
        title={st.pool_healthy ? "代理池运行中" : "代理池已启用但 mihomo 未运行"}
        className={cn(
          "ml-auto size-2 shrink-0 rounded-full",
          st.pool_healthy ? "bg-emerald-500" : "bg-amber-500 animate-pulse",
        )}
      />
    );
  }

  return null;
}

function NavLinkItem({ item, isActive, showIconFallback, status }: NavLinkItemProps) {
  return (
    <SidebarMenuItem>
      {/* h-6（24px）：默认 h-8（32px）一屏只装得下 24 项，32 项要滚 300+px。
          实测侧栏内容区 935px（笔记本/非全屏），32×24 + 9×(14+4) = 930，
          32 项全进第一屏不用滚。分组标题同步压到 h-3.5。
          试过用 @container 按容器高度分 24/26 两档，容器查询生效（label 变了）
          但菜单项的 height 被 flex stretch 压住改不动，所以统一取 24px。 */}
      <SidebarMenuButton asChild aria-disabled={item.disabled} tooltip={item.title} isActive={isActive} className="h-6 py-0">
        <Link
          prefetch={false}
          href={item.url}
          target={item.newTab ? "_blank" : undefined}
          rel={item.newTab ? "noreferrer" : undefined}
          // 选中态：整块圆角底 —— 对齐参考仓库的 .sidebar-link.active = rgba(204,120,92,.22)。
          // 原来还叠了一条 inset 3px 左竖线，参考里没有，去掉。
          style={
            isActive && item.color
              ? ({
                  backgroundColor: "color-mix(in oklab, var(--primary) 10%, transparent)",
                  "--navc": "var(--primary)",
                } as React.CSSProperties)
              : item.color
                ? ({ "--navc": item.color } as React.CSSProperties)
                : undefined
          }
        >
          <NavLinkIcon item={item} showFallback={showIconFallback} active={isActive} />
          <span className={item.color ? (isActive ? "nav-active-txt" : "nav-idle-txt") : undefined}>
            {item.title}
          </span>
        </Link>
      </SidebarMenuButton>
      {item.id === "approvals" ? (
        <InterceptPendingBadge />
      ) : (
        <>
          <SidebarStatusBadge id={item.id} st={status ?? null} />
          <NavItemBadge badge={item.badge} />
        </>
      )}
    </SidebarMenuItem>
  );
}

function NavLinkIcon({ item, showFallback, active }: NavLinkIconProps) {
  const Icon = item.icon;

  if (Icon) {
    // 有 color 的项：默认继承前景灰，hover 微显色，选中全彩。
    // 选中态的颜色不直接写死 item.color：亮色主题下霓虹色（如 #5db8a6）
    // 在白底上对比度只有 ~2:1 完全看不清，所以引用 --navc 变量，
    // 由 globals.css 按主题模式分别压深（亮）或提亮（暗）。
    if (item.color) {
      return (
        <Icon
          className={
            "transition-colors nav-idle-ico group-hover/menu-button:text-[var(--navc)]" +
            (active ? " nav-active-ico" : "")
          }
          style={{ "--navc": item.color } as React.CSSProperties}
        />
      );
    }
    return <Icon />;
  }

  if (showFallback) {
    return <CollapsedIconFallback title={item.title} />;
  }

  return null;
}

function NavDropdownItem({ item, isActive, isSubItemActive }: NavDropdownItemProps) {
  const Icon = item.icon;

  return (
    <SidebarMenuItem>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <SidebarMenuButton tooltip={item.title} isActive={isActive} disabled={item.disabled}>
            {Icon ? <Icon /> : <CollapsedIconFallback title={item.title} />}
            <span>{item.title}</span>
          </SidebarMenuButton>
        </DropdownMenuTrigger>

        <DropdownMenuContent side="right" align="start" sideOffset={12} className="w-48">
          <DropdownMenuGroup>
            {item.subItems.map((subItem) => {
              const SubIcon = subItem.icon;

              return (
                <DropdownMenuItem key={subItem.id} asChild disabled={subItem.disabled}>
                  <Link
                    prefetch={false}
                    href={subItem.url}
                    target={subItem.newTab ? "_blank" : undefined}
                    rel={subItem.newTab ? "noreferrer" : undefined}
                    aria-current={isSubItemActive(subItem.url) ? "page" : undefined}
                    className="flex items-center gap-2"
                  >
                    {SubIcon && <SubIcon />}
                    <span>{subItem.title}</span>
                  </Link>
                </DropdownMenuItem>
              );
            })}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </SidebarMenuItem>
  );
}

function NavCollapsibleItem({ item, isActive, defaultOpen, isSubItemActive }: NavCollapsibleItemProps) {
  const Icon = item.icon;

  return (
    <Collapsible asChild defaultOpen={defaultOpen} className="group/collapsible">
      <SidebarMenuItem>
        <CollapsibleTrigger asChild>
          <SidebarMenuButton tooltip={item.title} isActive={isActive} disabled={item.disabled}>
            {Icon && <Icon />}
            <span>{item.title}</span>
            <ChevronRight className="ml-auto transition-transform duration-200 group-data-[state=open]/collapsible:rotate-90" />
          </SidebarMenuButton>
        </CollapsibleTrigger>
        <NavItemBadge badge={item.badge} />

        <CollapsibleContent>
          <SidebarMenuSub>
            {item.subItems.map((subItem) => {
              const SubIcon = subItem.icon;

              return (
                <SidebarMenuSubItem key={subItem.id}>
                  <SidebarMenuSubButton
                    asChild
                    aria-disabled={subItem.disabled}
                    isActive={isSubItemActive(subItem.url)}
                  >
                    <Link
                      prefetch={false}
                      href={subItem.url}
                      target={subItem.newTab ? "_blank" : undefined}
                      rel={subItem.newTab ? "noreferrer" : undefined}
                    >
                      {SubIcon && <SubIcon />}
                      <span>{subItem.title}</span>
                    </Link>
                  </SidebarMenuSubButton>
                </SidebarMenuSubItem>
              );
            })}
          </SidebarMenuSub>
        </CollapsibleContent>
      </SidebarMenuItem>
    </Collapsible>
  );
}

function NavItemBadge({ badge }: { badge?: NavBadge }) {
  if (!badge) {
    return null;
  }

  return (
    <SidebarMenuBadge
      className={cn(
        "rounded-sm border capitalize",
        badge === "new" &&
          "border-green-600 text-green-600 peer-hover/menu-button:text-green-600 peer-data-active/menu-button:text-green-600",
        badge === "soon" && "border-muted-foreground text-muted-foreground",
      )}
    >
      {badge}
    </SidebarMenuBadge>
  );
}
