"use client";

import * as React from "react";

import { ArrowUpIcon, BotIcon, BrainIcon, ChevronDownIcon, CircleCheckIcon, CircleSlashIcon, CircleXIcon, ClockIcon, HistoryIcon, Loader2Icon, PaperclipIcon, PauseIcon, PlusIcon, RadioIcon, RotateCwIcon, ShieldAlertIcon, SparklesIcon, SquareIcon, Trash2Icon, UserIcon, WifiOffIcon, XIcon, ZapOffIcon, CornerUpLeftIcon } from "lucide-react";
import { useRouter } from "next/navigation";
import { toast } from "sonner";

import { ApprovalExecutionFocus, useApprovalFocus, useApprovalHistory } from "@/components/approval-execution-focus";
import { MentionTextarea } from "@/components/mention-textarea";
import { SideQuestionButton, SideQuestionWorkspace } from "@/components/side-question-workspace";
import { TodoPopover } from "@/components/todo-popover";
import { Transcript } from "@/components/transcript";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { InputGroup, InputGroupAddon, InputGroupButton } from "@/components/ui/input-group";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Spinner } from "@/components/ui/spinner";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { useSideQuestions } from "@/hooks/use-side-questions";
import { api, sseUrl } from "@/lib/api";
import { shouldSubmitOnKey, useChatSendMode } from "@/lib/chat-send-mode";
import { MOCK } from "@/lib/mock/enabled";
import { isBtwCommand } from "@/lib/side-questions";
import { taskAssetSourceLabel, taskAssetTypeColor, taskAssetTypeLabel } from "@/lib/task-assets";
import type {
  Activity,
  ChatAttachment,
  IntentAsset,
  InterceptApprovalRow,
  Session,
  SessionStatus,
  SessionTokenUsage,
  TaskExpertRun,
  TaskLLMResolution,
  TaskLLMResolutions,
  TaskNode,
  TokenTotal,
  LLMProfile,
} from "@/lib/types";
import { cn } from "@/lib/utils";

// resolutionLabel names the LLM a session runs on. The badge shows this alone and
// keeps the model id in its tooltip. Env-backed configs can arrive without a name,
// so fall back to the model id rather than rendering an empty badge.
function resolutionLabel(r: TaskLLMResolution): string {
  return r.name || r.model || "未命名配置";
}

// 会话头部模型徽章：显示当前生效的 LLM 配置，点开可切换。
//
// 切换写入的是 tasks.agent_llm_overrides[agentKey]，作用域 = 本任务的这个 agent。
// 不动任务配置链、也不改 agent 的全局绑定 —— 任务 A 把 planner 换成强模型，
// 任务 B 的 planner 仍按它自己的链走。
//
// 这也解释了一个常见困惑：右上角切「全局激活配置」后这里不变，是因为本任务
// 有自己的配置链 / 覆盖。tooltip 里标明来源，避免用户误以为是没生效。
const SESSION_MODEL_AGENT_KEY: Record<string, string> = {
  planner: "planner",
  mainagent: "mainagent",
  worker: "worker",
};

const RESOLUTION_SOURCE_TEXT: Record<string, string> = {
  task_agent_override: "本任务覆盖",
  agent_binding: "Agent 绑定",
  task_chain: "任务配置链",
  global_profile: "全局默认",
  environment: "环境变量",
  global: "全局默认",
};

