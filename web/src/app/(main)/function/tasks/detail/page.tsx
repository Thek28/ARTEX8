"use client";

import * as React from "react";

import Link from "next/link";
import { useRouter, useSearchParams } from "next/navigation";

import { ArchiveIcon, ArrowLeftIcon, BrainIcon, CheckIcon, CircleAlertIcon, PauseIcon, PlayIcon } from "lucide-react";
import { toast } from "sonner";

import { StatusBadge } from "@/components/status-badge";
import { cn } from "@/lib/utils";
import { TaskLLMProfileChain } from "@/components/task-llm-profile-chain";
import { TaskRemarkEditor, TaskWorkerCountControl } from "@/components/task-meta-fields";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
} from "@/components/ui/popover";
import { Separator } from "@/components/ui/separator";
import { SidebarTrigger } from "@/components/ui/sidebar";
import { Spinner } from "@/components/ui/spinner";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";

import { TaskResourceBar } from "../_components/task-resource-bar";
import { EgressIpNavbar } from "../../../_components/egress-ip-banner";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import { armorlessGoal } from "@/lib/goal";
import type { LLMProfile, Task } from "@/lib/types";

import { AssetsTab } from "./_tabs/assets-tab";
import { BroadcastTab } from "./_tabs/broadcast-tab";
import { CoverageGraphTab } from "./_tabs/coverage-graph-tab";
import { FindingsTab } from "./_tabs/findings-tab";
import { GraphTab } from "./_tabs/graph-tab";
import { InterceptTab } from "./_tabs/intercept-tab";
import { OverviewTab } from "./_tabs/overview-tab";
import { ReportTab } from "./_tabs/report-tab";
import { RetestsTab } from "./_tabs/retests-tab";
import { SessionsTab } from "./_tabs/sessions-tab";

const TABS = [
  { value: "sessions", label: "会话" },
  { value: "overview", label: "总览" },
  { value: "graph", label: "探索链路" },
  { value: "broadcast", label: "播报板" },
  { value: "findings", label: "发现" },
  { value: "retests", label: "复测" },
  { value: "assets", label: "测试资产" },
  { value: "coverage", label: "资产覆盖图" },
  { value: "intercept", label: "拦截审批" },
  { value: "report", label: "报告" },
];

function taskProfileIDs(task: Task): string[] {
  if (task.llm_profile_ids && task.llm_profile_ids.length > 0) {
    return task.llm_profile_ids.map(String);
  }
  return task.llm_profile_id ? [String(task.llm_profile_id)] : [];
}

// AgentLLMOverridePanel 任务内按 agent 覆盖 LLM 配置。
//
// 用途：同一个任务里 planner 用强模型（判得准）、worker 用便宜模型（跑得多）。
// 留空 = 跟随任务链；改完点保存，从下一次 LLM 调用生效。
const OVERRIDE_AGENTS: { key: string; label: string; hint: string }[] = [
  { key: "planner", label: "规划者", hint: "派意图、判目标" },
  { key: "worker", label: "执行者", hint: "干活主力，调用最密" },
  { key: "exploit", label: "漏洞利用", hint: "把洞变成入口" },
  { key: "verifier", label: "漏洞验证", hint: "判真假" },
  { key: "mainagent", label: "主 Agent", hint: "人机对话" },
];

