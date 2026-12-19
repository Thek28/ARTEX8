"use client";

import * as React from "react";

import { useRouter } from "next/navigation";

import { auth } from "@/lib/auth";

/**
 * 根路径跳板。
 *
 * 之前没有 app/page.tsx：静态导出下 "/" 落在一个没有页面的路由上，
 * 浏览器打开就是 Next 的 __next_error__ 空白页（本地、客户机、伪装门控
 * 输入口令后的跳转目标都是 "/"，所以每个新部署都会先撞一次）。
 * 这里补一个纯客户端跳板：有 token 去任务列表，没有去登录页。
 */
export default function RootPage() {
  const router = useRouter();

  React.useEffect(() => {
    if (auth.getToken()) {
      router.replace("/function/tasks");
    } else {
      router.replace("/login");
    }
  }, [router]);

  return (
    <div className="flex min-h-dvh items-center justify-center text-sm text-muted-foreground">
      正在进入…
    </div>
  );
}
