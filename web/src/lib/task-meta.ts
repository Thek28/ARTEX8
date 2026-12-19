// 任务备注 / 每任务并发数：后端 TaskDTO 已带 remark、worker_count，但 lib/types.ts 的
// Task 还没声明这两个字段（本轮只允许加新方法/新文件，不改既有类型定义），所以在这里做
// 一个最小扩展 + 取值归一，让调用点不必到处写 as 断言。

import type { Task } from "@/lib/types";

export interface TaskMetaFields {
  /** 操作员备注：后端最多 2000 字，空串/缺省 = 没有备注。 */
  remark?: string;
  /** 0 = 跟随全局 workers；1-64 = 本任务单独并发数。 */
  worker_count?: number;
}

export type TaskWithMeta = Task & TaskMetaFields;

/** 备注字数上限，与后端 db.MaxTaskRemarkRunes 对齐。 */
export const TASK_REMARK_MAX = 2000;
/** 并发数上限，与后端 db.MaxTaskWorkerCount 对齐（0 = 跟随全局）。 */
export const TASK_WORKER_COUNT_MAX = 64;
/** 读不到全局 workers 时的兜底展示值（后端默认 3）。 */
export const DEFAULT_GLOBAL_WORKERS = 3;

function asTaskWithMeta(task: Task): TaskWithMeta {
  return task as TaskWithMeta;
}

// remarkLength 按码点计数，与后端 utf8.RuneCountInString 对齐（emoji 记 1 字）。
export function remarkLength(value: string): number {
  return Array.from(value).length;
}

// clampRemark 按码点截断；textarea 的 maxLength 按 UTF-16 计数，会把 emoji 算成 2 字。
export function clampRemark(value: string): string {
  if (remarkLength(value) <= TASK_REMARK_MAX) return value;
  return Array.from(value).slice(0, TASK_REMARK_MAX).join("");
}

/** 已保存的备注（去掉首尾空白；后端存的是 trim 后的值）。 */
export function taskRemark(task: Task): string {
  const remark = asTaskWithMeta(task).remark;
  return typeof remark === "string" ? remark.trim() : "";
}

/** 归一后的任务级并发数：0 表示跟随全局。 */
export function taskWorkerCount(task: Task): number {
  const count = asTaskWithMeta(task).worker_count;
  if (typeof count !== "number" || !Number.isFinite(count)) return 0;
  const n = Math.trunc(count);
  if (n <= 0) return 0;
  return Math.min(n, TASK_WORKER_COUNT_MAX);
}

/** 全局 workers 的展示值（settings.workers；缺省/非法时回退 3）。 */
export function globalWorkersValue(value?: number): number {
  if (typeof value !== "number" || !Number.isFinite(value) || value <= 0) return DEFAULT_GLOBAL_WORKERS;
  return Math.trunc(value);
}

/** 并发数的一行文案：0 → 跟随全局（N）；>0 → N 个 worker。 */
export function workerCountLabel(count: number, globalWorkers: number): string {
  if (count > 0) return `${count} 个 worker`;
  return `跟随全局（${globalWorkers}）`;
}
