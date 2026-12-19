"use client";

import * as React from "react";

import { CheckCircle2Icon, CopyIcon, Loader2Icon, MinusCircleIcon } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { Credential } from "@/lib/types";
import { toast } from "sonner";

import { fmtTime } from "./format";

// 凭据台账：密钥显示明文（人工通道要直接拿去用，打码反而多一步）。
export function CredsTab({ credentials, loading }: { credentials: Credential[]; loading: boolean }) {
  // copySecret 复制凭据，带兜底。
  //
  // navigator.clipboard 只在安全上下文（https / localhost）可用，而 ARTEX
  // 常跑在内网 http 上，那里它是 undefined —— 不兜底的话按钮点了没反应。
  async function copySecret(text: string) {
    if (!text) return;
    let ok = false;
    try {
      if (navigator.clipboard?.writeText) {
        await navigator.clipboard.writeText(text);
        ok = true;
      }
    } catch {
      /* 走回退 */
    }
    if (!ok) {
      try {
        const ta = document.createElement("textarea");
        ta.value = text;
        ta.style.position = "fixed";
        ta.style.opacity = "0";
        document.body.appendChild(ta);
        ta.select();
        ok = document.execCommand("copy");
        ta.remove();
      } catch {
        ok = false;
      }
    }
    if (ok) toast.success("已复制密钥");
    else toast.error("复制失败，请手动选中复制");
  }

  const [taskFilter, setTaskFilter] = React.useState("");

  // 后端 task_id 是 JSON number(0 = 未关联),不是字符串。
  const hasTaskField = credentials.some((c) => typeof c.task_id === "number" && c.task_id > 0);
  const q = taskFilter.trim();
  const visible = q ? credentials.filter((c) => String(c.task_id ?? "").includes(q)) : credentials;

  return (
    <>
      {hasTaskField && (
        <div className="flex items-center gap-2 px-1 pb-2">
          <Input
            placeholder="按任务 ID 过滤..."
            className="h-8 w-56"
            value={taskFilter}
            onChange={(e) => setTaskFilter(e.target.value)}
          />
          {q && (
            <span className="text-xs text-muted-foreground tabular-nums">
              {visible.length} / {credentials.length}
            </span>
          )}
        </div>
      )}
      <Card className="flex min-h-0 flex-1 flex-col overflow-hidden py-0">
        <div className="min-h-0 flex-1 overflow-auto">
          <Table>
            <TableHeader className="sticky top-0 z-10 bg-card">
              <TableRow>
                <TableHead className="w-[70px]">ID</TableHead>
                <TableHead className="w-[110px]">类型</TableHead>
                <TableHead>用户名</TableHead>
                <TableHead className="w-[80px]">域</TableHead>
                <TableHead className="w-[40%]">密钥</TableHead>
                <TableHead className="w-[160px]">来源</TableHead>
                <TableHead className="w-[80px]">已验证</TableHead>
                <TableHead className="w-[140px]">时间</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {loading && visible.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={8} className="py-12 text-center">
                    <Loader2Icon className="mx-auto h-5 w-5 animate-spin text-muted-foreground" />
                  </TableCell>
                </TableRow>
              ) : visible.length === 0 ? (
                <TableRow>
                  <TableCell colSpan={8} className="py-12 text-center text-sm text-muted-foreground">
                    {q ? "该任务下暂无凭据" : "暂无凭据"}
                  </TableCell>
                </TableRow>
              ) : (
                visible.map((c) => (
                  <TableRow key={c.id}>
                    <TableCell className="font-mono text-xs text-muted-foreground">#{c.id}</TableCell>
                    <TableCell>
                      <Badge variant="secondary" className="font-mono text-xs">
                        {c.cred_type || "-"}
                      </Badge>
                    </TableCell>
                    <TableCell className="max-w-0">
                      <span className="block truncate font-mono text-xs" title={c.username}>
                        {c.username || "—"}
                      </span>
                    </TableCell>
                    <TableCell className="max-w-0">
                      <span className="block truncate font-mono text-xs" title={c.domain}>
                        {c.domain || "—"}
                      </span>
                    </TableCell>
                    {/* max-w-0 是这个单元格能截断的前提：td 不设它就会按内容撑开，
                        flex 子项拿到全部内容宽度，truncate 就形同虚设 ——
                        JWT 那一列会把整行拉爆，旁边的用户名/域反被挤扁。
                        实测踩过：去掉 max-w-0 后 token 直接横着铺到屏幕外。 */}
                    <TableCell className="max-w-0">
                      {c.secret_error ? (
                        <span
                          className="block truncate text-xs text-destructive"
                          title={`${c.secret_error}——该条不可用，可删除后重新登记`}
                        >
                          密钥不符，不可读
                        </span>
                      ) : (
                        // 单行截断：折行显示全文会让行高翻倍、整张表歪掉，
                        // 实际核对靠的是「复制按钮」和 hover title，不是肉眼读 JWT。
                        <div className="flex w-full min-w-0 items-center gap-1">
                          <code
                            className="min-w-0 flex-1 truncate font-mono text-xs"
                            title={c.secret || c.secret_masked || ""}
                          >
                            {c.secret || c.secret_masked || "—"}
                          </code>
                          {(c.secret || c.secret_masked) && (
                            <Button
                              size="icon"
                              variant="ghost"
                              className="size-6 shrink-0"
                              title="复制密钥"
                              aria-label="复制密钥"
                              onClick={() => void copySecret(c.secret || c.secret_masked || "")}
                            >
                              <CopyIcon className="size-3.5" />
                            </Button>
                          )}
                        </div>
                      )}
                    </TableCell>
                    <TableCell className="max-w-0">
                      <span className="block truncate text-xs text-muted-foreground" title={c.source}>
                        {c.source || "—"}
                      </span>
                    </TableCell>
                    <TableCell>
                      {c.verified ? (
                        <CheckCircle2Icon className="size-4 text-emerald-500" aria-label="已验证" />
                      ) : (
                        <MinusCircleIcon className="size-4 text-muted-foreground" aria-label="未验证" />
                      )}
                    </TableCell>
                    <TableCell className="text-xs text-muted-foreground tabular-nums">
                      {fmtTime(c.created_at)}
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        </div>
      </Card>
    </>
  );
}
