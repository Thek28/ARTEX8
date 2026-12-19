"use client";

import * as React from "react";

import { Eye, LogOut } from "lucide-react";

import { Button } from "@/components/ui/button";
import { isGuest } from "@/lib/api";
import { auth } from "@/lib/auth";

/**
 * GuestReadOnlyBanner 是游客只读模式的常驻提示条。
 *
 * 为什么是独立的横幅而不是逐页改按钮：ARTEX 有 60+ 个页面，逐个禁用按钮必然漏，
 * 漏掉的那个按钮会让游客以为"点了没反应"。这里用一个吸底的条子把状态说清楚，
 * 真正的写操作拦截在 api.ts(http 层)和后端 requireAuth 两处做——三层一起，
 * 前端漏了有后端兜，后端漏了有前端拦。
 *
 * 只在 token.role === "guest" 时渲染，管理员看不到，零干扰。
 */
export function GuestReadOnlyBanner() {
  const [guest, setGuest] = React.useState(false);

  React.useEffect(() => {
    // token 在客户端 localStorage，只能挂载后再判断（静态导出无服务端上下文）。
    setGuest(isGuest());
  }, []);

  if (!guest) return null;

  return (
    <div className="pointer-events-none fixed inset-x-0 bottom-0 z-50 flex justify-center px-4 pb-4">
      <div className="pointer-events-auto flex items-center gap-3 rounded-full border border-amber-500/30 bg-amber-500/10 px-4 py-2 text-sm text-amber-200 shadow-lg backdrop-blur">
        <Eye className="size-4 shrink-0" />
        <span>游客只读模式 · 可浏览任务、资产与报告，所有写操作已禁用</span>
        <Button
          size="sm"
          variant="ghost"
          className="h-7 gap-1 px-2 text-amber-200 hover:bg-amber-500/20 hover:text-amber-100"
          onClick={() => {
            auth.clearToken();
            window.location.href = "/login";
          }}
        >
          <LogOut className="size-3.5" />
          退出
        </Button>
      </div>
    </div>
  );
}
