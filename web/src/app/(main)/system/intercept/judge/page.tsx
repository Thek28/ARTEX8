"use client";

// 模型兜底审批的独立页面。
//
// 为什么单独一页：三档开关（关闭/观察/强制）是安全策略里最常调的东西，
// 藏在「拦截规则」页最下面得滚半天才找得到。这里给一级菜单入口，点进来
// 就是开关本身。
//
// 内容复用 intercept/page.tsx 里的 JudgeCard（同一份状态、同一套接口），
// 不做第二套实现 —— 避免两处逻辑漂移。

import { JudgeCard } from "@/app/(main)/system/intercept/page";

export default function JudgePage() {
  return (
    <div className="grid gap-4">
      <div>
        <h1 className="text-lg font-semibold">模型兜底审批</h1>
        <p className="mt-1 text-[13px] leading-relaxed text-muted-foreground">
          在「拦截范围」内、且没有任何拦截规则命中的命令，才交给模型做语义判断。
          三档：<span className="text-foreground">关闭</span>（不调用，零消耗）／
          <span className="text-foreground">观察</span>（调用并记录判定，但一律放行）／
          <span className="text-foreground">强制</span>（按判定执行：拦截或转人工）。
        </p>
      </div>
      <JudgeCard />
    </div>
  );
}
