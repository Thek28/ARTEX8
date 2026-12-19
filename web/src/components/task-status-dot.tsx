import type { TaskStatus } from "@/lib/types";
import { cn } from "@/lib/utils";

/**
 * 任务状态的配色。
 *
 * 只用一个 6px 的小圆点承载，不占列宽 —— 任务表格已经有 12 列，
 * 再加一个「状态」列会把名称和目标挤扁。
 *
 * 颜色语义跟侧栏、会话列表保持一致：
 *   蓝 = 正在动  绿 = 正常结束  琥珀 = 人为中止  红 = 出错  灰 = 还没开始
 */
export const TASK_STATUS_META: Record<TaskStatus, { label: string; color: string; pulse?: boolean }> = {
  created: { label: "待启动", color: "#8d9196" },
  queued: { label: "排队中", color: "#9aa0a6" },
  running: { label: "执行中", color: "#e5484d", pulse: true },
  paused: { label: "已暂停", color: "#f5ad3c" },
  done: { label: "已完成", color: "#3ddc97" },
  failed: { label: "失败", color: "#f04a44" },
  timeout: { label: "超时", color: "#e2373d" },
};

export function TaskStatusDot({ status, className }: { status: TaskStatus; className?: string }) {
  const meta = TASK_STATUS_META[status] ?? TASK_STATUS_META.created;
  return (
    <span
      role="img"
      aria-label={meta.label}
      title={meta.label}
      className={cn("inline-block size-1.5 shrink-0 rounded-full", meta.pulse && "animate-pulse", className)}
      style={{ backgroundColor: meta.color }}
    />
  );
}