function AgentLLMOverridePanel({
  profiles,
  overrides,
  onChange,
  armorOverrides,
  onArmorChange,
  disabled,
}: {
  profiles: LLMProfile[];
  overrides: Record<string, number>;
  onChange: (v: Record<string, number>) => void;
  armorOverrides: Record<string, boolean>;
  onArmorChange: (v: Record<string, boolean>) => void;
  disabled?: boolean;
}) {
  // 默认展开：模型覆盖是高频操作（每个任务都要看一眼 planner/worker 用哪个模型），
  // 折叠着每次都要多点一下。想收起仍然可以点标题栏。
  const [expanded, setExpanded] = React.useState(true);
  const activeCount = Object.values(overrides).filter((v) => v > 0).length;

  const set = (key: string, value: string) => {
    const next = { ...overrides };
    if (!value || value === "__inherit__") {
      delete next[key];
    } else {
      next[key] = Number(value);
    }
    onChange(next);
  };

  return (
    <div className="rounded-md border">
      <button
        type="button"
        className="flex w-full items-center justify-between px-3 py-2 text-xs hover:bg-muted/30"
        onClick={() => setExpanded((v) => !v)}
      >
        <span className="flex items-center gap-2">
          <span className="font-medium">按 Agent 覆盖模型</span>
          {activeCount > 0 && (
            <Badge variant="secondary" className="text-[10px]">
              {activeCount} 个已改
            </Badge>
          )}
        </span>
        <span className="text-muted-foreground">{expanded ? "收起" : "展开"}</span>
      </button>

      {expanded && (
        <div className="space-y-2 border-t px-3 py-2.5">
          <p className="text-[11px] leading-relaxed text-muted-foreground/90">
            留空 = 跟随上面的任务配置链。改哪个就只影响那个 agent，从下一次调用生效。
            右侧「破甲」按钮逐 agent 控制是否注入破甲段（跟随 → 开 → 关 循环）。
          </p>
          {OVERRIDE_AGENTS.map((a) => (
            <div key={a.key} className="flex items-center gap-2">
              {/* 用途说明放 tooltip，不再单独占一列 —— 窄弹窗里那列会把字挤断 */}
              <span className="w-[4.5rem] shrink-0 text-xs text-foreground/90" title={a.hint}>
                {a.label}
              </span>
              <Select
                value={overrides[a.key] ? String(overrides[a.key]) : "__inherit__"}
                onValueChange={(v) => set(a.key, v)}
                disabled={disabled}
              >
                <SelectTrigger className="h-7 w-[13.5rem] shrink-0 text-xs" title="模型配置">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="__inherit__">跟随任务配置</SelectItem>
                  {profiles.map((p) => (
                    <SelectItem key={p.id} value={String(p.id)}>
                      {p.name}
                      {p.model ? ` · ${p.model}` : ""}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {/* 破甲三态：跟随（灰）/ 开（绿）/ 关（红）。点击循环切换。 */}
              <button
                type="button"
                disabled={disabled}
                title={
                  armorOverrides[a.key] === true
                    ? "破甲：强制开启（点击改为关闭）"
                    : armorOverrides[a.key] === false
                      ? "破甲：强制关闭（点击恢复跟随）"
                      : "破甲：跟随全局（点击改为开启）"
                }
                onClick={() => {
                  const next = { ...armorOverrides };
                  const cur = armorOverrides[a.key];
                  if (cur === undefined) next[a.key] = true;
                  else if (cur === true) next[a.key] = false;
                  else delete next[a.key];
                  onArmorChange(next);
                }}
                className={cn(
                  "h-7 w-[4.25rem] shrink-0 whitespace-nowrap rounded-md border text-[11px] transition-colors",
                  armorOverrides[a.key] === true &&
                    "border-emerald-600/50 bg-emerald-500/15 text-emerald-600 dark:text-emerald-400",
                  armorOverrides[a.key] === false && "border-red-600/50 bg-red-500/15 text-red-600 dark:text-red-400",
                  armorOverrides[a.key] === undefined && "border-border text-muted-foreground hover:bg-muted/40",
                )}
              >
                {armorOverrides[a.key] === true ? "破甲开" : armorOverrides[a.key] === false ? "破甲关" : "破甲·跟随"}
              </button>
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

function TaskLLMControl({ task, profiles, onUpdated }: { task: Task; profiles: LLMProfile[]; onUpdated: () => void }) {
  const [open, setOpen] = React.useState(false);
  const [profileIDs, setProfileIDs] = React.useState<string[]>(() => taskProfileIDs(task));
  const [activeProfileID, setActiveProfileID] = React.useState(
    task.active_llm_profile_id ? String(task.active_llm_profile_id) : (taskProfileIDs(task)[0] ?? ""),
  );
  const [saving, setSaving] = React.useState(false);
  const popoverContentRef = React.useRef<HTMLDivElement>(null);
  // 任务内按 agent 覆盖：{agentKey: profileID}。空对象 = 全部跟随任务链。
  const [overrides, setOverrides] = React.useState<Record<string, number>>(
    () => task.agent_llm_overrides ?? {},
  );
  // 任务级破甲：null=跟随全局，true/false=强制
  const [armor, setArmor] = React.useState<boolean | null>(task.armor_override ?? null);
  // 逐 agent 破甲覆盖：{agentKey: true/false}，不存在 = 跟随
  const [armorOverrides, setArmorOverrides] = React.useState<Record<string, boolean>>(
    () => task.agent_armor_overrides ?? {},
  );

  const chain = taskProfileIDs(task);
  const exhausted = task.llm_failover_state === "chain_exhausted";
  // 任何状态都可以改链,终态也不例外:任务结束后主 Agent 对话仍走这条链,
  // 链上模型出问题时必须能换掉,否则已完成任务就没法继续交互。
  const terminal = ["done", "failed", "timeout"].includes(task.status);
  // A null active profile on an exhausted, non-empty chain is a persisted end
  // cursor. Keep the status display honest; choosing the first profile is only
  // the editor's reset draft and does not mean it is currently active.
  let activeID = chain[0] ?? "";
  if (exhausted) activeID = "";
  if (task.active_llm_profile_id) activeID = String(task.active_llm_profile_id);
  const activeProfile = profiles.find((profile) => profile.id === activeID);
  const currentLabel = exhausted
    ? "配置链已耗尽"
    : (activeProfile?.name ?? (activeID ? `配置 #${activeID}` : "跟随默认配置"));
  const activeIndex = chain.indexOf(activeID);
  const backupCount = activeIndex >= 0 ? Math.max(0, chain.length - activeIndex - 1) : 0;
  const currentTitle = [currentLabel, activeProfile?.model, backupCount > 0 ? `${backupCount} 个备用` : ""]
    .filter(Boolean)
    .join(" · ");
  let editorDescription = "调整顺序或当前配置后，将从下一次 LLM 调用开始生效。";
  if (terminal) editorDescription = "任务已结束，改动只影响后续的主 Agent 对话。";
  let saveLabel = "保存";
  if (exhausted) saveLabel = "保存并重置";
  if (saving) saveLabel = "保存中";

  const syncDraft = React.useCallback(() => {
    const next = taskProfileIDs(task);
    setProfileIDs(next);
    setActiveProfileID(task.active_llm_profile_id ? String(task.active_llm_profile_id) : (next[0] ?? ""));
    setOverrides(task.agent_llm_overrides ?? {});
    setArmor(task.armor_override ?? null);
    setArmorOverrides(task.agent_armor_overrides ?? {});
  }, [task]);

  const handleOpenChange = (next: boolean) => {
    setOpen(next);
    if (next) syncDraft();
  };

  const handleProfileIDsChange = (next: string[]) => {
    setProfileIDs(next);
    setActiveProfileID((current) => (next.includes(current) ? current : (next[0] ?? "")));
  };

  const save = async () => {
    setSaving(true);
    try {
      const result = await api.updateTaskLLMProfiles(
        task.id,
        profileIDs.map(Number),
        activeProfileID ? Number(activeProfileID) : undefined,
        overrides,
        { set: true, override: armor },
        armorOverrides,
        // overrides 为空 = 用户取消了全部 agent 覆盖，要显式清空
        // （逐键合并语义下，空对象不会删掉任何键）
        Object.keys(overrides).length === 0,
      );
      if (result.switch_event) {
        toast.info(result.switch_event.summary, { id: `task-${task.id}-llm-${result.switch_event.seq}` });
      } else {
        toast.success(
          (result.reopened_intents ?? 0) > 0
            ? `LLM 配置已更新，并恢复 ${result.reopened_intents ?? 0} 条额度阻塞意图`
            : "LLM 配置已更新",
        );
      }
      setOpen(false);
      onUpdated();
    } catch (error) {
      toast.error("更新失败：" + (error as Error).message);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger asChild>
        <Button
          size="sm"
          variant={exhausted ? "destructive" : "outline"}
          aria-label="查看或切换任务 LLM 配置"
          title={currentTitle}
        >
          <BrainIcon data-icon="inline-start" />
          <span className="hidden max-w-36 truncate lg:inline">{currentLabel}</span>
          {backupCount > 0 && <span className="hidden text-muted-foreground xl:inline">+{backupCount}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent ref={popoverContentRef} align="start" className="w-[min(36rem,calc(100vw-2rem))] gap-4 p-4">
        <PopoverHeader>
          <PopoverTitle>任务 LLM 配置链</PopoverTitle>
          <PopoverDescription>{editorDescription}</PopoverDescription>
        </PopoverHeader>

        {exhausted && (
          <Alert variant="destructive">
            <CircleAlertIcon />
            <AlertTitle>配置链额度已耗尽</AlertTitle>
            <AlertDescription>
              {task.llm_failover_reason ?? "所有已选配置均被判定为额度不足。保存配置链可重置故障状态。"}
            </AlertDescription>
          </Alert>
        )}

        <TaskLLMProfileChain
          profiles={profiles}
          value={profileIDs}
          onValueChange={handleProfileIDsChange}
          activeProfileId={activeProfileID}
          onActiveProfileChange={setActiveProfileID}
          inputId="task-llm-profiles"
          disabled={saving}
          portalContainer={popoverContentRef}
        />

        <div className="flex items-center justify-between rounded-md border px-3 py-2">
          <div className="min-w-0">
            <div className="text-xs font-medium">任务级破甲</div>
            <div className="text-[11px] text-muted-foreground/90">
              只对这个任务生效，不影响其他任务
            </div>
          </div>
          <Select
            value={armor === null ? "__inherit__" : armor ? "on" : "off"}
            onValueChange={(v) =>
              setArmor(v === "__inherit__" ? null : v === "on")
            }
            disabled={saving}
          >
            <SelectTrigger className="h-7 w-28 text-xs">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="__inherit__">跟随全局</SelectItem>
              <SelectItem value="on">强制开启</SelectItem>
              <SelectItem value="off">强制关闭</SelectItem>
            </SelectContent>
          </Select>
        </div>

        <AgentLLMOverridePanel
          profiles={profiles}
          overrides={overrides}
          onChange={setOverrides}
          armorOverrides={armorOverrides}
          onArmorChange={setArmorOverrides}
          disabled={saving}
        />

        <div className="flex justify-end gap-2">
          <Button type="button" variant="outline" size="sm" onClick={() => setOpen(false)}>
            关闭
          </Button>
          <Button type="button" size="sm" onClick={save} disabled={saving}>
            {saving && <Spinner data-icon="inline-start" />}
            {saveLabel}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  );
}

function TaskDetailInner() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const id = searchParams.get("id") ?? "";
  const [task, setTask] = React.useState<Task | null>(null);
  const [paused, setPaused] = React.useState(false);
  const [loaded, setLoaded] = React.useState(false);
  const [tab, setTab] = React.useState("sessions");
  const [interceptPendingCount, setInterceptPendingCount] = React.useState(0);
  const [profiles, setProfiles] = React.useState<LLMProfile[]>([]);
  const [archiving, setArchiving] = React.useState(false);

  React.useEffect(() => {
    api
      .llmProfiles()
      .then(setProfiles)
      .catch(() => setProfiles([]));
  }, []);

  React.useEffect(() => {
    let alive = true;
    const load = () =>
      api
        .interceptTask(id)
        .then((rows) => {
          if (alive) setInterceptPendingCount(rows.filter((r) => r.status === "pending").length);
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
  }, [id]);

  const taskLoadInFlight = React.useRef<string | null>(null);
  const load = React.useCallback(() => {
    if (taskLoadInFlight.current === id) return;
    taskLoadInFlight.current = id;
    Promise.all([api.task(id), api.stats(id).catch(() => null)])
      .then(([task, s]) => {
        if (taskLoadInFlight.current !== id) return;
        const base = { ...task };
        const at = s?.active_task;
        if (at) {
          base.in_flight = at.in_flight;
          base.goals_total = at.goals_total;
          base.goals_met = at.goals_met;
          base.engine_mode = s?.engine_mode ?? at.engine_mode;
          base.paused = at.paused;
        }
        setTask(base);
        setPaused(at?.paused ?? base.paused ?? false);
      })
      .catch(() => {
        // Keep the last rendered task state during a transient poll failure.
      })
      .finally(() => {
        if (taskLoadInFlight.current === id) {
          taskLoadInFlight.current = null;
          setLoaded(true);
        }
      });
  }, [id]);
  React.useEffect(() => {
    load();
    const timer = setInterval(load, 5000);
    return () => clearInterval(timer);
  }, [load]);

  async function togglePause() {
    if (task && ["done", "failed", "timeout"].includes(task.status)) return;
    const next = !paused;
    try {
      await api.controlTask(id, next ? "pause" : "resume");
      setPaused(next);
      toast.success(next ? "已暂停探索" : "已恢复探索");
    } catch (e) {
      toast.error("操作失败：" + (e as Error).message);
    }
  }

  async function archiveTask() {
    if (!task || archiving) return;
    setArchiving(true);
    try {
      await api.archiveTask(task.id);
      toast.success("任务已加入归档队列");
      router.push("/function/tasks");
    } catch (error) {
      toast.error(`归档失败：${(error as Error).message}`);
      setArchiving(false);
    }
  }

  if (!task) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-10 text-center">
        <p className="text-muted-foreground">{loaded ? `任务 ${id} 已被删除、归档或不存在` : "加载中…"}</p>
        {loaded && (
          <Button asChild variant="outline">
            <Link href="/function/tasks">
              <ArrowLeftIcon /> 返回任务列表
            </Link>
          </Button>
        )}
      </div>
    );
  }

  const completed = task.status === "done";
  const terminal = ["done", "failed", "timeout"].includes(task.status);
  const archiveLifecycleEligible = terminal || paused || task.status === "paused";
  const canArchive = archiveLifecycleEligible && !task.archive_blocked_by_task_id;
  let archiveDisabledReason = task.queued ? "排队中的任务必须先暂停" : "运行中的任务必须先暂停";
  if (archiveLifecycleEligible && task.archive_blocked_by_task_id) {
    archiveDisabledReason = `任务被未归档任务 #${task.archive_blocked_by_task_id} 直接继承，请先归档依赖任务`;
  }
  const engineMode = paused ? "paused" : (task.engine_mode ?? "idle");
  let controlVariant: "default" | "secondary" | "outline" = "outline";
  let controlIcon = <PauseIcon data-icon="inline-start" />;
  let controlLabel = "暂停";
  if (terminal) {
    controlVariant = "secondary";
    controlIcon = <CheckIcon data-icon="inline-start" />;
    controlLabel = completed ? "已完成" : "已结束";
  } else if (paused) {
    controlVariant = "default";
    controlIcon = <PlayIcon data-icon="inline-start" />;
    controlLabel = "恢复";
  }

  const archiveTrigger = (
    <Button
      size="icon-sm"
      variant="ghost"
      disabled={!canArchive || archiving}
      aria-label={canArchive ? "归档任务" : archiveDisabledReason}
    >
      {archiving ? <Spinner /> : <ArchiveIcon />}
    </Button>
  );

  return (
    <Tabs value={tab} onValueChange={setTab} className="flex flex-1 flex-col gap-0">
      {/* Top fixed area */}
      <header className="sticky top-0 z-10 flex flex-col gap-2 border-b bg-background/95 px-4 py-2.5 backdrop-blur lg:px-6">
        <div className="relative flex items-center gap-2">
          <SidebarTrigger className="-ml-1" />
          <Button asChild variant="ghost" size="icon" className="size-7">
            <Link href="/function/tasks">
              <ArrowLeftIcon />
            </Link>
          </Button>
          <h1 className="min-w-0 max-w-[26%] shrink-0 truncate text-sm font-semibold" title={task.name || task.description}>
            {task.name || task.description}
          </h1>
          {/* 出口 IP：相对整行绝对居中。用绝对定位而不是 flex-1，
              是为了和下面第二行的资源条共用同一条垂直中心线——
              flex-1 居中会受左右两侧内容宽度影响，两行必然错开。 */}
          <div className="pointer-events-none absolute left-1/2 hidden -translate-x-1/2 sm:block">
            <div className="pointer-events-auto">
              <EgressIpNavbar />
            </div>
          </div>
          <div className="flex-1" />
          <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-muted-foreground sm:inline">
            {task.id}
          </code>
          <Separator orientation="vertical" className="mx-1 hidden h-4 sm:block" />
          <TaskLLMControl task={task} profiles={profiles} onUpdated={load} />
          <TaskWorkerCountControl task={task} onSaved={load} />
          <StatusBadge domain={terminal ? "task" : "engine"} value={terminal ? task.status : engineMode} dot />
          {canArchive ? (
            <AlertDialog>
              <AlertDialogTrigger asChild>{archiveTrigger}</AlertDialogTrigger>
              <AlertDialogContent>
                <AlertDialogHeader>
                  <AlertDialogTitle>归档任务 #{task.id}？</AlertDialogTitle>
                  <AlertDialogDescription>
                    任务图谱、关联记录、独占资产与流量、工作文件和 LLM
                    历史将压缩到冷存储。归档完成后可在任务列表的“已归档”页还原。
                  </AlertDialogDescription>
                </AlertDialogHeader>
                <AlertDialogFooter>
                  <AlertDialogCancel>取消</AlertDialogCancel>
                  <AlertDialogAction onClick={() => void archiveTask()}>确认归档</AlertDialogAction>
                </AlertDialogFooter>
              </AlertDialogContent>
            </AlertDialog>
          ) : (
            <Tooltip>
              <TooltipTrigger asChild>
                <span className="inline-flex">{archiveTrigger}</span>
              </TooltipTrigger>
              <TooltipContent>{archiveDisabledReason}</TooltipContent>
            </Tooltip>
          )}
          <Button size="sm" variant={controlVariant} onClick={togglePause} disabled={terminal}>
            {controlIcon}
            {controlLabel}
          </Button>
        </div>
        {/* goal 限宽贴左，资源条在剩余空间里居中 */}
        <div className="relative flex items-center gap-3">
          <p className="min-w-0 max-w-[34%] shrink-0 truncate text-xs text-muted-foreground">
            {armorlessGoal(task.goal)}
          </p>
          {/* 资源条：与上方的出口 IP 同一条垂直中心线 */}
          <div className="pointer-events-none absolute left-1/2 hidden -translate-x-1/2 md:block">
            <div className="pointer-events-auto">
              <TaskResourceBar />
            </div>
          </div>
          <div className="flex-1" />
        </div>
        {/* 备注：常驻头部，切 tab 也不会丢；空备注时是「+ 添加备注」占位按钮。 */}
        <TaskRemarkEditor task={task} onSaved={load} />
        {/* Tabs */}
        <div className="no-scrollbar min-w-0 overflow-x-auto">
          <TabsList variant="default" className="min-w-max">
            {TABS.map((t) => (
              <TabsTrigger key={t.value} value={t.value}>
                {t.label}
                {t.value === "intercept" && interceptPendingCount > 0 && (
                  <span className="ml-1.5 inline-flex h-4 min-w-[16px] items-center justify-center rounded-full bg-amber-500 px-1 text-[10px] font-semibold leading-none text-white">
                    {interceptPendingCount > 99 ? "99+" : interceptPendingCount}
                  </span>
                )}
              </TabsTrigger>
            ))}
          </TabsList>
        </div>
      </header>

      {/* Tab content */}
      <div className="flex-1 p-4 lg:p-6">
        <TabsContent value="sessions" className="mt-0">
          <SessionsTab taskId={id} />
        </TabsContent>
        <TabsContent value="overview" className="mt-0">
          <OverviewTab taskId={id} />
        </TabsContent>
        <TabsContent value="graph" className="mt-0">
          <GraphTab taskId={id} />
        </TabsContent>
        <TabsContent value="broadcast" className="mt-0">
          <BroadcastTab taskId={id} />
        </TabsContent>
        <TabsContent value="findings" className="mt-0">
          <FindingsTab taskId={id} />
        </TabsContent>
        <TabsContent value="retests" className="mt-0">
          <RetestsTab key={id} taskId={id} />
        </TabsContent>
        <TabsContent value="assets" className="mt-0">
          <AssetsTab taskId={id} />
        </TabsContent>
        <TabsContent value="coverage" className="mt-0">
          <CoverageGraphTab taskId={id} coverageEnabled={task?.coverage_enabled !== false} />
        </TabsContent>
        <TabsContent value="intercept" className="mt-0">
          <InterceptTab taskId={id} />
        </TabsContent>
        <TabsContent value="report" className="mt-0">
          <ReportTab taskId={id} />
        </TabsContent>
      </div>
    </Tabs>
  );
}

// useSearchParams must sit under a Suspense boundary for static export.
export default function TaskDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <TaskDetailInner />
    </React.Suspense>
  );
}