function SessionModelBadge({
  taskId,
  role,
  resolution,
  profiles,
  onChanged,
}: {
  taskId: string;
  role: string;
  resolution: TaskLLMResolution;
  profiles: LLMProfile[];
  onChanged: () => Promise<void>;
}) {
  const [busy, setBusy] = React.useState(false);
  const agentKey = SESSION_MODEL_AGENT_KEY[role];
  const label = resolution.available ? resolutionLabel(resolution) : "模型不可用";
  const source = RESOLUTION_SOURCE_TEXT[resolution.source] ?? resolution.source;

  const apply = React.useCallback(
    async (profileID: number) => {
      if (!agentKey || busy) return;
      setBusy(true);
      try {
        await api.updateTaskLLMProfiles(taskId, undefined, undefined, { [agentKey]: profileID });
        await onChanged();
        toast.success(profileID > 0 ? "已切换本任务的模型" : "已恢复跟随任务配置");
      } catch (error) {
        toast.error("切换失败：" + (error as Error).message);
      } finally {
        setBusy(false);
      }
    },
    [agentKey, busy, onChanged, taskId],
  );

  const chip = (interactive: boolean) => (
    <Badge
      variant="outline"
      className={cn(
        "max-w-32 shrink-0 gap-1 font-normal",
        interactive && "cursor-pointer transition-colors hover:border-primary/50 hover:text-foreground",
      )}
      aria-label={resolution.available ? `当前配置：${label}（来源：${source}）` : "模型不可用"}
    >
      {busy && <Loader2Icon className="size-3 shrink-0 animate-spin" />}
      <span className="truncate">{label}</span>
      {interactive && <ChevronDownIcon className="size-3 shrink-0 opacity-50" />}
    </Badge>
  );

  // 专家会话与系统事件没有「按 agent 覆盖」的语义，保持只读。
  if (!agentKey) {
    return (
      <Tooltip>
        <TooltipTrigger asChild>{chip(false)}</TooltipTrigger>
        <TooltipContent side="bottom" className="max-w-xs [overflow-wrap:anywhere]">
          {resolution.available ? `${label} / ${resolution.model}` : resolution.reason || "没有可用的 LLM 配置"}
        </TooltipContent>
      </Tooltip>
    );
  }

  return (
    <DropdownMenu>
      <Tooltip>
        <TooltipTrigger asChild>
          <DropdownMenuTrigger asChild disabled={busy}>
            <button type="button" className="shrink-0">
              {chip(true)}
            </button>
          </DropdownMenuTrigger>
        </TooltipTrigger>
        <TooltipContent side="bottom" className="max-w-xs [overflow-wrap:anywhere]">
          {resolution.available
            ? `${label} / ${resolution.model}（来源：${source}）— 点击切换本任务 ${role} 用的模型`
            : resolution.reason || "没有可用的 LLM 配置"}
        </TooltipContent>
      </Tooltip>
      <DropdownMenuContent align="start" className="w-72">
        <DropdownMenuLabel className="text-xs font-normal text-muted-foreground">
          本任务 · {role} 使用哪个模型
        </DropdownMenuLabel>
        <DropdownMenuSeparator />
        {profiles.length === 0 && <DropdownMenuItem disabled>没有可用的模型配置</DropdownMenuItem>}
        {profiles.map((profile) => {
          const isCurrent =
            resolution.profile_id !== undefined && Number(profile.id) === Number(resolution.profile_id);
          return (
            <DropdownMenuItem key={profile.id} onSelect={() => void apply(Number(profile.id))} className="gap-2">
              <span className="min-w-0 flex-1 truncate">{profile.name || profile.model}</span>
              <span className="shrink-0 text-[10px] text-muted-foreground">{profile.model}</span>
              {isCurrent && <span className="shrink-0 text-[10px] text-primary">当前</span>}
            </DropdownMenuItem>
          );
        })}
        <DropdownMenuSeparator />
        <DropdownMenuItem onSelect={() => void apply(0)}>
          恢复跟随任务配置
          {resolution.source !== "task_agent_override" && (
            <span className="ml-auto text-[10px] text-muted-foreground">当前已是</span>
          )}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

// fmtBytes renders a human file size for attachment chips (mirrors transcript.tsx).
function fmtBytes(n: number): string {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`;
  if (n >= 1 << 10) return `${(n / (1 << 10)).toFixed(1)} KB`;
  return `${n} B`;
}

// ── Reliability model (see docs/task-session-history-sse-remediation.md) ──────────
// The task's activity is NO LONGER one unbounded `allActivity` array replayed from
// SSE since=0. Instead:
//   • Each UI session (main | plan | intent:<id>) has its own lazily-loaded, reverse-
//     paginated cache (SessionState below). Opening a session loads only its latest
//     page; scrolling up pages older history in.
//   • A single task-level SSE (opened at since=snapshot_cursor from the first history
//     page) tails ALL agents' new activity; frames are dispatched by session_key.
//   • History + SSE meet gap-free at snapshot_cursor and are merged by seq (dedup),
//     so refresh / tab-switch / sleep / reconnect never drop the newest records.

const PAGE = 200; // history page size
const SYSTEM_SCAN_PAGE = 500; // generic activity pages scanned to recover sparse system audit events
const MAX_KEEP = 4000; // per-session in-memory cap; older pages re-fetched on scroll-up
const STREAM_WINDOW_MS = 5000; // "live" = activity seen within this window
const MAX_WORKER_MESSAGE_CHARS = 4000;

function newWorkerMessageRequestID(): string {
  return (
    globalThis.crypto?.randomUUID?.() ??
    `worker-message-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`
  );
}

function workerMessageCharCount(value: string): number {
  return Array.from(value).length;
}

// One session's lazily-loaded, reverse-paginated cache. `lastTs`/`unread` are kept
// live even for sessions that were never opened, so the list shows liveness + unread
// without holding their full history.
type SessionState = {
  items: Activity[];
  loaded: boolean;
  loading: boolean;
  loadingMore: boolean;
  hasMore: boolean; // older history remains above the loaded window
  earliestSeq: number; // earliest loaded id — reverse-pagination anchor
  unread: number;
  lastTs: string; // most-recent activity time (drives live badge; updated even when unloaded)
  error?: string;
};
type SessionStore = Record<string, SessionState>;

function emptyState(): SessionState {
  return {
    items: [],
    loaded: false,
    loading: false,
    loadingMore: false,
    hasMore: false,
    earliestSeq: 0,
    unread: 0,
    lastTs: "",
  };
}

// sessionKeyOf routes an activity to its stable session key. worker="planner" covers
// BOTH the Goal Agent's round-0 decomposition and the Planner (single Plan session).
function sessionKeyOf(a: Activity): string {
  if (a.worker === "system" || a.kind === "llm_switch" || a.kind === "llm_failover") return "system";
  if (a.worker === "mainagent") return `main:${a.main_seg ?? 0}`; // one key per conversation segment
  if (a.worker === "planner") return "plan";
  if (a.intent_id) return `intent:${a.intent_id}`;
  return "unknown";
}

// mergeBySeq unions two activity lists by seq (dedup) in ascending seq order. Every
// data source — latest page, older page, SSE compensation, live tail — goes through
// this, so history responses can never clobber live records received meanwhile.
function mergeBySeq(current: Activity[], incoming: Activity[]): Activity[] {
  if (!incoming.length) return current;
  const bySeq = new Map<number, Activity>();
  for (const a of current) bySeq.set(a.seq, a);
  for (const a of incoming) bySeq.set(a.seq, a);
  return [...bySeq.values()].sort((p, q) => p.seq - q.seq);
}

// statusIcon maps a session status to its icon. Worker terminal states are
// distinct & color-coded: 完成(绿勾圈) / 取消停止(琥珀斜杠圈) / 出错(红叉圈) /
// 步数耗尽(紫). running=蓝色转圈, pending(待领取)=灰时钟.
function statusIcon(status: SessionStatus) {
  switch (status) {
    case "running": // 执行中
      return <Loader2Icon className="size-3.5 animate-spin text-blue-500" />;
    case "paused":
      return <PauseIcon className="size-3.5 text-amber-500" />;
    case "pending": // 待领取(open intent)
      return <ClockIcon className="size-3.5 text-muted-foreground" />;
    case "done": // 完成
      return <CircleCheckIcon className="size-3.5 text-emerald-500" />;
    case "stopped": // 取消/停止(被 planner 终止)
      return <CircleSlashIcon className="size-3.5 text-amber-500" />;
    case "blocked": // 出错
      return <CircleXIcon className="size-3.5 text-red-500" />;
    case "exhausted": // 步数耗尽(撞 max_turns)
      return <ZapOffIcon className="size-3.5 text-violet-500" />;
    case "deleted": // 用户假删除
      return <CircleSlashIcon className="size-3.5 text-muted-foreground" />;
  }
}

// fmtTokens renders a compact token count (1234 → 1.2k, 2_000_000 → 2M).
function fmtTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 10_000_000 ? 0 : 1)}M`;
  if (n >= 1000) return `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k`;
  return String(n);
}

const TokenMetrics = React.forwardRef<
  HTMLSpanElement,
  React.ComponentPropsWithoutRef<"span"> & {
    input: number;
    cache: number;
    output: number;
    labels?: "short" | "long";
  }
>(({ input, cache, output, labels = "short", className, ...props }, ref) => {
  const names = labels === "short" ? ["入", "缓", "出"] : ["input", "cache", "output"];
  const values = [input, cache, output];
  return (
    <span
      ref={ref}
      className={cn("inline-flex min-w-0 flex-wrap items-center gap-1 text-muted-foreground", className)}
      {...props}
    >
      {values.map((value, index) => (
        <React.Fragment key={names[index]}>
          <span>{names[index]}</span>
          <Badge variant="secondary" className="h-5 px-1.5 font-mono tabular-nums">
            {fmtTokens(value)}
          </Badge>
        </React.Fragment>
      ))}
    </span>
  );
});
TokenMetrics.displayName = "TokenMetrics";

// fmtDuration renders an elapsed milliseconds span compactly (90s → 1m30s).
function fmtDuration(ms: number): string {
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m${String(s % 60).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return `${h}h${String(m % 60).padStart(2, "0")}m`;
}

// 每个角色一个色，跟侧栏「作战台/智能体」那套色系一致：
// 任务页一屏里有五类会话，全靠灰字区分太难扫。
const roleMeta = {
  mainagent: { label: "主 Agent", icon: UserIcon, color: "#e2373d" },
  planner: { label: "规划 Planner", icon: BrainIcon, color: "#a97cf5" },
  worker: { label: "Workers", icon: RadioIcon, color: "#3fa9f5" },
  expert: { label: "专家", icon: SparklesIcon, color: "#f43f5e" },
  system: { label: "系统审计", icon: HistoryIcon, color: "#94a3b8" },
} as const;

// 触发式专家的一次运行 → 会话行。专家由 finding/工具/目标/超时/任务创建触发唤醒，
// 跑在会话链路（/chat）上而不是 worker 池里；这里的行是只读投影：点它跳到对应的
// 对话看完整记录，标题 = 「专家名 · 触发说明」。不做 unread/取消——那是会话页的事。
function expertToSession(r: TaskExpertRun): Session {
  return {
    id: `expert:${r.id}`,
    role: "expert",
    title: `${r.agent_name} · ${r.title}`,
    status: r.status,
    live: r.status === "running",
    last_activity: r.last_at ?? r.created_at,
  };
}

// The main-agent session is the interactive entry point of this tab and has no
// dedicated backend "sessions" endpoint — it is a fixed UI affordance whose
// transcript is the main-agent activity stream (worker="mainagent") for the task.
// A main-agent session is one resettable conversation segment. Segment 0 is the
// original session; "新建会话" creates further segments (seq 1,2,…) so the agent
// starts on a clean transcript while the task's graph/assets/goal stay shared. Each
// segment is a switchable UI session; only the current (highest) one is writable.
const mainSessionId = (seg: number) => `s-main-${seg}`;
const mainSessionKey = (seg: number) => `main:${seg}`;
const mainSessionTitle = (seg: number) => `主 Agent · 会话 #${seg + 1}`;
const MAIN_ID = mainSessionId(0);
const MAIN_SESSION: Session = {
  id: MAIN_ID,
  role: "mainagent",
  title: mainSessionTitle(0),
  status: "running",
  live: true,
  last_activity: "",
  seg: 0,
};

// The planner session is, like the main-agent session, a fixed UI affordance with
// no dedicated backend "sessions" endpoint — its transcript is every activity step
// the planner emits (worker === "planner", which also carries the Goal Agent's
// round-0 decomposition; the planner carries no intent_id since it generates intents).
const PLANNER_ID = "s-planner";
const PLANNER_SESSION: Session = {
  id: PLANNER_ID,
  role: "planner",
  title: "规划 Planner · 态势研判",
  status: "running",
  live: true,
  last_activity: "",
};

// LLM provider switches are task-level audit events rather than agent output. The
// history endpoint has no "system" filter, so this fixed session is populated by
// scanning the generic incremental activity endpoint and then tailed by task SSE.
const SYSTEM_ID = "s-system";
const SYSTEM_SESSION: Session = {
  id: SYSTEM_ID,
  role: "system",
  title: "系统事件 · LLM 故障转移",
  status: "done",
  live: false,
  last_activity: "",
};

// keyForSession maps a UI Session → its stable store key (main:<seg> | plan | intent:<id>).
function keyForSession(s: Session): string {
  if (s.role === "mainagent") return `main:${s.seg ?? 0}`;
  if (s.role === "planner") return "plan";
  if (s.role === "system") return "system";
  if (s.role === "expert") return s.id; // "expert:<convId>"，会话活动不进任务 SSE，只用于稳定 key
  return `intent:${s.intent_id}`;
}

// Map an exploration intent (TaskNode) state → a session status the UI renders.
function intentStatus(state: string): SessionStatus {
  switch (state) {
    case "done":
      return "done";
    case "blocked":
      return "blocked";
    case "exhausted":
      return "exhausted";
    case "stopped":
      return "stopped";
    case "paused":
      return "paused";
    case "open": // 待领取，区别于执行中
      return "pending";
    case "deleted": // 用户假删除
      return "deleted";
    default: // running
      return "running";
  }
}

// Derive worker sessions from running/open intents — there is no backend
// sessions endpoint, so intents (≈ worker units) are the closest real source.
function intentToSession(n: TaskNode): Session {
  const label = (n.payload ?? "").trim();
  const state = intentStatus(n.state);
  return {
    id: n.id,
    role: "worker",
    title: label || `Intent ${n.id}`,
    status: state,
    live: !n.inherited && state === "running",
    last_activity: n.ts,
    intent_id: n.id,
    source_task_id: n.source_task_id,
    inherited: n.inherited,
    blocked_reason: n.blocked_reason,
    llm_channel: n.llm_channel,
  };
}

function SessionItem({
  s,
  active,
  displayTitle,
  hasPending,
  unread,
  onClick,
  onCancel,
  controlling,
  deleted,
  onDelete,
  deleteDisabled,
  onRerun,
  rerunning,
}: {
  s: Session;
  active: boolean;
  displayTitle: string;
  hasPending?: boolean;
  unread?: number;
  onClick: () => void;
  onCancel?: () => void;
  controlling?: boolean;
  deleted?: boolean;
  onDelete?: () => void;
  deleteDisabled?: boolean;
  onRerun?: () => void;
  rerunning?: boolean;
}) {
  const icon = deleted ? (
    <Trash2Icon className="size-3.5 text-destructive" />
  ) : s.role === "worker" || s.role === "expert" ? (
    statusIcon(s.status)
  ) : s.live ? (
    <Loader2Icon className="size-3.5 animate-spin text-blue-500" />
  ) : null;

  // 主 Agent 会话可删：seq=0 是任务的隐式原始会话（后端也拒绝删它），
  // 只有新建出来的分段能删。
  const deletable = s.role === "mainagent" && (s.seg ?? 0) > 0 && !deleted && !!onDelete;
  const cancellable =
    s.role === "worker" &&
    !s.inherited &&
    !deleted &&
    // pending = 待领(open)意图;连同运行中/已暂停都允许删除。
    (s.status === "running" || s.status === "paused" || s.status === "pending");
  // 只有「已经停下、还能再来一遍」的意图给重跑：blocked(模型/网络失败)、
  // exhausted(预算耗尽)、stopped(人工停)。open/running 重跑没有意义，
  // done 要换方向该由 planner 派新意图。
  // 红行要说清为什么红，否则只能靠翻对话猜。
  const blockedLabel = deleted
    ? undefined
    : s.blocked_reason === "llm_refused"
      ? { text: "拒答", title: "模型拒答，已按设置自动换兜底模型重跑" }
      : s.blocked_reason === "empty_output"
        ? { text: "空输出", title: "模型没有任何产出，已按设置自动换兜底模型重跑" }
        : s.blocked_reason === "llm_quota_exhausted"
          ? { text: "额度", title: "模型额度耗尽，等额度恢复后可重跑" }
          : undefined;
  // 这条意图当前跑在哪把 key 上：只有被拒答后钉了兜底模型时后端才给 llm_channel。
  const channelLabel = s.llm_channel
    ? { text: s.llm_channel, title: `这条意图在用兜底渠道「${s.llm_channel}」执行（原 key 拒答后自动切换）` }
    : undefined;
  const rerunnable =
    s.role === "worker" &&
    !!s.intent_id &&
    !deleted &&
    !!onRerun &&
    (s.status === "blocked" || s.status === "exhausted" || s.status === "stopped");
  return (
    <div
      className={cn(
        "group/session flex w-full items-center rounded-md transition-colors",
        active ? "bg-accent text-accent-foreground" : "hover:bg-accent/50",
      )}
    >
      <button
        type="button"
        onClick={onClick}
        className="flex min-w-0 flex-1 items-center gap-1 px-2 py-1.5 text-left text-sm"
      >
        {icon ?? <span className="size-3.5 shrink-0" />}
        {s.intent_id && (
          <span className="shrink-0 rounded bg-muted px-1 py-0.5 font-mono text-[10px] tabular-nums text-muted-foreground">
            #{s.intent_id}
          </span>
        )}
        {channelLabel && (
          <span
            title={channelLabel.title}
            className="shrink-0 rounded border border-amber-500/40 bg-amber-500/10 px-1 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400"
          >
            {channelLabel.text}
          </span>
        )}
        {s.inherited && s.source_task_id && (
          <Badge variant="outline" className="shrink-0">
            来源 #{s.source_task_id}
          </Badge>
        )}
        <span
          className={cn("min-w-0 flex-1 truncate text-sm font-medium", deleted && "text-muted-foreground line-through")}
        >
          {displayTitle}
        </span>
        {deleted && (
          <Badge variant="outline" className="shrink-0 border-destructive/40 text-destructive">
            已删除
          </Badge>
        )}
        {blockedLabel && (
          <Badge
            variant="outline"
            className="shrink-0 border-destructive/40 text-[10px] text-destructive"
            title={blockedLabel.title}
          >
            {blockedLabel.text}
          </Badge>
        )}
        {hasPending && <ShieldAlertIcon className="size-3.5 shrink-0 text-amber-500" />}
        {!active && unread ? (
          <span className="inline-flex min-w-4 items-center justify-center rounded-full bg-blue-500/15 px-1 text-[10px] font-medium tabular-nums text-blue-600 dark:text-foreground/75">
            {unread > 99 ? "99+" : unread}
          </span>
        ) : null}
        {s.live && (
          <span className="inline-flex items-center gap-1 rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-medium text-emerald-600 dark:text-emerald-400">
            <span className="size-1 animate-pulse rounded-full bg-emerald-500" />
            实时
          </span>
        )}
      </button>
      {deletable && (
        <div className="flex shrink-0 items-center gap-0.5 pr-1 opacity-100 sm:opacity-0 sm:transition-opacity sm:group-hover/session:opacity-100 sm:group-focus-within/session:opacity-100">
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            onClick={onDelete}
            disabled={deleteDisabled}
            title={deleteDisabled ? "该会话正在回复中，等这一轮结束再删" : "删除该会话（连同它的对话记录）"}
            aria-label="删除该主 Agent 会话"
            className="text-destructive hover:text-destructive"
          >
            <Trash2Icon />
          </Button>
        </div>
      )}
      {rerunnable && (
        <div className="flex shrink-0 items-center gap-0.5 pr-1 opacity-100 sm:opacity-0 sm:transition-opacity sm:group-hover/session:opacity-100 sm:group-focus-within/session:opacity-100">
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            onClick={onRerun}
            disabled={rerunning}
            title="重跑该意图（置回待领，worker 会重新执行一次）"
            aria-label="重跑该意图"
          >
            <RotateCwIcon className={rerunning ? "animate-spin" : ""} />
          </Button>
        </div>
      )}
      {cancellable && (
        <div className="flex shrink-0 items-center gap-0.5 pr-1 opacity-100 sm:opacity-0 sm:transition-opacity sm:group-hover/session:opacity-100 sm:group-focus-within/session:opacity-100">
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            onClick={onCancel}
            disabled={controlling}
            title="删除该意图（需填写原因，可选假删除/真删除）"
            aria-label="删除该意图（需填写原因，可选假删除/真删除）"
            className="text-destructive hover:text-destructive"
          >
            <Trash2Icon />
          </Button>
        </div>
      )}
    </div>
  );
}

function truncateWorkerAssetLabel(value: string, maxChars = 30): string {
  const chars = Array.from(value.trim());
  if (chars.length <= maxChars) return chars.join("");
  return `${chars.slice(0, Math.max(0, maxChars - 1)).join("")}…`;
}

function WorkerAssetBadge({ assets }: { assets: IntentAsset[] }) {
  const displayAssets = assets.filter(
    (asset) => asset.type === "root_domain" || asset.type === "subdomain" || asset.type === "ip",
  );
  if (displayAssets.length === 0) return null;

  const first = displayAssets[0];
  const firstRawLabel = first.label.trim() || `#${first.asset_id}`;
  const firstLabel = truncateWorkerAssetLabel(firstRawLabel);
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <Badge variant="outline" className="max-w-60 shrink-0 font-normal" title={firstRawLabel}>
          <span className="truncate">当前资产：{firstLabel}</span>
          {displayAssets.length > 1 && <span className="shrink-0 tabular-nums">+{displayAssets.length - 1}</span>}
        </Badge>
      </TooltipTrigger>
      <TooltipContent side="right" align="start" className="max-w-sm">
        <div className="flex flex-col gap-2">
          {displayAssets.map((asset) => (
            <div key={`${asset.intent_id}-${asset.asset_id}`} className="min-w-0">
              <div className="break-all font-mono text-xs">{asset.label.trim() || `#${asset.asset_id}`}</div>
              <div className="mt-0.5 text-xs text-muted-foreground">
                <span style={{ color: taskAssetTypeColor(asset.type) }}>{taskAssetTypeLabel(asset.type)}</span>
                {" · "}
                {taskAssetSourceLabel(asset.source)}
                {asset.inherited ? ` · 来源任务 #${asset.source_task_id}` : ""}
              </div>
              <div className="mt-0.5 [overflow-wrap:anywhere] text-xs">{asset.source_summary}</div>
            </div>
          ))}
        </div>
      </TooltipContent>
    </Tooltip>
  );
}

// screenshotFiles extracts images pasted from the clipboard (Ctrl+V) and gives
// them collision-free names; the task uploader writes by name, so two pasted
// screenshots both called "image.png" would otherwise overwrite each other.
function screenshotFiles(e: React.ClipboardEvent<HTMLElement>): File[] {
  const items = Array.from(e.clipboardData?.items ?? []);
  const files = items
    .filter((it) => it.kind === "file" && it.type.startsWith("image/"))
    .map((it) => it.getAsFile())
    .filter((f): f is File => !!f);
  if (files.length === 0) return [];
  const stamp = new Date().toISOString().replace(/[-:T]/g, "").slice(0, 14);
  return files.map(
    (f, i) => new File([f], `screenshot-${stamp}${files.length > 1 ? `-${i + 1}` : ""}.png`, { type: f.type || "image/png" }),
  );
}

export function SessionsTab({ taskId }: { taskId: string }) {
  const router = useRouter();
  const approvalFocus = useApprovalFocus({ taskId });
  const [selectedSessionId, setActiveId] = React.useState(MAIN_ID);
  const focusSession = React.useMemo<Session | undefined>(() => {
    const source = approvalFocus.state?.source;
    if (!source) return undefined;
    if (source.session.startsWith("main:")) {
      const seg = Number(source.session.slice(5));
      return { ...MAIN_SESSION, id: mainSessionId(seg), seg, title: mainSessionTitle(seg), live: false };
    }
    if (source.session === "plan") return { ...PLANNER_SESSION, live: false };
    if (source.session.startsWith("intent:")) {
      const id = source.session.slice(7);
      return {
        id,
        role: "worker",
        intent_id: id,
        title: `Worker #${id}`,
        status: "done",
        live: false,
        last_activity: source.items[0]?.ts ?? "",
      };
    }
    return undefined;
  }, [approvalFocus.state?.source]);
  // Keep a located archived/older session selectable after leaving focus mode.
  const [locatedSession, setLocatedSession] = React.useState<{ taskId: string; session: Session }>();
  React.useEffect(() => {
    if (focusSession) setLocatedSession({ taskId, session: focusSession });
  }, [taskId, focusSession]);
  const retainedSession = locatedSession?.taskId === taskId ? locatedSession.session : undefined;
  const activeId = focusSession?.id ?? selectedSessionId;
  // Main-agent conversation segments (newest-first); currentSeg is the writable one.
  const [mainSegs, setMainSegs] = React.useState<{ seq: number; created_at: string }[]>([{ seq: 0, created_at: "" }]);
  const [currentSeg, setCurrentSeg] = React.useState(0);
  const [creatingMain, setCreatingMain] = React.useState(false);
  const [deletingSeg, setDeletingSeg] = React.useState<number | null>(null);
  const [deletingMain, setDeletingMain] = React.useState(false);
  const [confirmNewMain, setConfirmNewMain] = React.useState(false);
  // 手机端（<lg）会话列表默认折叠：屏幕高度本就紧张，列表若固定占掉 10~15rem，
  // 下方的会话记录会被挤到只剩标题与输入框。折叠后记录区拿到几乎全部高度，
  // 点标题栏可展开选会话，选完自动收起。桌面端不受影响（lg 起始终展开）。
  const [listOpen, setListOpen] = React.useState(false);
  // Per-session lazily-loaded caches, keyed by session_key (main | plan | intent:<id>).
  const [store, setStore] = React.useState<SessionStore>({});
  // Worker sessions derived from exploration intents (paged past the old 300 cap).
  const [intents, setIntents] = React.useState<TaskNode[]>([]);
  const [intentAssets, setIntentAssets] = React.useState<IntentAsset[]>([]);
  const [olderIntents, setOlderIntents] = React.useState<TaskNode[]>([]);
  const [firstIntentsHasMore, setFirstIntentsHasMore] = React.useState(false);
  const [olderIntentsHasMore, setOlderIntentsHasMore] = React.useState(false);
  const [hasLoadedOlderIntentsPage, setHasLoadedOlderIntentsPage] = React.useState(false);
  const [loadingOlderIntents, setLoadingOlderIntents] = React.useState(false);
  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);
  const [stopping, setStopping] = React.useState(false);
  const [mainChatRunning, setMainChatRunning] = React.useState<boolean | null>(null);
  const [controllingIntent, setControllingIntent] = React.useState<string | null>(null);
  // 正在重跑的意图 id（按钮转圈 + 防连点）。与 controllingIntent 分开：删/停和
  // 重跑是两码事，合并会让两边的禁用条件串味。
  const [rerunIntentId, setRerunIntentId] = React.useState<string | null>(null);
  const [cancelIntent, setCancelIntent] = React.useState<Session | null>(null);
  const [cancelReason, setCancelReason] = React.useState("");
  // 删除模式:soft=假删除(默认,置 deleted + 记原因,保留数据)| hard=真删除(级联移除独占子孙)。
  const [deleteMode, setDeleteMode] = React.useState<"soft" | "hard">("soft");
  const [workerMessage, setWorkerMessage] = React.useState("");
  const [workerMessageRequestId, setWorkerMessageRequestId] = React.useState("");
  const [workerMessageSending, setWorkerMessageSending] = React.useState(false);
  // 方式1 文件上传:选好的附件(已落到任务工作目录 uploads/),随下条消息一起发。
  const [attachments, setAttachments] = React.useState<ChatAttachment[]>([]);
  const [uploading, setUploading] = React.useState(false);
  const fileInputRef = React.useRef<HTMLInputElement>(null);

  async function pickFiles(files: FileList | File[] | null) {
    const list = files ? Array.from(files) : [];
    if (list.length === 0) return;
    setUploading(true);
    try {
      const r = await api.chatUpload("task", taskId, list);
      setAttachments((prev) => [...prev, ...r.attachments]);
    } catch (e) {
      toast.error(`上传失败：${(e as Error).message}`);
    } finally {
      setUploading(false);
      if (fileInputRef.current) fileInputRef.current.value = "";
    }
  }

  // Start a fresh main-agent session: only the segment counter advances — the task's
  // graph/assets/goal are untouched, so the agent continues over the same task with a
  // clean context. The old segment stays as read-only history you can switch back to.
  async function createMainSession() {
    if (creatingMain) return;
    setCreatingMain(true);
    try {
      const r = await api.newMainSession(taskId);
      setMainSegs((prev) => [{ seq: r.seq, created_at: r.created_at }, ...prev.filter((m) => m.seq !== r.seq)]);
      setCurrentSeg(r.current ?? r.seq);
      // Seed an empty, loaded state so the new (empty) session renders immediately.
      setStore((prev) => ({ ...prev, [mainSessionKey(r.seq)]: { ...emptyState(), loaded: true } }));
      setActiveId(mainSessionId(r.seq));
      setListOpen(false);
      setInput("");
    } catch (e) {
      toast.error(`新建会话失败：${(e as Error).message}`);
    } finally {
      setCreatingMain(false);
      setConfirmNewMain(false);
    }
  }

  // 删除一段主 Agent 会话。只删该段的对话记录与分段记录，任务的图谱/资产/意图不受影响。
  async function deleteMainSession() {
    if (deletingSeg == null || deletingMain) return;
    const seg = deletingSeg;
    setDeletingMain(true);
    try {
      const r = await api.deleteMainSession(taskId, seg);
      setMainSegs(r.sessions.length ? r.sessions : [{ seq: 0, created_at: "" }]);
      setCurrentSeg(r.current);
      // 删掉的正好是当前查看的 → 落到新的当前段
      if (selectedSessionId === mainSessionId(seg)) setActiveId(mainSessionId(r.current));
      // 清掉本地缓存的该段状态，避免残留未读/草稿
      setStore((prev) => {
        const next = { ...prev };
        delete next[mainSessionKey(seg)];
        return next;
      });
      toast.success(`已删除 ${mainSessionTitle(seg)}`);
    } catch (e) {
      toast.error(`删除会话失败：${(e as Error).message}`);
    } finally {
      setDeletingMain(false);
      setDeletingSeg(null);
    }
  }

  const patchIntentState = React.useCallback((intentId: string, state?: string) => {    const patch = (rows: TaskNode[]) =>
      state
        ? rows.map((row) => (row.id === intentId ? { ...row, state } : row))
        : rows.filter((row) => row.id !== intentId);
    setIntents(patch);
    setOlderIntents(patch);
  }, []);

  const controlWorker = React.useCallback(
    async (session: Session, action: "pause" | "resume" | "cancel", reason?: string, mode?: "soft" | "hard") => {
      if (!session.intent_id || session.inherited || controllingIntent) return;
      if (action === "cancel" && !reason?.trim()) {
        toast.error("请填写删除原因");
        return;
      }
      setControllingIntent(session.intent_id);
      try {
        const res = await api.controlIntent(taskId, session.intent_id, action, reason, mode);
        if (action === "pause") {
          patchIntentState(session.intent_id, "paused");
          toast.success(`Worker #${session.intent_id} 已暂停`);
        } else if (action === "resume") {
          patchIntentState(session.intent_id, "open");
          toast.success(`Worker #${session.intent_id} 已恢复，等待重新领取`);
        } else if (mode === "hard") {
          // 真删除:意图及独占下游已物理移除,从列表剔除该行。
          patchIntentState(session.intent_id);
          const d = res.deleted;
          const extra = d ? `（含 ${d.intents} 意图 / ${d.facts} 事实 / ${d.findings} 漏洞）` : "";
          toast.success(`Worker #${session.intent_id} 及其独占下游已彻底删除${extra}`);
          setCancelReason("");
        } else {
          // 假删除:意图置 deleted、记录删除原因,保留节点与产出。
          patchIntentState(session.intent_id, "deleted");
          toast.success(`Worker #${session.intent_id} 已删除（原因已记录，规划者将据此重新规划）`);
          setCancelReason("");
        }
      } catch (error) {
        toast.error(`Worker 操作失败：${(error as Error).message}`);
      } finally {
        setControllingIntent(null);
        setCancelIntent(null);
      }
    },
    [controllingIntent, patchIntentState, taskId],
  );

  // 重跑：把 blocked/exhausted/stopped 的意图置回 open 并复活任务。后端
  // rerunIntent 只接受这三个状态，被抢跑(已变 open)会回 409，直接透出文案。
  const rerunWorker = React.useCallback(
    async (session: Session) => {
      if (!session.intent_id || rerunIntentId) return;
      setRerunIntentId(session.intent_id);
      try {
        await api.rerunIntent(taskId, session.intent_id);
        patchIntentState(session.intent_id, "open");
        toast.success(`Worker #${session.intent_id} 已重跑，等待重新领取`);
      } catch (error) {
        toast.error(`重跑失败：${(error as Error).message}`);
      } finally {
        setRerunIntentId(null);
      }
    },
    [patchIntentState, rerunIntentId, taskId],
  );

  // SSE connection state — surfaced so a dropped realtime link is visible, never
  // silently shown as "no messages".
  const [sseLive, setSseLive] = React.useState(false);
  // Whole-task token total (all agents), polled from the backend aggregate.
  const [taskTokens, setTaskTokens] = React.useState<TokenTotal | null>(null);
  const [sessionTokens, setSessionTokens] = React.useState<Record<string, SessionTokenUsage>>({});
  const [llmResolutions, setLLMResolutions] = React.useState<TaskLLMResolutions | null>(null);
  // Pending intercept requests for this task — used to show warning icons on sessions.
  const [pendingIntercepts, setPendingIntercepts] = React.useState<InterceptApprovalRow[]>([]);

  // Refs backing SSE/loading without re-render churn.
  const snapshotRef = React.useRef(0); // task-level snapshot cursor → SSE since=
  const esRef = React.useRef<EventSource | null>(null);
  const activeKeyRef = React.useRef(mainSessionKey(0)); // current session key (for SSE dispatch/unread)
  const atBottomRef = React.useRef(true); // transcript pinned to bottom?
  const llmToastSeqRef = React.useRef<Set<number>>(new Set());
  const chatStatusRequestRef = React.useRef(0);
  const firstIntentsRef = React.useRef<TaskNode[]>([]);
  // Per-key request token: a stale response for a key is ignored (guards fast
  // latest/older interleaving). Writes are ALWAYS keyed, so a late response can only
  // touch its own session cache — never the currently-viewed one (see §7.5).
  const reqTokenRef = React.useRef<Record<string, number>>({});
  // Keys with a latest-page load in flight — dedups the double trigger where the
  // first-load effect and the active-session effect both want "main" on mount (the
  // former also opens the SSE, so it must not be pre-empted).
  const loadingKeysRef = React.useRef<Set<string>>(new Set());

  // ── store helpers ──────────────────────────────────────────────────────────────
  const patchStore = React.useCallback((key: string, fn: (s: SessionState) => SessionState) => {
    setStore((prev) => ({ ...prev, [key]: fn(prev[key] ?? emptyState()) }));
  }, []);

  // Load a session's LATEST page (before=0) on first open. Keyed + request-token
  // guarded so a switch away can't corrupt the view.
  const loadSession = React.useCallback(
    (key: string) => {
      if (MOCK) return; // MOCK preloads everything up front
      // 专家会话不属于任务活动流（它的记录在 conversation_activities，走会话消息接口，
      // 见 activeExpertID 那段）。拿 "expert:N" 去请求任务活动历史只会换来 400
      // "bad session"，还会把这个错误顶到右窗上盖住转录——所以这里直接不碰 SSE store。
      if (key.startsWith("expert:")) return;
      if (loadingKeysRef.current.has(key)) return; // already in flight (e.g. main on mount)
      loadingKeysRef.current.add(key);
      const token = (reqTokenRef.current[key] ?? 0) + 1;
      reqTokenRef.current[key] = token;
      patchStore(key, (s) => ({ ...s, loading: true, error: undefined }));

      if (key === "system") {
        void (async () => {
          let since = 0;
          let systemItems: Activity[] = [];
          for (;;) {
            const page = await api.activity(taskId, { since, limit: SYSTEM_SCAN_PAGE });
            if (reqTokenRef.current[key] !== token) return;
            systemItems = mergeBySeq(
              systemItems,
              page.items.filter(
                (item) => item.worker === "system" || item.kind === "llm_switch" || item.kind === "llm_failover",
              ),
            );
            if (page.items.length < SYSTEM_SCAN_PAGE || page.cursor <= since) break;
            since = page.cursor;
          }
          patchStore(key, (s) => {
            const items = mergeBySeq(systemItems, s.items);
            return {
              ...s,
              items,
              loaded: true,
              loading: false,
              hasMore: false,
              earliestSeq: items.length ? items[0].seq : 0,
              unread: 0,
              lastTs: items.length ? items[items.length - 1].ts : s.lastTs,
              error: undefined,
            };
          });
        })()
          .catch((error) => {
            if (reqTokenRef.current[key] !== token) return;
            patchStore(key, (s) => ({
              ...s,
              loading: false,
              error: (error as Error).message || "加载失败",
            }));
          })
          .finally(() => loadingKeysRef.current.delete(key));
        return;
      }

      api
        .activityHistory(taskId, key, 0, PAGE)
        .then((r) => {
          if (reqTokenRef.current[key] !== token) return; // superseded
          if (r.snapshotCursor > snapshotRef.current) snapshotRef.current = r.snapshotCursor;
          patchStore(key, (s) => {
            const items = mergeBySeq(r.items, s.items); // keep any live frames arrived meanwhile
            return {
              ...s,
              items,
              loaded: true,
              loading: false,
              hasMore: r.hasMore,
              earliestSeq: items.length ? items[0].seq : 0,
              unread: 0,
              error: undefined,
            };
          });
        })
        .catch((e) => {
          if (reqTokenRef.current[key] !== token) return;
          patchStore(key, (s) => ({ ...s, loading: false, error: (e as Error).message || "加载失败" }));
        })
        .finally(() => loadingKeysRef.current.delete(key));
    },
    [taskId, patchStore],
  );

  // Load one older page (scroll-up) for a session, preserving scroll position.
  const loadEarlier = React.useCallback(
    (key: string, viewport: () => HTMLElement | null) => {
      const st = store[key];
      if (!st || st.loadingMore || !st.hasMore || !st.earliestSeq) return;
      const vp = viewport();
      const prevH = vp?.scrollHeight ?? 0;
      const prevTop = vp?.scrollTop ?? 0;
      patchStore(key, (s) => ({ ...s, loadingMore: true }));
      api
        .activityHistory(taskId, key, st.earliestSeq, PAGE)
        .then((r) => {
          patchStore(key, (s) => {
            const items = mergeBySeq(r.items, s.items);
            return {
              ...s,
              items,
              loadingMore: false,
              hasMore: r.hasMore,
              earliestSeq: items.length ? items[0].seq : s.earliestSeq,
            };
          });
          requestAnimationFrame(() => {
            const v = viewport();
            if (v) v.scrollTop = prevTop + (v.scrollHeight - prevH);
          });
        })
        .catch(() => {
          patchStore(key, (s) => ({ ...s, loadingMore: false }));
        });
    },
    [taskId, store, patchStore],
  );

  // ── task token total (whole task, all agents) ───────────────────────────────────
  React.useEffect(() => {
    let alive = true;
    const load = () =>
      api
        .tokenStats(taskId)
        .then((r) => {
          if (!alive) return;
          setTaskTokens(r.total);
          setSessionTokens(Object.fromEntries(r.sessions.map((item) => [item.session, item])));
        })
        .catch(() => {
          // Polling is best-effort; the next interval retries automatically.
        });
    void load();
    const t = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(t);
    };
  }, [taskId]);

  React.useEffect(() => {
    let alive = true;
    setMainChatRunning(null);
    const load = () => {
      const request = ++chatStatusRequestRef.current;
      return api
        .chatStatus(taskId)
        .then(({ running }) => {
          if (alive && chatStatusRequestRef.current === request) setMainChatRunning(running);
        })
        .catch(() => {
          // Keep the last authoritative value. Before the first success, recent
          // activity remains a conservative fallback.
        });
    };
    void load();
    const timer = setInterval(load, 2000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [taskId]);

  // 提成 useCallback：徽章切换模型后要立刻重取，不能等下一轮 10s 轮询。
  const reloadLLMResolution = React.useCallback(async () => {
    try {
      const value = await api.taskLLMResolution(taskId);
      setLLMResolutions(value);
    } catch {
      // Polling is best-effort; the next interval retries automatically.
    }
  }, [taskId]);

  React.useEffect(() => {
    void reloadLLMResolution();
    const timer = setInterval(() => void reloadLLMResolution(), 10_000);
    return () => clearInterval(timer);
  }, [reloadLLMResolution]);

  // 会话头部徽章点开时要列模型，预先取一次（配置很少，不需要轮询）。
  const [llmProfileList, setLLMProfileList] = React.useState<LLMProfile[]>([]);
  React.useEffect(() => {
    api
      .llmProfiles()
      .then((rows) => setLLMProfileList(rows))
      .catch(() => {
        // 列不出来时徽章退化成只读，不影响正在跑的会话。
      });
  }, []);

  React.useEffect(() => {
    let alive = true;
    const load = () =>
      api
        .interceptTask(taskId)
        .then((rows) => {
          if (alive) setPendingIntercepts(rows.filter((r) => r.status === "pending"));
        })
        .catch(() => {
          // Polling is best-effort; the next interval retries automatically.
        });
    void load();
    const t = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(t);
    };
  }, [taskId]);

  // Re-render on a timer so "streaming" liveness recomputes as activity goes stale.
  const [, setTick] = React.useState(0);
  React.useEffect(() => {
    const id = setInterval(() => setTick((t) => t + 1), 1500);
    return () => clearInterval(id);
  }, []);

  // ── first load + single task SSE ────────────────────────────────────────────────
  // On task open: load Main's latest page, take the task-level snapshot cursor from
  // it, THEN open ONE task SSE at since=snapshot_cursor. History covers id≤cursor and
  // the SSE covers id>cursor with no gap. The SSE tails ALL agents; frames are routed
  // by session_key. EventSource auto-reconnects and (via our `id:` lines → Last-Event-
  // ID) resumes from the DB, so a dropped realtime link self-heals; seq-merge dedups.
  React.useEffect(() => {
    setStore({});
    setIntents([]);
    setIntentAssets([]);
    setOlderIntents([]);
    setFirstIntentsHasMore(false);
    setOlderIntentsHasMore(false);
    setHasLoadedOlderIntentsPage(false);
    setTaskTokens(null);
    setSessionTokens({});
    setLLMResolutions(null);
    setSseLive(false);
    setActiveId(MAIN_ID); // a stale worker id from the previous task must not leak in
    setMainSegs([{ seq: 0, created_at: "" }]);
    setCurrentSeg(0);
    snapshotRef.current = 0;
    llmToastSeqRef.current = new Set();
    reqTokenRef.current = {};
    // Reserve the initial main key so the active-session effect (which fires for main on
    // mount) won't double-load it and pre-empt the SSE opened here.
    loadingKeysRef.current = new Set([mainSessionKey(0)]);
    let alive = true;

    // MOCK demo: no SSE backend — pull one activity snapshot and bucket by session.
    if (MOCK) {
      api
        .activity(taskId)
        .then((r) => {
          if (!alive) return;
          const buckets: SessionStore = {};
          for (const a of r.items) {
            const k = sessionKeyOf(a);
            if (!buckets[k]) buckets[k] = emptyState();
            buckets[k].items.push(a);
          }
          for (const k of Object.keys(buckets)) {
            const st = buckets[k];
            st.items.sort((p, q) => p.seq - q.seq);
            st.loaded = true;
            st.hasMore = false;
            st.earliestSeq = st.items.length ? st.items[0].seq : 0;
            st.lastTs = st.items.length ? st.items[st.items.length - 1].ts : "";
          }
          buckets[mainSessionKey(0)] ??= { ...emptyState(), loaded: true };
          buckets.system ??= { ...emptyState(), loaded: true };
          setStore(buckets);
        })
        .catch(() =>
          setStore({
            [mainSessionKey(0)]: { ...emptyState(), loaded: true },
            system: { ...emptyState(), loaded: true },
          }),
        );
      return () => {
        alive = false;
      };
    }

    const token = (reqTokenRef.current.mainboot ?? 0) + 1;
    reqTokenRef.current.mainboot = token;
    let bootKey = mainSessionKey(0);
    // F6: SSE 凭据是 60s 一次性 ticket(见 api.ts sseUrl),EventSource 自带的
    // 自动重连第二次握手必然 401——连接彻底关闭后重新换票重连;snapshot 游标
    // 回放 + mergeBySeq 按 seq 去重补偿空窗,等价于原来的 Last-Event-ID 续传。
    let sseRetry: ReturnType<typeof setTimeout> | undefined;
    const openStreamRef = { current: null as null | (() => void) };
    // Resolve the main-agent segments first, then load the CURRENT segment's history and
    // open the SSE from its snapshot cursor. The SSE tails all segments and routes each
    // frame by session_key (main:<seg>), so switching segments needs no new stream.
    api
      .mainSessions(taskId)
      .then((ms) => {
        if (!alive || reqTokenRef.current.mainboot !== token) throw new Error("superseded");
        const segs = ms.sessions.length ? ms.sessions : [{ seq: 0, created_at: "" }];
        setMainSegs(segs);
        setCurrentSeg(ms.current);
        bootKey = mainSessionKey(ms.current);
        if (bootKey !== mainSessionKey(0)) loadingKeysRef.current.delete(mainSessionKey(0));
        loadingKeysRef.current.add(bootKey);
        setActiveId(mainSessionId(ms.current));
        patchStore(bootKey, (s) => ({ ...s, loading: true }));
        return api.activityHistory(taskId, bootKey, 0, PAGE);
      })
      .then((r) => {
        if (!alive || reqTokenRef.current.mainboot !== token) return;
        snapshotRef.current = r.snapshotCursor;
        patchStore(bootKey, (s) => {
          const items = mergeBySeq(r.items, s.items);
          return {
            ...s,
            items,
            loaded: true,
            loading: false,
            hasMore: r.hasMore,
            earliestSeq: items.length ? items[0].seq : 0,
            unread: 0,
          };
        });
        // Open the single task SSE from the snapshot cursor.
        openStreamRef.current = () => {
          void sseUrl(
            `/api/exploration/activity/stream?task=${encodeURIComponent(taskId)}&since=${snapshotRef.current}`,
          )
            .then((url) => {
              if (!alive) return;
              const es = new EventSource(url);
              esRef.current = es;
              es.onopen = () => setSseLive(true);
              es.onerror = () => {
                setSseLive(false);
                // 一次性 ticket 不支持浏览器自动重连(重试即 401);彻底关闭后换票重连。
                if (es.readyState === EventSource.CLOSED && alive && esRef.current === es) {
                  esRef.current = null;
                  sseRetry = setTimeout(() => openStreamRef.current?.(), 3000);
                }
              };
              es.onmessage = (e) => {
                let a: Activity;
                try {
                  a = JSON.parse(e.data) as Activity;
                } catch {
                  return; // ignore malformed frame
                }
                if ((a.kind === "llm_switch" || a.kind === "llm_failover") && !llmToastSeqRef.current.has(a.seq)) {
                  llmToastSeqRef.current.add(a.seq);
                  const transition = a.metadata?.llm_transition;
                  if (transition?.mode === "exhausted" || a.is_error) {
                    toast.error(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
                  } else if (transition?.mode === "automatic") {
                    toast.success(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
                  } else {
                    toast.info(a.summary, { id: `task-${taskId}-llm-${a.seq}` });
                  }
                  void api
                    .taskLLMResolution(taskId)
                    .then((value) => {
                      if (alive) setLLMResolutions(value);
                    })
                    .catch(() => {
                      // The periodic resolver poll will retry if this event-triggered refresh fails.
                    });
                }
                const k = sessionKeyOf(a);
                setStore((prev) => {
                  const cur = prev[k] ?? emptyState();
                  const activeK = activeKeyRef.current;
                  // Merge into sessions that are loaded, actively loading, or the current
                  // view (so returning is instant + a frame that lands mid-load isn't lost).
                  // A cold, inactive session also keeps a tiny accounting tail so the
                  // sidebar can add the latest unfinished usage without loading history.
                  if (!cur.loaded && !cur.loading && k !== activeK) {
                    const accountingItems =
                      a.kind === "usage" || a.kind === "result" ? mergeBySeq(cur.items, [a]).slice(-4) : cur.items;
                    return {
                      ...prev,
                      [k]: { ...cur, items: accountingItems, lastTs: a.ts, unread: cur.unread + 1 },
                    };
                  }
                  let items = mergeBySeq(cur.items, [a]);
                  // Memory bound: trim oldest when over cap (older re-fetched on scroll-up),
                  // but never while the user is reading this session's history (scrolled up).
                  let hasMore = cur.hasMore;
                  let earliestSeq = cur.earliestSeq;
                  const trimmable = k !== activeK || atBottomRef.current;
                  if (trimmable && items.length > MAX_KEEP) {
                    items = items.slice(items.length - MAX_KEEP);
                    hasMore = true;
                    earliestSeq = items[0].seq;
                  }
                  const unread = k === activeK ? 0 : cur.unread + 1;
                  return { ...prev, [k]: { ...cur, items, lastTs: a.ts, unread, hasMore, earliestSeq } };
                });
              };
            })
            .catch(() => {
              if (alive) sseRetry = setTimeout(() => openStreamRef.current?.(), 3000);
            });
        };
        openStreamRef.current();
      })
      .catch((err) => {
        if (!alive || reqTokenRef.current.mainboot !== token) return;
        if ((err as Error).message === "superseded") return;
        patchStore(bootKey, (s) => ({ ...s, loading: false, error: (err as Error).message || "加载失败" }));
      })
      .finally(() => loadingKeysRef.current.delete(bootKey));

    return () => {
      alive = false;
      if (sseRetry) clearTimeout(sseRetry);
      esRef.current?.close();
      esRef.current = null;
    };
  }, [taskId, patchStore]);

  React.useEffect(() => {
    let active = true;
    const load = () =>
      api
        .taskIntentAssets(taskId)
        .then((assets) => {
          if (active) setIntentAssets(assets);
        })
        .catch(() => {
          // The next poll retries; Worker controls and transcripts remain available.
        });
    void load();
    const timer = setInterval(load, 5000);
    return () => {
      active = false;
      clearInterval(timer);
    };
  }, [taskId]);

  // ── worker (intent) session list — paged, poll first page lightly ───────────────
  React.useEffect(() => {
    let active = true;
    firstIntentsRef.current = [];
    setIntents([]);
    setOlderIntents([]);
    setFirstIntentsHasMore(false);
    setOlderIntentsHasMore(false);
    const load = () =>
      api
        .intentsPage(taskId, 0, 300)
        .then((r) => {
          if (!active) return;
          const freshIds = new Set(r.items.map((item) => item.id));
          const oldestFreshId = r.items.reduce((minimum, item) => Math.min(minimum, Number(item.id)), Infinity);
          const displaced = r.hasMore
            ? firstIntentsRef.current.filter((item) => !freshIds.has(item.id) && Number(item.id) < oldestFreshId)
            : [];
          if (displaced.length > 0) {
            setOlderIntents((previous) => {
              const byId = new Map(previous.map((item) => [item.id, item]));
              for (const item of displaced) byId.set(item.id, item);
              return [...byId.values()];
            });
          }
          firstIntentsRef.current = r.items;
          setIntents(r.items);
          setFirstIntentsHasMore(r.hasMore);
        })
        .catch(() => {
          // Polling is best-effort; the next interval retries automatically.
        });
    void load();
    const t = setInterval(load, 5000);
    return () => {
      active = false;
      clearInterval(t);
    };
  }, [taskId]);

  const loadOlderIntents = React.useCallback(() => {
    if (loadingOlderIntents) return;
    const all = [...intents, ...olderIntents];
    const minId = all.reduce((m, n) => Math.min(m, Number(n.id)), Infinity);
    if (!Number.isFinite(minId)) return;
    setLoadingOlderIntents(true);
    api
      .intentsPage(taskId, minId, 300)
      .then((r) => {
        setOlderIntents((prev) => {
          const seen = new Set([...intents, ...prev].map((n) => n.id));
          return [...prev, ...r.items.filter((n) => !seen.has(n.id))];
        });
        setOlderIntentsHasMore(r.hasMore);
        setHasLoadedOlderIntentsPage(true);
      })
      .catch(() => {
        // A later manual retry can fetch this page again.
      })
      .finally(() => setLoadingOlderIntents(false));
  }, [taskId, intents, olderIntents, loadingOlderIntents]);

  // Combined, de-duplicated worker list (newest first page + older loaded pages).
  const allIntents = React.useMemo(() => {
    const byId = new Map<string, TaskNode>();
    for (const n of olderIntents) byId.set(n.id, n);
    for (const n of intents) byId.set(n.id, n); // fresh poll wins over older snapshot
    return [...byId.values()].sort((a, b) => Number(b.id) - Number(a.id));
  }, [intents, olderIntents]);

  // 触发式专家的运行列表（「专家」分组）：专家由 finding/工具/目标/超时/任务创建触发
  // 唤醒，跑在会话链路上，后端按 conversations.task_id 反查本任务下的运行。它们的活动
  // 不进任务 SSE（那是 conversation_activities），所以这里用一个 5 秒轮询拿状态——
  // 数量很小（一个任务几条），比给会话再开一路 SSE 划算。
  const [expertRuns, setExpertRuns] = React.useState<TaskExpertRun[]>([]);
  React.useEffect(() => {
    let alive = true;
    const load = () => {
      api
        .taskExperts(taskId)
        .then((rows) => {
          if (alive) setExpertRuns(rows);
        })
        .catch(() => {
          // 网络抖动/后端未就绪：保留上一次结果，下一轮再试
        });
    };
    load();
    const timer = window.setInterval(load, 5000);
    return () => {
      alive = false;
      window.clearInterval(timer);
    };
  }, [taskId]);
  const expertSessions = React.useMemo(() => expertRuns.map(expertToSession), [expertRuns]);

  // 专家按 agent 分类（一位专家一组），组内按运行时间新→旧。组头显示条数与"有几条在
  // 跑"，点组头折叠/展开——一个任务跑久了专家能有几十条，平铺根本没法看。
  // 默认展开状态：该组有正在跑的运行就展开（在跑的要看得见），否则折叠；用户点过就以
  // 用户的为准。
  const expertGroups = React.useMemo(() => {
    const byAgent = new Map<string, TaskExpertRun[]>();
    for (const r of expertRuns) {
      const list = byAgent.get(r.agent_key);
      if (list) list.push(r);
      else byAgent.set(r.agent_key, [r]);
    }
    return [...byAgent.entries()]
      .map(([key, runs]) => ({
        key,
        name: runs[0]?.agent_name || key,
        runs, // 接口已按 id 新→旧返回，push 顺序即组内顺序
        running: runs.filter((r) => r.status === "running").length,
        latest: runs[0]?.id ?? 0,
      }))
      .sort((p, q) => q.latest - p.latest); // 最近有动静的专家排前面
  }, [expertRuns]);
  const [expertFolded, setExpertFolded] = React.useState(false); // 整组「专家」折叠
  const [expertGroupOpen, setExpertGroupOpen] = React.useState<Record<string, boolean>>({});
  const expertRunning = React.useMemo(() => expertRuns.filter((r) => r.status === "running").length, [expertRuns]);

  // 专家转录：会话活动在 conversation_activities，不进任务 SSE，所以这里按需拉。
  // 选中某位专家时先取最近一页历史（500 条足够一次触发运行的规模），运行中再每 2 秒
  // 增量拉尾巴（接口同时返回 running，跑完就停）。切换专家时整体重置。
  const activeExpertID = React.useMemo(
    () => (activeId.startsWith("expert:") ? Number(activeId.slice("expert:".length)) : 0),
    [activeId],
  );
  const [expertItems, setExpertItems] = React.useState<Activity[]>([]);
  const [expertLoading, setExpertLoading] = React.useState(false);
  const [expertError, setExpertError] = React.useState("");
  const [expertReload, setExpertReload] = React.useState(0);
  React.useEffect(() => {
    setExpertItems([]);
    setExpertError("");
    if (!activeExpertID) return;
    let alive = true;
    let timer: number | undefined;
    let cursor = 0;
    setExpertLoading(true);
    // 增量尾巴：只在会话仍在跑（或刚拉完历史仍在跑）时续期，跑完自然停。
    const loadTail = () => {
      api
        .conversationMessages(activeExpertID, cursor)
        .then((r) => {
          if (!alive) return;
          cursor = r.cursor || cursor;
          if (r.items.length) setExpertItems((prev) => mergeBySeq(prev, r.items));
          if (r.running) timer = window.setTimeout(loadTail, 2000);
        })
        .catch(() => {
          if (alive) timer = window.setTimeout(loadTail, 4000); // 网络抖动：退一步再试
        });
    };
    api
      .conversationHistory(activeExpertID, 0, 500)
      .then((r) => {
        if (!alive) return;
        cursor = r.cursor || 0;
        setExpertItems(r.items);
        if (r.running) timer = window.setTimeout(loadTail, 2000);
      })
      .catch((e: unknown) => {
        if (alive) setExpertError(e instanceof Error ? e.message : "加载会话失败");
      })
      .finally(() => {
        if (alive) setExpertLoading(false);
      });
    return () => {
      alive = false;
      if (timer) window.clearTimeout(timer);
    };
  }, [activeExpertID, expertReload]);

  const intentAssetsByID = React.useMemo(() => {
    const grouped = new Map<string, IntentAsset[]>();
    for (const asset of intentAssets) {
      const key = String(asset.intent_id);
      const current = grouped.get(key);
      if (current) current.push(asset);
      else grouped.set(key, [asset]);
    }
    return grouped;
  }, [intentAssets]);

  const workerSessions = React.useMemo(() => allIntents.map(intentToSession), [allIntents]);
  const intentsHasMore = hasLoadedOlderIntentsPage ? olderIntentsHasMore : firstIntentsHasMore;

  // For each worker session (intent), derive the display title from the intent
  // payload summary. Also store the full TaskNode for the hover-JSON tooltip.
  const sessionMeta = React.useMemo(() => {
    const map = new Map<string, { title: string; json: unknown; deleted: boolean; deleteReason: string }>();
    for (const node of allIntents) {
      let title = `Intent ${node.id}`;
      let parsedPayload: unknown = node.payload;
      // 假删除:意图 state='deleted',删除原因在独立字段 delete_reason 上。
      const deleted = node.state === "deleted";
      const deleteReason = node.delete_reason ?? "";
      if (node.payload) {
        try {
          const p = JSON.parse(node.payload);
          parsedPayload = p;
          if (p?.summary) title = String(p.summary);
        } catch {
          title = node.payload.trim() || title;
        }
      }
      const json = { ...node, payload: parsedPayload };
      map.set(node.id, { title, json, deleted, deleteReason });
    }
    return map;
  }, [allIntents]);

  // Returns true if any pending intercept belongs to this session.
  // Worker agent_name format: "work#N · #intentID". Main/planner match by role key.
  const hasPendingForSession = React.useCallback(
    (s: Session): boolean => {
      if (s.inherited) return false;
      if (!pendingIntercepts.length) return false;
      if (s.role === "mainagent") return pendingIntercepts.some((r) => r.agent_name === "mainagent");
      if (s.role === "planner") return pendingIntercepts.some((r) => r.agent_name === "planner");
      // Worker: extract intent ID from "work#N · #<intentID>"
      return pendingIntercepts.some((r) => {
        const m = r.agent_name.match(/·\s*#(\d+)$/);
        return m ? m[1] === s.intent_id : false;
      });
    },
    [pendingIntercepts],
  );

  // Liveness from each session's last-seen activity time (kept fresh by the 1.5s tick).
  const recentLive = React.useCallback(
    (key: string) => {
      const ts = store[key]?.lastTs;
      if (!ts) return false;
      const t = Date.parse(ts);
      return t > 0 && Date.now() - t < STREAM_WINDOW_MS;
    },
    [store],
  );
  const currentMainKey = mainSessionKey(currentSeg);
  const plannerLive = recentLive("plan");

  // Which main segment is streaming RIGHT NOW. A main turn is serialized per task, so at
  // most one segment is live. Gate on the real running flag (sending / mainChatRunning)
  // rather than "recent activity", and drop it the moment the turn's terminal record
  // (kind='result', or an error) lands — otherwise the badge lingers for STREAM_WINDOW_MS
  // after the agent already finished. null = nothing running.
  const liveMainSeg = React.useMemo<number | null>(() => {
    if (!(sending || mainChatRunning)) return null;
    // the streaming segment is the one with the freshest activity (incl. the just-sent turn)
    let seg = currentSeg;
    let bestTs = -1;
    for (const m of mainSegs) {
      const raw = store[mainSessionKey(m.seq)]?.lastTs;
      const ts = raw ? Date.parse(raw) : -1;
      if (ts > bestTs) {
        bestTs = ts;
        seg = m.seq;
      }
    }
    const items = store[mainSessionKey(seg)]?.items ?? [];
    const last = items[items.length - 1];
    if (last && (last.kind === "result" || (last.kind === "text" && last.is_error))) return null;
    return seg;
  }, [sending, mainChatRunning, mainSegs, store, currentSeg]);

  // Every main-agent segment is an independent, interactive session (like the top-level
  // chat conversations) — you can talk in any of them, newest-first.
  const mainSessions = React.useMemo<Session[]>(
    () =>
      mainSegs.map((m) => ({
        id: mainSessionId(m.seq),
        role: "mainagent",
        title: mainSessionTitle(m.seq),
        status: "running",
        live: m.seq === liveMainSeg,
        last_activity: m.created_at,
        seg: m.seq,
      })),
    [mainSegs, liveMainSeg],
  );

  const sessions = React.useMemo(() => {
    const items = [
      ...mainSessions,
      { ...PLANNER_SESSION, live: plannerLive },
      ...workerSessions,
      ...expertSessions,
      SYSTEM_SESSION,
    ];
    const located = focusSession ?? retainedSession;
    if (located && !items.some((s) => s.id === located.id)) items.push(located);
    return items;
  }, [mainSessions, workerSessions, expertSessions, plannerLive, focusSession, retainedSession]);

  const grouped = {
    mainagent: sessions.filter((s) => s.role === "mainagent"),
    planner: sessions.filter((s) => s.role === "planner"),
    worker: sessions.filter((s) => s.role === "worker"),
    expert: sessions.filter((s) => s.role === "expert"),
    system: sessions.filter((s) => s.role === "system"),
  };

  const active = sessions.find((s) => s.id === activeId) ?? MAIN_SESSION;
  const side = useSideQuestions(
    active.role === "mainagent"
      ? `/api/tasks/${taskId}/chat`
      : active.role === "worker" && !active.inherited && active.intent_id
        ? `/api/tasks/${taskId}/intents/${active.intent_id}`
        : null,
  );
  const isMain = active.role === "mainagent";
  const isPlanner = active.role === "planner";
  const isSystem = active.role === "system";
  const isExpert = active.role === "expert";
  const activeKey = keyForSession(active);
  const activeState = store[activeKey];
  // A main turn is serialized per task (chat lock), so "busy" is task-wide: while any
  // main segment is mid-turn the active composer is disabled. Clear it the moment the
  // active session's terminal record (kind='result', or an error) lands, so the input
  // re-enables immediately instead of waiting for the next chat-status poll.
  const activeItems = activeState?.items ?? [];
  const activeLast = activeItems[activeItems.length - 1];
  const activeSettled =
    !!activeLast && (activeLast.kind === "result" || (activeLast.kind === "text" && activeLast.is_error));
  const mainBusy = isMain && (sending || (!activeSettled && (mainChatRunning ?? recentLive(activeKey))));
  // 折叠态（手机端）标题栏要替代整张列表：显示当前会话名 + 其它会话的未读合计，
  // 否则收起后既不知道自己在看哪个会话，也看不到别处有新消息。
  const activeDisplayTitle = (active.role === "worker" ? sessionMeta.get(active.id)?.title : "") || active.title;
  const hiddenUnread = React.useMemo(
    () => Object.entries(store).reduce((sum, [key, s]) => (key === activeKey ? sum : sum + s.unread), 0),
    [store, activeKey],
  );

  // Keep the SSE dispatcher's notion of the active session current, and lazily load
  // + clear unread whenever the active session changes.
  // biome-ignore lint/correctness/useExhaustiveDependencies: cache updates must not reactivate the current session.
  React.useEffect(() => {
    activeKeyRef.current = activeKey;
    const st = store[activeKey];
    if (!st || (!st.loaded && !st.loading)) {
      loadSession(activeKey);
    } else if (st.unread) {
      patchStore(activeKey, (s) => ({ ...s, unread: 0 }));
    }
  }, [activeKey]);

  const focusKey = approvalFocus.state?.source?.session;
  const loadFocusPage = React.useCallback(
    (before: number) => api.activityHistory(taskId, focusKey ?? "main", before, PAGE),
    [taskId, focusKey],
  );
  const mergeFocusPage = React.useCallback(
    (page: { items: Activity[]; hasMore: boolean }) => {
      if (!focusKey) return;
      patchStore(focusKey, (s) => {
        const items = mergeBySeq(page.items, s.items);
        return { ...s, items, hasMore: page.hasMore, earliestSeq: items[0]?.seq ?? s.earliestSeq };
      });
    },
    [focusKey, patchStore],
  );
  const focusHistory = useApprovalHistory(
    approvalFocus.state?.source,
    !!focusKey && !!store[focusKey]?.loaded,
    focusKey ? (store[focusKey]?.items ?? []) : [],
    loadFocusPage,
    mergeFocusPage,
  );
  React.useEffect(() => {
    if (approvalFocus.state) atBottomRef.current = false;
  }, [approvalFocus.state]);

  // Main agent is the human↔orchestrator CONSOLE: only the conversation (user msgs +
  // the main agent's own replies/steps). Planner session shows planner steps; a
  // worker session shows only its intent's activity, led by the intent objective.
  const activity = React.useMemo(() => {
    const items = activeState?.items ?? [];
    // The main-agent console renders purely from server data: the human turn is
    // persisted+broadcast by the backend BEFORE it returns, so it arrives over the
    // same SSE stream (worker="mainagent") as every agent step — no client-side
    // optimistic echo, hence no fabricated seq that could collide with real DB ids.
    if (isMain) return items;
    if (isPlanner || isSystem) return items;
    // 专家会话：转录来自会话消息接口（见上面的 expertItems），首条就是触发时投给
    // 该专家的消息（kind='user'），照原样渲染即可——不再合成"意图"气泡。
    if (isExpert) return expertItems;
    // Worker session: the intent leads the transcript as a right-aligned "user"-style
    // message (the task handed to this worker), followed by its execution steps.
    const intentTitle = sessionMeta.get(active.id)?.title ?? active.title;
    const intentMsg: Activity = {
      seq: -1, // sorts/leads before any real step (real seq ≥ 0)
      worker: items[0]?.worker ?? active.id, // reuse the lane so no worker chips appear
      ts: active.last_activity || "",
      kind: "intent", // LLM-generated objective — rendered as a distinct (non-human) bubble
      summary: intentTitle,
      source_task_id: active.source_task_id,
      inherited: active.inherited,
    };
    return [intentMsg, ...items];
  }, [
    isMain,
    isPlanner,
    isSystem,
    isExpert,
    expertItems,
    activeState,
    active.id,
    active.title,
    active.last_activity,
    active.source_task_id,
    active.inherited,
    sessionMeta,
  ]);

  // seq of this session's most-recent TodoWrite call — for the Todo popover.
  const latestTodoSeq = React.useMemo(() => {
    for (let i = activity.length - 1; i >= 0; i--) {
      const a = activity[i];
      if (a.kind === "tool_use" && a.tool === "TodoWrite") return a.seq;
    }
    return null;
  }, [activity]);

  // Persisted result totals come from the backend's full activity history. Only
  // the latest unfinished usage frame is added client-side, so partial history
  // pages cannot undercount completed runs or double-count the active one.
  const tokenForSession = React.useCallback(
    (key: string): TokenTotal => {
      const saved = sessionTokens[key];
      const total: TokenTotal = {
        input_tokens: saved?.input_tokens ?? 0,
        output_tokens: saved?.output_tokens ?? 0,
        cache_read_tokens: saved?.cache_read_tokens ?? 0,
        cache_write_tokens: saved?.cache_write_tokens ?? 0,
      };
      const items = store[key]?.items ?? [];
      for (let index = items.length - 1; index >= 0; index--) {
        const item = items[index];
        if (item.kind === "result") break;
        if (item.kind !== "usage") continue;
        total.input_tokens += item.input_tokens ?? 0;
        total.output_tokens += item.output_tokens ?? 0;
        total.cache_read_tokens += item.cache_read_tokens ?? 0;
        total.cache_write_tokens += item.cache_write_tokens ?? 0;
        break;
      }
      return total;
    },
    [sessionTokens, store],
  );

  const activeTokens = tokenForSession(activeKey);
  const tokenTotal = {
    i: activeTokens.input_tokens,
    o: activeTokens.output_tokens,
    cr: activeTokens.cache_read_tokens,
    any:
      activeTokens.input_tokens +
        activeTokens.output_tokens +
        activeTokens.cache_read_tokens +
        activeTokens.cache_write_tokens >
      0,
  };

  // Run duration = span from this session's first step to its last (for a live
  // session, "now" so it ticks up — the 1.5s setTick above re-renders it).
  const runDuration = React.useMemo(() => {
    let min = Infinity,
      max = 0;
    for (const a of activity) {
      const t = Date.parse(a.ts);
      if (!Number.isFinite(t)) continue;
      if (t < min) min = t;
      if (t > max) max = t;
    }
    if (!Number.isFinite(min) || max === 0) return null;
    const end = active.live ? Date.now() : max;
    return Math.max(0, end - min);
  }, [activity, active.live]);

  // ---- transcript auto-scroll (open → bottom; stick to bottom unless scrolled up) ----
  const contentRef = React.useRef<HTMLDivElement | null>(null);
  // 程序化贴底本身也会触发 scroll 事件。内容还在布局/懒加载撑高时，滚动监听若把这
  // 次事件当成“用户往上滚”，就会把 atBottomRef 翻成 false，后面的 ResizeObserver
  // 便不再补滚——表现就是“有时候点进去停在中间”。用计数记录正在进行的贴底次数，
  // 期间忽略 scroll 事件（重叠的多次贴底不会提前清零）。
  const pinningRef = React.useRef(0);
  const viewport = React.useCallback(
    () => (contentRef.current?.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null) ?? null,
    [],
  );
  const pinToBottom = React.useCallback(() => {
    const vp = viewport();
    if (!vp) return;
    pinningRef.current += 1;
    vp.scrollTop = vp.scrollHeight;
    // 两帧：scroll 事件在本次任务内派发；懒加载的 Markdown/图片可能到下一帧
    // 布局后才真正撑高，等它稳定再允许用户滚动改写 pinned 状态。
    requestAnimationFrame(() => {
      requestAnimationFrame(() => {
        pinningRef.current = Math.max(0, pinningRef.current - 1);
      });
    });
  }, [viewport]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally rebinds the scroll listener.
  React.useEffect(() => {
    const vp = viewport();
    if (!vp) return;
    const onScroll = () => {
      if (approvalFocus.state && !focusHistory.ready) return;
      if (pinningRef.current > 0) return; // 自己发起的贴底，不是用户上滚
      atBottomRef.current = vp.scrollTop + vp.clientHeight >= vp.scrollHeight - 60;
      if (vp.scrollTop <= 80) loadEarlier(activeKeyRef.current, viewport); // near top → older page
    };
    vp.addEventListener("scroll", onScroll, { passive: true });
    return () => vp.removeEventListener("scroll", onScroll);
  }, [viewport, activeId, loadEarlier, approvalFocus.state, focusHistory.ready]);
  // open/switch a session → jump to the latest (bottom)
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally scrolls a newly selected session.
  React.useLayoutEffect(() => {
    if (approvalFocus.state) return;
    atBottomRef.current = true;
    pinToBottom();
    // 首帧贴底可能发生在会话内容还没挂载/还没完成布局的时候（当前帧可能仍是
    // loading 分支），下一帧再补一次；之后由 ResizeObserver 接管后续撑高。
    const raf = requestAnimationFrame(pinToBottom);
    return () => cancelAnimationFrame(raf);
  }, [activeId, viewport, approvalFocus.state, pinToBottom]);
  // new activity → stick to bottom only if the user is already pinned there
  // biome-ignore lint/correctness/useExhaustiveDependencies: activity growth intentionally drives live-edge scrolling.
  React.useLayoutEffect(() => {
    if (approvalFocus.state || !atBottomRef.current) return;
    pinToBottom();
  }, [activity, viewport, approvalFocus.state, pinToBottom]);
  // Lazy detail loads (AnswerBlock / ToolBlock / Markdown) grow the content AFTER the
  // activity array settles, WITHOUT changing its reference — so the layout effects
  // above never re-fire and a freshly opened session would leave its last message
  // scrolled partly off-screen (the final answer expands from a one-line summary to
  // full markdown below the fold). A ResizeObserver re-pins to the bottom on any
  // height change while the user is still at the bottom, so opening the main agent
  // lands on the last message fully shown. contentRef's div is always mounted, so the
  // observer catches the transcript mounting + each detail expanding.
  // biome-ignore lint/correctness/useExhaustiveDependencies: activeId intentionally rebinds the observer to the new session's content.
  React.useEffect(() => {
    const el = contentRef.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      if (approvalFocus.state || !atBottomRef.current) return;
      pinToBottom();
    });
    ro.observe(el);
    return () => ro.disconnect();
  }, [activeId, viewport, approvalFocus.state, pinToBottom]);

  function stop() {
    if (stopping) return;
    setStopping(true);
    void api.stopChat(taskId).finally(() => setStopping(false));
  }

  function send() {
    const text = input.trim();
    const atts = attachments;
    if (side.handleCommand(text, () => setInput(""))) return;
    if ((!text && atts.length === 0) || sending || mainBusy) return;
    // No optimistic echo: the backend persists+broadcasts the human turn before it
    // returns, so it streams back over SSE (worker="mainagent") with its real DB
    // seq — the transcript renders it from server data like every other step. Clear
    // the composer eagerly for responsiveness; restore it if the send fails.
    setInput("");
    setAttachments([]);
    setSending(true);
    chatStatusRequestRef.current++;
    api
      .chat(text, taskId, atts.length > 0 ? atts : undefined, active.seg ?? 0)
      .then(({ mode }) => {
        chatStatusRequestRef.current++;
        setMainChatRunning(mode === "llm");
      })
      .catch((e) => {
        setInput(text); // restore so the user doesn't lose their text / attachments
        setAttachments(atts);
        toast.error(`发送失败：${(e as Error).message || "请稍后重试"}`);
      })
      .finally(() => setSending(false));
  }

  // 撤回主 Agent 会话的最后一条消息：后端删掉它和其后的回答/工具步骤并截断
  // transcript，这里把正文填回输入框、把会话标记为不忙。
  const [taskRewinding, setTaskRewinding] = React.useState(false);
  function handleTaskRewind() {
    if (mainBusy || taskRewinding) return;
    setTaskRewinding(true);
    api
      .taskChatRewind(taskId, active.seg ?? 0)
      .then((r) => {
        setInput(r.message ?? "");
        setAttachments((r.attachments as ChatAttachment[] | undefined) ?? []);
        chatStatusRequestRef.current++;
        setMainChatRunning(false);
        // 立刻把这一段的已加载消息截断到 seq_from 之前。不这么做的话气泡还挂着，
        // 要刷新页面重新拉一次才消失 —— 后端已经删了，界面却是旧的。
        // earliestSeq 同步收敛，否则"向上加载更早"会以已被删掉的位置为锚点。
        const key = mainSessionKey(r.seg);
        patchStore(key, (st2) => {
          const kept = st2.items.filter((m) => m.seq < r.seq_from);
          return {
            ...st2,
            items: kept,
            earliestSeq: kept.length > 0 ? kept[0].seq : 0,
            hasMore: kept.length > 0 ? st2.hasMore : false,
            unread: 0,
          };
        });
        toast.success(`已撤回 1 轮（清掉 ${r.deleted} 条执行记录）`);
      })
      .catch((e) => {
        toast.error(`撤回失败：${(e as Error).message || "请稍后重试"}`);
      })
      .finally(() => setTaskRewinding(false));
  }

  function sendWorkerChat() {
    const intentId = active.intent_id;
    const message = workerMessage.trim();
    if (side.handleCommand(message, () => setWorkerMessage(""))) return;
    if (!intentId || active.inherited || active.status !== "paused" || workerMessageSending || !message) return;
    if (workerMessageCharCount(message) > MAX_WORKER_MESSAGE_CHARS) {
      toast.error(`消息不能超过 ${MAX_WORKER_MESSAGE_CHARS} 个字符`);
      return;
    }
    const requestId = workerMessageRequestId || newWorkerMessageRequestID();
    if (!workerMessageRequestId) setWorkerMessageRequestId(requestId);
    setWorkerMessageSending(true);
    api
      .sendWorkerMessage(taskId, intentId, message, requestId)
      .then((result) => {
        // The server records the user turn and streams the run over SSE, so there is
        // no optimistic insert: the message and the continuation arrive live.
        patchIntentState(intentId, result.state);
        setWorkerMessage("");
        setWorkerMessageRequestId("");
        toast.success(`消息已发送给 Worker #${intentId}，已立即继续执行`);
      })
      .catch((error) => {
        toast.error(`发送失败：${(error as Error).message || "请稍后重试"}`);
      })
      .finally(() => setWorkerMessageSending(false));
  }

  const mainLoaded = !!store[currentMainKey]?.loaded;
  // 发送键位由系统设置决定（localStorage），默认 Enter 发送。
  const sendMode = useChatSendMode();
  // What the transcript pane should show for the active session.
  const showLoader = !activeState || (activeState.loading && !activeState.loaded);
  const resolutionForSession = (session: Session): TaskLLMResolution | undefined => {
    if (!llmResolutions || session.inherited || session.role === "system") return undefined;
    // 专家的模型解析归会话自己（对话页用它自己的 profile），这里不拿 worker 的顶替。
    if (session.role === "expert") return undefined;
    if (session.role === "mainagent") return llmResolutions.mainagent;
    if (session.role === "planner") return llmResolutions.planner;
    return llmResolutions.worker;
  };
  const activeResolution = resolutionForSession(active);
  const activeAssets =
    active.role === "worker" && active.intent_id ? intentAssetsByID.get(active.intent_id) : undefined;

  return (
    <TooltipProvider delayDuration={300}>
      {/* 高度预留：页面头部（标题行 + 目标 + Tabs ≈ 7.5rem）+ 内容内边距。手机端 p-4、
        桌面端 lg:p-6，且桌面还要留出滚动余量，所以两档分别预留 10rem / 13rem —— 手机端
        沿用 13rem 会白白吃掉 3rem 的记录高度。 */}
      <div
        className={cn(
          "grid h-[calc(100svh-10rem)] min-h-0 grid-cols-1 gap-4",
          listOpen ? "grid-rows-[minmax(0,40svh)_minmax(0,1fr)]" : "grid-rows-[auto_minmax(0,1fr)]",
          "lg:h-[calc(100svh-13rem)] lg:grid-cols-[18rem_1fr] lg:grid-rows-[minmax(0,1fr)]",
        )}
      >
        {/* Left: session list */}
        <div className="flex min-h-0 flex-col overflow-hidden rounded-lg border bg-card">
          <div className="border-b px-3 py-2">
            <div className="flex items-center justify-between gap-2">
              <button
                type="button"
                onClick={() => setListOpen((open) => !open)}
                aria-expanded={listOpen}
                aria-controls="session-list-panel"
                className="flex min-w-0 flex-1 items-center gap-1 text-left text-xs font-medium text-muted-foreground lg:pointer-events-none"
              >
                <ChevronDownIcon
                  className={cn("size-3.5 shrink-0 transition-transform lg:hidden", !listOpen && "-rotate-90")}
                />
                <span className="shrink-0">会话列表</span>
                {!listOpen && (
                  <>
                    <span className="min-w-0 truncate text-foreground lg:hidden" title={activeDisplayTitle}>
                      · {activeDisplayTitle}
                    </span>
                    {hiddenUnread > 0 && (
                      <span className="inline-flex min-w-4 shrink-0 items-center justify-center rounded-full bg-blue-500/15 px-1 text-[10px] font-medium tabular-nums text-blue-600 lg:hidden dark:text-foreground/75">
                        {hiddenUnread > 99 ? "99+" : hiddenUnread}
                      </span>
                    )}
                  </>
                )}
              </button>
              {!MOCK && (
                <span
                  className={cn(
                    "inline-flex items-center gap-1 text-[10px]",
                    sseLive ? "text-emerald-500" : "text-amber-500",
                  )}
                  title={sseLive ? "实时连接正常" : "实时连接中断，正在自动重连（历史仍可见）"}
                >
                  {sseLive ? (
                    <>
                      <span className="size-1 animate-pulse rounded-full bg-emerald-500" />
                      实时
                    </>
                  ) : (
                    <>
                      <WifiOffIcon className="size-3" />
                      重连中
                    </>
                  )}
                </span>
              )}
            </div>
            {taskTokens && (
              <Tooltip>
                <TooltipTrigger asChild>
                  <div className="mt-2 flex min-w-0 flex-wrap items-center gap-1 text-xs text-muted-foreground">
                    <span>任务总计</span>
                    <span>·</span>
                    <TokenMetrics
                      input={taskTokens.input_tokens}
                      cache={taskTokens.cache_read_tokens}
                      output={taskTokens.output_tokens}
                    />
                  </div>
                </TooltipTrigger>
                <TooltipContent>
                  输入 {taskTokens.input_tokens.toLocaleString()} · 输出 {taskTokens.output_tokens.toLocaleString()} ·
                  缓存读取 {taskTokens.cache_read_tokens.toLocaleString()} · 缓存写入{" "}
                  {taskTokens.cache_write_tokens.toLocaleString()}
                </TooltipContent>
              </Tooltip>
            )}
          </div>
          <ScrollArea
            id="session-list-panel"
            type="auto"
            className={cn(
              "min-h-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!",
              !listOpen && "max-lg:hidden",
            )}
          >
            <div className="flex w-full flex-col gap-3 p-2">
              {(["mainagent", "planner", "system", "worker", "expert"] as const).map((role) => {
                const items = grouped[role];
                if (!items.length) return null;
                const Meta = roleMeta[role];
                return (
                  <div key={role} className="flex flex-col gap-0.5">
                    {role === "expert" ? (
                      <button
                        type="button"
                        onClick={() => setExpertFolded((v) => !v)}
                        title={expertFolded ? "展开专家" : "折叠专家"}
                        className="flex items-center gap-1.5 rounded px-2 py-1 text-left text-xs font-medium text-muted-foreground hover:bg-accent/50"
                      >
                        <ChevronDownIcon
                          className={cn("size-3.5 shrink-0 transition-transform", expertFolded && "-rotate-90")}
                        />
                        <Meta.icon className="size-3.5 shrink-0" style={{ color: Meta.color }} />
                        {Meta.label}
                        <span className="ml-auto shrink-0 tabular-nums">
                          {expertRuns.length} 条
                          {expertRunning > 0 && <span className="ml-1 text-blue-500">{expertRunning} 运行中</span>}
                        </span>
                      </button>
                    ) : (
                      <div className="flex items-center gap-1.5 px-2 py-1 text-xs font-medium text-muted-foreground">
                        <Meta.icon className="size-3.5" style={{ color: Meta.color }} />
                        {Meta.label}
                        {role === "mainagent" && (
                          <button
                            type="button"
                            onClick={() => setConfirmNewMain(true)}
                            disabled={creatingMain}
                            title="新建主 Agent 会话（清空上下文，任务状态保留）"
                            aria-label="新建主 Agent 会话"
                            className="ml-auto flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] text-muted-foreground hover:bg-accent/60 hover:text-foreground disabled:opacity-50"
                          >
                            {creatingMain ? (
                              <Loader2Icon className="size-3.5 animate-spin" />
                            ) : (
                              <PlusIcon className="size-3.5" />
                            )}
                            新建
                          </button>
                        )}
                      </div>
                    )}
                    {role === "expert"
                      ? !expertFolded &&
                        expertGroups.map((g) => {
                          // 默认：有在跑的就展开（在跑的必须看得见），否则折叠；点过以用户为准。
                          const open = expertGroupOpen[g.key] ?? g.running > 0;
                          return (
                            <div key={g.key} className="flex flex-col gap-0.5">
                              <button
                                type="button"
                                onClick={() => setExpertGroupOpen((prev) => ({ ...prev, [g.key]: !open }))}
                                title={`${g.name}：${g.runs.length} 次运行${open ? "（点击折叠）" : "（点击展开）"}`}
                                className="flex items-center gap-1.5 rounded px-2 py-1 pl-5 text-left text-xs text-muted-foreground hover:bg-accent/50"
                              >
                                <ChevronDownIcon
                                  className={cn("size-3 shrink-0 transition-transform", !open && "-rotate-90")}
                                />
                                <span className="min-w-0 truncate">{g.name}</span>
                                {g.running > 0 && (
                                  <Loader2Icon className="size-3 shrink-0 animate-spin text-blue-500" />
                                )}
                                <span className="ml-auto shrink-0 tabular-nums">{g.runs.length}</span>
                              </button>
                              {open &&
                                g.runs.map((r) => (
                                  <SessionItem
                                    key={`expert:${r.id}`}
                                    s={expertToSession(r)}
                                    active={`expert:${r.id}` === activeId}
                                    // 组头已经写着哪位专家，行上只留触发说明（悬停看全称）。
                                    displayTitle={r.title}
                                    hasPending={false}
                                    unread={undefined}
                                    onClick={() => {
                                      approvalFocus.close();
                                      setActiveId(`expert:${r.id}`);
                                      setListOpen(false); // 手机端选完即收起，把高度还给会话记录
                                      setWorkerMessage("");
                                      setWorkerMessageRequestId("");
                                    }}
                                  />
                                ))}
                            </div>
                          );
                        })
                      : items.map((s) => {
                          const meta = s.role === "worker" ? sessionMeta.get(s.id) : undefined;
                          return (
                            <SessionItem
                              key={s.id}
                              s={s}
                              active={s.id === activeId}
                              displayTitle={meta?.title ?? s.title}
                              hasPending={hasPendingForSession(s)}
                              unread={store[keyForSession(s)]?.unread}
                              onClick={() => {
                                approvalFocus.close();
                                setActiveId(s.id);
                                setListOpen(false); // 手机端选完即收起，把高度还给会话记录
                                setWorkerMessage("");
                                setWorkerMessageRequestId("");
                              }}
                              controlling={controllingIntent === s.intent_id}
                              deleted={meta?.deleted}
                              onCancel={() => {
                                setCancelIntent(s);
                              }}
                              onRerun={() => void rerunWorker(s)}
                              rerunning={rerunIntentId === s.intent_id}
                              onDelete={
                                s.role === "mainagent" ? () => setDeletingSeg(s.seg ?? 0) : undefined
                              }
                              // 正在这一轮回复里的话先别删：删掉记录后进来的输出会落到已删分段上
                              deleteDisabled={s.seg === currentSeg && mainChatRunning === true}
                            />
                          );
                        })}
                    {role === "worker" && intentsHasMore && (
                      <button
                        type="button"
                        onClick={loadOlderIntents}
                        disabled={loadingOlderIntents}
                        className="mt-0.5 flex items-center justify-center gap-1 rounded-md px-2 py-1 text-xs text-muted-foreground hover:bg-accent/50"
                      >
                        {loadingOlderIntents ? (
                          <Loader2Icon className="size-3.5 animate-spin" />
                        ) : (
                          <RotateCwIcon className="size-3.5" />
                        )}
                        加载更早的 Worker
                      </button>
                    )}
                  </div>
                );
              })}
              {mainLoaded && !workerSessions.length && (
                <div className="px-2 py-1 text-xs text-muted-foreground">暂无运行中的 Worker 会话。</div>
              )}
            </div>
          </ScrollArea>
        </div>

        {/* Right: transcript */}
        <SideQuestionWorkspace
          side={side}
          label={active.role === "worker" ? `Worker #${active.intent_id} · ${activeDisplayTitle}` : activeDisplayTitle}
        >
          <div className="flex min-h-0 flex-1 min-w-0 flex-col overflow-hidden rounded-lg border bg-card">
            <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 border-b px-3 py-2 sm:px-4 sm:py-2.5">
              {(() => {
                const isWorker = active.role === "worker";
                const meta = isWorker ? sessionMeta.get(active.id) : undefined;
                // Worker: the intent moved into the transcript as a message, so the
                // header shows a stable generic label (intent JSON stays on hover).
                const title = isWorker ? "Worker 执行会话" : active.title;
                const titleEl = <span className="min-w-0 truncate text-sm font-medium">{title}</span>;
                return meta?.json ? (
                  <Tooltip>
                    <TooltipTrigger asChild>{titleEl}</TooltipTrigger>
                    <TooltipContent side="bottom" align="start" className="max-h-80 max-w-sm overflow-auto p-0">
                      <pre className="p-2 text-[10px] leading-relaxed">{JSON.stringify(meta.json, null, 2)}</pre>
                    </TooltipContent>
                  </Tooltip>
                ) : (
                  titleEl
                );
              })()}
              <SideQuestionButton side={side} />
              {activeResolution && (
                <SessionModelBadge
                  taskId={taskId}
                  role={active.role}
                  resolution={activeResolution}
                  profiles={llmProfileList}
                  onChanged={reloadLLMResolution}
                />
              )}
              {activeAssets && activeAssets.length > 0 && <WorkerAssetBadge assets={activeAssets} />}
              {active.inherited && active.source_task_id && (
                <Badge variant="outline">来源任务 #{active.source_task_id} · 只读历史</Badge>
              )}
              {active.live && (
                <span className="inline-flex items-center gap-1 rounded bg-emerald-500/15 px-1.5 py-0.5 text-[10px] font-medium text-emerald-600 dark:text-emerald-400">
                  <span className="size-1 animate-pulse rounded-full bg-emerald-500" />
                  实时
                </span>
              )}
              {isExpert && (
                <>
                  <Badge variant="outline" className="shrink-0 font-normal">
                    触发式专家 · 只读
                  </Badge>
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-6 shrink-0 px-2 text-xs"
                    title="在对话页打开这条会话，可以继续追问"
                    onClick={() => router.push(`/chat?c=${activeExpertID}`)}
                  >
                    去对话页
                  </Button>
                </>
              )}
              {activeState?.hasMore && (
                <span className="text-[10px] text-muted-foreground" title="向上滚动加载更早历史">
                  ↑ 更早历史
                </span>
              )}
              <div className="ml-auto flex min-w-0 max-w-full items-center justify-end gap-x-3 gap-y-1 text-xs text-muted-foreground max-sm:w-full max-sm:flex-wrap">
                {tokenTotal.any && (
                  <Tooltip>
                    {/* 手机端用短标签（入/缓/出）：长标签会把这一行撑成两行，进一步压缩记录区。 */}
                    <TooltipTrigger asChild>
                      <span className="inline-flex min-w-0 items-center">
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          labels="short"
                          className="sm:hidden"
                        />
                        <TokenMetrics
                          input={tokenTotal.i}
                          cache={tokenTotal.cr}
                          output={tokenTotal.o}
                          labels="long"
                          className="max-sm:hidden"
                        />
                      </span>
                    </TooltipTrigger>
                    <TooltipContent>
                      输入 {activeTokens.input_tokens.toLocaleString()} · 输出{" "}
                      {activeTokens.output_tokens.toLocaleString()} · 缓存读取{" "}
                      {activeTokens.cache_read_tokens.toLocaleString()} · 缓存写入{" "}
                      {activeTokens.cache_write_tokens.toLocaleString()}
                    </TooltipContent>
                  </Tooltip>
                )}
                {runDuration != null && (
                  <span className="inline-flex items-center gap-1" title="运行时长（首步 → 末步）">
                    <ClockIcon className="size-3" />
                    {fmtDuration(runDuration)}
                  </span>
                )}
                {isMain && <span>可交互</span>}
              </div>
            </div>
            {(() => {
              const dm = active.role === "worker" ? sessionMeta.get(active.id) : undefined;
              if (!dm?.deleted) return null;
              return (
                <div className="flex items-start gap-2 border-b border-destructive/30 bg-destructive/5 px-4 py-2.5 text-xs">
                  <Trash2Icon className="mt-0.5 size-3.5 shrink-0 text-destructive" />
                  <div className="min-w-0">
                    <span className="font-medium text-destructive">此意图已被用户删除</span>
                    <span className="text-muted-foreground">
                      （已停止执行，规划者已收到通知；意图与产出保留，可在下方查看历史）
                    </span>
                    {dm.deleteReason && (
                      <p className="mt-1 break-words text-foreground">
                        <span className="text-muted-foreground">删除原因：</span>
                        {dm.deleteReason}
                      </p>
                    )}
                  </div>
                </div>
              );
            })()}
            <ApprovalExecutionFocus
              focus={{
                ...approvalFocus,
                close: () => {
                  setActiveId(activeId);
                  approvalFocus.close();
                },
              }}
              history={focusHistory}
            />
            {/* Force Radix's internal viewport wrapper (display:table, sizes to content)
            to block so wide/unbreakable steps (long commands, code, URLs) can't blow
            out the width and defeat the truncation below — the transcript wraps to
            the panel instead of overflowing horizontally. */}
            <ScrollArea type="auto" className="min-h-0 min-w-0 flex-1 [&_[data-slot=scroll-area-viewport]>div]:block!">
              <div className="min-w-0 max-w-full p-4" ref={contentRef}>
                {activeState?.loadingMore && (
                  <div className="flex items-center justify-center gap-2 pb-2 text-xs text-muted-foreground">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    加载更早历史…
                  </div>
                )}
                {isExpert ? (
                  // 专家会话自成一路（会话消息接口），优先级最高：绝不落到 SSE store 的
                  // 加载/错误分支上——那套按 "expert:N" 请求任务活动流只会失败（bad session）。
                  expertLoading && !expertItems.length ? (
                    <div className="flex items-center gap-2 pl-9 text-xs text-muted-foreground">
                      <Loader2Icon className="size-3.5 animate-spin" />
                      加载专家会话…
                    </div>
                  ) : expertError && !expertItems.length ? (
                    <div className="flex items-center gap-2 pl-9 text-xs text-red-500">
                      <CircleXIcon className="size-3.5" />
                      加载失败：{expertError}
                      <Button
                        size="sm"
                        variant="ghost"
                        className="h-6 px-2 text-xs"
                        onClick={() => setExpertReload((n) => n + 1)}
                      >
                        重试
                      </Button>
                    </div>
                  ) : expertItems.length ? (
                    <Transcript
                      activity={expertItems}
                      live={active.live}
                      taskId={taskId}
                      chat
                      fetchDetail={(seq: number) => api.conversationMsgDetail(activeExpertID, seq)}
                      focusedSeq={focusHistory.ready ? approvalFocus.state?.source?.seq : undefined}
                    />
                  ) : (
                    <div className="pl-9 text-xs text-muted-foreground">这次专家运行还没有产出记录。</div>
                  )
                ) : showLoader ? (
                  <div className="flex items-center gap-2 pl-9 text-xs text-muted-foreground">
                    <Loader2Icon className="size-3.5 animate-spin" />
                    加载活动流…
                  </div>
                ) : activeState?.error ? (
                  <div className="flex items-center gap-2 pl-9 text-xs text-red-500">
                    <CircleXIcon className="size-3.5" />
                    加载失败：{activeState.error}
                    <Button
                      size="sm"
                      variant="ghost"
                      className="h-6 px-2 text-xs"
                      onClick={() => loadSession(activeKey)}
                    >
                      重试
                    </Button>
                  </div>
                ) : activity.length ? (
                  <Transcript
                    activity={activity}
                    live={active.live}
                    taskId={taskId}
                    chat={isMain}
                    focusedSeq={focusHistory.ready ? approvalFocus.state?.source?.seq : undefined}
                  />
                ) : (
                  isMain ? (
                    <div className="mx-auto flex max-w-md flex-col items-center gap-4 py-10 text-center">
                      <div className="flex size-10 items-center justify-center rounded-full border bg-card">
                        <BotIcon className="size-4 text-muted-foreground" />
                      </div>
                      <div className="space-y-1.5">
                        <p className="text-sm font-medium">还没有对话</p>
                        <p className="text-xs leading-relaxed text-muted-foreground">
                          在下方输入框直接说话，主 Agent 会接着往下推；也可以让它解释某一步为什么这么走。
                        </p>
                      </div>
                      <div className="flex flex-wrap justify-center gap-2">
                        {[
                          "先做侦察，把资产面铺开",
                          "解释一下当前攻击链走到哪了",
                          "有哪些高置信度漏洞可以直接复现",
                        ].map((hint) => (
                          <button
                            key={hint}
                            type="button"
                            onClick={() => setInput(hint)}
                            className="rounded-full border bg-card px-3 py-1.5 text-[11px] text-muted-foreground transition-colors hover:border-foreground/20 hover:text-foreground"
                          >
                            {hint}
                          </button>
                        ))}
                      </div>
                    </div>
                  ) : (
                    <div className="pl-9 text-xs text-muted-foreground">暂无活动记录。</div>
                  )
                )}
              </div>
            </ScrollArea>
            {isMain ? (
              <div
                className="border-t p-3"
                onPaste={(e) => {
                  const files = screenshotFiles(e);
                  if (files.length === 0) return;
                  e.preventDefault();
                  void pickFiles(files);
                }}
              >
                {attachments.length > 0 && (
                  <div className="mb-2 flex flex-wrap gap-1.5">
                    {attachments.map((a) => (
                      <div
                        key={a.path}
                        className="flex items-center gap-1.5 rounded-md border bg-muted/50 px-2 py-1 text-xs"
                        title={a.path}
                      >
                        <PaperclipIcon className="size-3 shrink-0 text-primary" />
                        <span className="max-w-[160px] truncate">{a.name}</span>
                        <span className="text-muted-foreground">{fmtBytes(a.size)}</span>
                        <button
                          type="button"
                          className="ml-0.5 text-muted-foreground hover:text-foreground"
                          onClick={() => setAttachments((p) => p.filter((x) => x.path !== a.path))}
                          title="移除"
                        >
                          <XIcon className="size-3" />
                        </button>
                      </div>
                    ))}
                  </div>
                )}
                <input
                  ref={fileInputRef}
                  type="file"
                  multiple
                  className="hidden"
                  onChange={(e) => void pickFiles(e.target.files)}
                />
                <InputGroup className="min-h-9 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    aria-label="给主 Agent 发消息"
                    placeholder={
                      mainBusy ? "主 Agent 正在运行，可输入 /btw 提问…" : "给主 Agent 发消息，@ 引用漏洞、资产等…"
                    }
                    value={input}
                    disabled={sending}
                    onValueChange={setInput}
                    onKeyDown={(e) => {
                      if (!shouldSubmitOnKey(e, sendMode)) return;
                      e.preventDefault();
                      send();
                    }}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <InputGroupButton
                      size="icon-xs"
                      variant="ghost"
                      onClick={() => fileInputRef.current?.click()}
                      disabled={mainBusy || uploading}
                      title="上传文件"
                      aria-label="上传文件"
                    >
                      {uploading ? <Loader2Icon className="animate-spin" /> : <PaperclipIcon />}
                    </InputGroupButton>
                    {mainBusy && isBtwCommand(input) && (
                      <InputGroupButton size="icon-xs" onClick={send} aria-label="发送旁路问题">
                        <ArrowUpIcon />
                      </InputGroupButton>
                    )}
                    <div className="ml-auto flex items-center gap-1">
                      {/* 撤回：删掉最后一条消息及其后的回答，正文填回输入框 */}
                      <InputGroupButton
                        size="icon-xs"
                        variant="ghost"
                        onClick={handleTaskRewind}
                        disabled={mainBusy || taskRewinding}
                        title="撤回最后一条消息：把它和主 Agent 的回答一起删掉，正文填回输入框"
                        aria-label="撤回上一条"
                      >
                        <CornerUpLeftIcon />
                      </InputGroupButton>
                    {mainBusy ? (
                      <InputGroupButton
                        size="icon-xs"
                        variant="destructive"
                        onClick={stop}
                        disabled={stopping}
                        title="停止当前执行"
                        aria-label="停止当前执行"
                      >
                        {stopping ? <Loader2Icon className="animate-spin" /> : <SquareIcon />}
                      </InputGroupButton>
                    ) : (
                      <InputGroupButton
                        size="icon-xs"
                        variant="default"
                        onClick={send}
                        disabled={(!input.trim() && attachments.length === 0) || sending}
                        title="发送消息"
                        aria-label="发送消息"
                      >
                        {sending ? <Loader2Icon className="animate-spin" /> : <ArrowUpIcon />}
                      </InputGroupButton>
                    )}
                    </div>
                  </InputGroupAddon>
                </InputGroup>
              </div>
            ) : active.role === "worker" &&
              !active.inherited &&
              (active.status === "running" || active.status === "paused") ? (
              <div className="border-t p-3">
                <InputGroup className="min-h-9 has-disabled:opacity-100">
                  <MentionTextarea
                    inputGroup
                    rows={1}
                    aria-label={`给 Worker #${active.intent_id} 发消息`}
                    placeholder={`给 Worker #${active.intent_id} 发消息，@ 引用记录，调整执行方向…`}
                    value={workerMessage}
                    onValueChange={(value) => {
                      setWorkerMessage(value);
                      setWorkerMessageRequestId("");
                    }}
                    onKeyDown={(event) => {
                      if (!shouldSubmitOnKey(event, sendMode)) return;
                      event.preventDefault();
                      sendWorkerChat();
                    }}
                    disabled={workerMessageSending}
                    aria-invalid={workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS}
                    className="max-h-36 min-h-9 overflow-y-auto"
                  />
                  <InputGroupAddon align="block-end">
                    <span
                      className={cn(
                        "px-1 text-[10px] tabular-nums text-muted-foreground",
                        workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS && "text-destructive",
                      )}
                    >
                      {workerMessageCharCount(workerMessage)}/{MAX_WORKER_MESSAGE_CHARS}
                    </span>
                    {active.status === "running" && isBtwCommand(workerMessage) && (
                      <InputGroupButton size="icon-xs" onClick={sendWorkerChat} aria-label="发送旁路问题">
                        <ArrowUpIcon />
                      </InputGroupButton>
                    )}
                    {active.status === "running" ? (
                      <InputGroupButton
                        className="ml-auto"
                        size="icon-xs"
                        variant="destructive"
                        onClick={() => void controlWorker(active, "pause")}
                        disabled={controllingIntent === active.intent_id}
                        title="暂停当前 Worker"
                        aria-label="暂停当前 Worker"
                      >
                        {controllingIntent === active.intent_id ? (
                          <Loader2Icon className="animate-spin" />
                        ) : (
                          <SquareIcon />
                        )}
                      </InputGroupButton>
                    ) : (
                      <>
                        <InputGroupButton
                          className="ml-auto"
                          size="xs"
                          variant="ghost"
                          onClick={() => void controlWorker(active, "resume")}
                          disabled={controllingIntent === active.intent_id || workerMessageSending}
                          title="不发消息，直接继续执行"
                          aria-label="直接继续执行"
                        >
                          {controllingIntent === active.intent_id ? (
                            <Loader2Icon className="animate-spin" />
                          ) : (
                            "直接继续"
                          )}
                        </InputGroupButton>
                        <InputGroupButton
                          size="icon-xs"
                          variant="default"
                          onClick={sendWorkerChat}
                          disabled={
                            workerMessageSending ||
                            !workerMessage.trim() ||
                            workerMessageCharCount(workerMessage) > MAX_WORKER_MESSAGE_CHARS
                          }
                          title="发送消息"
                          aria-label="发送消息"
                        >
                          {workerMessageSending ? <Spinner /> : <ArrowUpIcon />}
                        </InputGroupButton>
                      </>
                    )}
                  </InputGroupAddon>
                </InputGroup>
              </div>
            ) : isExpert ? (
              // 专家运行只读：不发消息也不挂 Todo 弹层（它的 seq 是会话活动 id，
              // 任务活动的 detail 接口取不到）。追问请走头部「去对话页」。
              <div className="flex items-center border-t px-4 py-2 text-[11px] text-muted-foreground">
                触发式专家运行 · 只读记录
              </div>
            ) : (
              <div className="flex items-center border-t px-4 py-2">
                <TodoPopover
                  seq={latestTodoSeq}
                  fetchDetail={(seq) => api.activityDetail(seq, taskId).then((r) => r.detail ?? "")}
                />
              </div>
            )}
          </div>
        </SideQuestionWorkspace>
        <AlertDialog
          open={cancelIntent !== null}
          onOpenChange={(open) => {
            if (!open) {
              setCancelIntent(null);
              setCancelReason("");
              setDeleteMode("soft");
            }
          }}
        >
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>删除 Worker #{cancelIntent?.intent_id}？</AlertDialogTitle>
              <AlertDialogDescription className="break-words whitespace-normal">
                {deleteMode === "hard" ? (
                  <>
                    <strong>真删除</strong>会物理移除该意图，以及<strong>仅由它支撑</strong>
                    的下游节点（级联到叶子，避免留下孤立数据）；共享节点、目标和任务根事实会保留。
                    <strong>此操作不可恢复。</strong>规划者会收到删除通知并据此重新规划。
                  </>
                ) : (
                  <>
                    <strong>假删除</strong>会把该意图置为「已删除」并记录删除原因，意图节点、执行记录、
                    已登记的事实和漏洞<strong>都会保留</strong>。规划者会收到「该意图由用户删除 + 原因」并据此重新规划。
                  </>
                )}
              </AlertDialogDescription>
            </AlertDialogHeader>
            <div className="grid gap-3 py-1">
              <div className="grid grid-cols-2 gap-2">
                <button
                  type="button"
                  onClick={() => setDeleteMode("soft")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "soft" ? "border-primary bg-primary/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">假删除</div>
                  <div className="text-xs text-muted-foreground">保留数据，可追溯</div>
                </button>
                <button
                  type="button"
                  onClick={() => setDeleteMode("hard")}
                  className={cn(
                    "rounded-md border px-3 py-2 text-left text-sm transition-colors",
                    deleteMode === "hard" ? "border-destructive bg-destructive/5" : "hover:bg-accent",
                  )}
                >
                  <div className="font-medium">真删除</div>
                  <div className="text-xs text-muted-foreground">级联移除，不可恢复</div>
                </button>
              </div>
              <div className="grid gap-2">
                <label htmlFor="cancel-reason" className="text-sm font-medium">
                  删除原因（必填）
                </label>
                <Textarea
                  id="cancel-reason"
                  value={cancelReason}
                  onChange={(e) => setCancelReason(e.target.value)}
                  placeholder="说明为什么删除这条意图，例如：方向判断错误 / 目标已失效 / 与其他意图重复…"
                  rows={3}
                  autoFocus
                />
              </div>
            </div>
            <AlertDialogFooter>
              <AlertDialogCancel>返回</AlertDialogCancel>
              <AlertDialogAction
                variant="destructive"
                disabled={!cancelIntent || controllingIntent !== null || !cancelReason.trim()}
                onClick={() => cancelIntent && void controlWorker(cancelIntent, "cancel", cancelReason, deleteMode)}
              >
                {controllingIntent ? <Loader2Icon className="animate-spin" /> : <Trash2Icon />}
                {deleteMode === "hard" ? "彻底删除" : "确认删除"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>

        <AlertDialog open={confirmNewMain} onOpenChange={(open) => !open && setConfirmNewMain(false)}>
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>开启新会话？</AlertDialogTitle>
              <AlertDialogDescription className="break-words whitespace-normal">
                当前会话会被归档（可随时切回），主 Agent 将以干净的上下文继续。任务的图谱、资产、目标不受影响。
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={creatingMain}>取消</AlertDialogCancel>
              <AlertDialogAction disabled={creatingMain} onClick={() => void createMainSession()}>
                {creatingMain ? "开启中…" : "开启新会话"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>

        <AlertDialog open={deletingSeg != null} onOpenChange={(open) => !open && setDeletingSeg(null)}>
          <AlertDialogContent className="max-w-[min(32rem,calc(100vw-2rem))]">
            <AlertDialogHeader>
              <AlertDialogTitle>
                删除 {deletingSeg != null ? mainSessionTitle(deletingSeg) : "会话"}？
              </AlertDialogTitle>
              <AlertDialogDescription className="break-words whitespace-normal">
                该会话的对话记录会被永久删除，无法恢复。任务的图谱、资产、目标和执行中的意图都不受影响。
                任务最初的会话（会话 #1）不可删除。
              </AlertDialogDescription>
            </AlertDialogHeader>
            <AlertDialogFooter>
              <AlertDialogCancel disabled={deletingMain}>取消</AlertDialogCancel>
              <AlertDialogAction disabled={deletingMain} onClick={() => void deleteMainSession()}>
                {deletingMain ? "删除中…" : "删除会话"}
              </AlertDialogAction>
            </AlertDialogFooter>
          </AlertDialogContent>
        </AlertDialog>
      </div>
    </TooltipProvider>
  );
}
