"use client";

import { type ReactNode, useEffect, useState } from "react";

import { usePathname } from "next/navigation";

import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { useCurrentUser } from "@/hooks/use-current-user";
import { api } from "@/lib/api";
import { cn } from "@/lib/utils";

import { EgressIpNavbar, EgressIpProvider } from "./egress-ip-banner";
import { AccountSwitcher } from "./sidebar/account-switcher";
import { LayoutControls } from "./sidebar/layout-controls";
import { SearchDialog } from "./sidebar/search-dialog";
import { ThemeSwitcher } from "./sidebar/theme-switcher";

// 任务详情页保持原样：它自带头部/Tabs 与内边距，这里不再叠加全局头部和 padding。
function isFullBleed(pathname: string) {
  const p = (() => {
    try {
      return decodeURIComponent(pathname);
    } catch {
      return pathname;
    }
  })();
  // 静态导出开了 trailingSlash，列表页自身的 pathname 是 "/function/tasks/"，
  // 先去掉尾斜杠再判前缀，否则列表页会被误判成详情页而丢掉全局头部。
  const normalized = p.replace(/\/+$/, "");
  return normalized.startsWith("/function/tasks/");
}

export function MainContent({ children }: { children: ReactNode }) {
  // 出口 IP 的开关状态与探测结果都在这里共享：设置页改开关后顶栏立即跟随。
  return (
    <EgressIpProvider>
      <MainContentInner>{children}</MainContentInner>
    </EgressIpProvider>
  );
}

function MainContentInner({ children }: { children: ReactNode }) {
  const currentUser = useCurrentUser();
  const pathname = usePathname();
  const [version, setVersion] = useState("");

  useEffect(() => {
    api
      .health()
      .then((h) => setVersion((h.version ?? "").replace(/^v(?=\d)/, "")))
      .catch(() => setVersion(""));
  }, []);

  if (isFullBleed(pathname)) {
    return <>{children}</>;
  }

  return (
    <>
      <header
        className={cn(
          "flex shrink-0 flex-col border-b transition-[width,height] ease-linear md:h-12 md:flex-row md:items-center md:gap-2",
          "[html[data-navbar-style=sticky]_&]:sticky [html[data-navbar-style=sticky]_&]:top-0 [html[data-navbar-style=sticky]_&]:z-50 [html[data-navbar-style=sticky]_&]:overflow-hidden [html[data-navbar-style=sticky]_&]:rounded-t-[inherit] [html[data-navbar-style=sticky]_&]:bg-background/50 [html[data-navbar-style=sticky]_&]:backdrop-blur-md",
        )}
      >
        <div className="relative flex h-12 w-full min-w-0 items-center gap-3 px-4 lg:gap-4 lg:px-6">
          <div className="flex shrink-0 items-center gap-1 lg:gap-2">
            <SidebarTrigger className="-ml-1" />
            <Separator
              orientation="vertical"
              className="mx-2 data-[orientation=vertical]:h-4 data-[orientation=vertical]:self-center"
            />
            <SearchDialog />
          </div>
          {/* 出口 IP：相对整行绝对居中。
              原来用 flex-1 居中，中心点会受左右两块内容宽度影响，
              和任务页内容区的资源条对不上同一条线。 */}
          <div className="pointer-events-none absolute left-1/2 hidden -translate-x-1/2 md:block">
            <div className="pointer-events-auto">
              <EgressIpNavbar />
            </div>
          </div>
          <div className="ml-auto flex shrink-0 items-center gap-2">
            <a
              href="https://t.me/alaowei"
              target="_blank"
              rel="noreferrer noopener"
              title="联系作者（Telegram）"
              className="hidden shrink-0 text-xs font-medium text-muted-foreground/80 transition-colors hover:text-primary sm:inline"
            >
              TG@alaowei
            </a>
            {version && (
              <span className="font-medium text-muted-foreground text-xs tabular-nums">版本 · {version}</span>
            )}
            <LayoutControls />
            <ThemeSwitcher />
            <AccountSwitcher users={[currentUser]} />
          </div>
        </div>
        {/* 移动端出口 IP 独占第二行，避免与版本、设置按钮重叠 */}
        <div className="flex min-w-0 max-w-full justify-center overflow-hidden px-3 pb-2 md:hidden [&:empty]:hidden">
          <EgressIpNavbar />
        </div>
      </header>
      <div className="relative z-10 flex min-h-0 min-w-0 flex-1 flex-col overflow-x-hidden p-4 has-data-[content-padding=false]:p-0 md:p-6 md:has-data-[content-padding=false]:p-0">
        {children}
      </div>
    </>
  );
}
