"use client";

// VPS 管理独立页。
//
// 为什么单独一页：VPS 是「跳板 / 监听宿主」，跑内网任务时要经常上去看它通不通、
// 换跳板、起监听。原来它只是「系统配置」页里的一个卡片，得先点系统配置再往下滚
// 才能找到 —— 而配置页本身还有一堆别的卡片挤在上下。
//
// 内容复用 settings/_components/vps-card.tsx 里的 VPSCard（同一份状态、同一套接口），
// 不做第二套实现，避免两处漂移。

import { VPSCard } from "@/app/(main)/system/settings/_components/vps-card";

export default function VPSPage() {
  return (
    <div className="grid gap-4">
      <div>
        <h1 className="text-lg font-semibold">VPS 管理</h1>
        <p className="mt-1 text-[13px] leading-relaxed text-muted-foreground">
          登记红队 VPS（跳板 / 监听宿主）。agent 可以通过它起 frps 打通内网、接收反弹
          shell、或者把 VPS 当代理出口 —— 比在目标机上硬开端口稳，也不暴露平台自身 IP。
          私钥由平台托管，agent 拿不到也用不着。
        </p>
      </div>
      <VPSCard />
    </div>
  );
}
