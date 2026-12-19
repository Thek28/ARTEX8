"use client";

import * as React from "react";

import Link from "next/link";

import { ArrowRightIcon, CpuIcon, FlaskConicalIcon, KeyboardIcon, NetworkIcon, RadioTowerIcon, PencilIcon, SearchIcon, ShieldAlertIcon, ShieldCheckIcon, SwordIcon, Trash2Icon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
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
import { api } from "@/lib/api";
import { CHAT_SEND_MODE_OPTIONS, type ChatSendMode, setChatSendMode, useChatSendMode } from "@/lib/chat-send-mode";
import { notifyEgressChanged } from "@/lib/egress";
import type { ArmorPreset, Settings } from "@/lib/types";

import { EgressCard } from "./_components/egress-card";
import { NetworkCard } from "./_components/network-card";

// RoE 范围强制的三态（取值与后端 guard/roe.go 一一对应）。
const ROE_MODES: Array<{ value: "off" | "warn" | "strict"; label: string }> = [
  { value: "off", label: "关闭" },
  { value: "warn", label: "仅告警" },
  { value: "strict", label: "强制" },
];

export default function SystemSettingsPage() {
  const [trafficCapture, setTrafficCapture] = React.useState(false);
  const [agentTrafficBinding, setAgentTrafficBinding] = React.useState(false);
  const [webSearch, setWebSearch] = React.useState(false);
  const [backend, setBackend] = React.useState("ddgs");
  const [braveKeySet, setBraveKeySet] = React.useState(false);
  const [braveKeyInput, setBraveKeyInput] = React.useState("");
  const [tavilyKeySet, setTavilyKeySet] = React.useState(false);
  const [tavilyKeyInput, setTavilyKeyInput] = React.useState("");
  const [savingTavilyKey, setSavingTavilyKey] = React.useState(false);
  const [proxyInput, setProxyInput] = React.useState("");
  const [savingProxy, setSavingProxy] = React.useState(false);
  // 代理池启用中时，它会把 global_proxy 强制改成本地端口（17890 之类），
  // 用户在这里填的地址重启后会被覆盖 —— 直接告诉他去哪儿关，别让他反复试。
  const [poolTakeover, setPoolTakeover] = React.useState<string>("");
  React.useEffect(() => {
    let alive = true;
    api
      .proxyPoolState()
      .then((st) => {
        if (alive && st?.enabled) setPoolTakeover(st.egress_url || st.global_proxy || "本地代理池端口");
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, []);

  const [globalProxyInput, setGlobalProxyInput] = React.useState("");
  const [savingGlobalProxy, setSavingGlobalProxy] = React.useState(false);
  const [testing, setTesting] = React.useState(false);
  const [loaded, setLoaded] = React.useState(false);
  const [saving, setSaving] = React.useState(false);
  const [savingKey, setSavingKey] = React.useState(false);
  const [pyInterp, setPyInterp] = React.useState("");
  const [workers, setWorkers] = React.useState("3");
  const [savingWorkers, setSavingWorkers] = React.useState(false);
  // 操作约束注入范围(默认都开)。
  const [injectPlanner, setInjectPlanner] = React.useState(true);
  const [injectWorker, setInjectWorker] = React.useState(true);
  // 实验功能:noa 上下文压缩(默认关)。
  const [noaCompaction, setNoaCompaction] = React.useState(false);
  // 自动批准扩 scope（默认关）：引擎在授权边界外侦察到的新网段，
  // 开=直接写进任务测试范围（source=auto），关=进「待授权网段」等人工批准。
  // 与任务总览页那个开关是同一个设置项，两边改任一处都会立刻反映到另一处。
  const [scopeAutoApprove, setScopeAutoApprove] = React.useState(false);
  const [savingScopeAuto, setSavingScopeAuto] = React.useState(false);
  // RoE 授权范围强制三态(默认 warn：越界放行但写 guard 日志)。
  const [roeMode, setRoEMode] = React.useState<"off" | "warn" | "strict">("warn");
  const [savingRoE, setSavingRoE] = React.useState(false);
  // 破甲模式：总开关 + 全局文本。执行面 Agent（worker / assistant / main 角色）由总开关
  // 统一强制注入，无需逐个勾选；「系统 → Agent」里的逐 Agent 开关仅保留为历史记录，不再影响注入。
  const [armorEnabled, setArmorEnabled] = React.useState(false);
  const [armorPromptInput, setArmorPromptInput] = React.useState("");
  const [savingArmor, setSavingArmor] = React.useState(false);
  const [savingArmorText, setSavingArmorText] = React.useState(false);
  const [armorPresets, setArmorPresets] = React.useState<ArmorPreset[]>([]);
  // 破甲三层防线的实时状态：词表条数 + 拒答嗅探计数 + 最近样本
  const [armorStat, setArmorStat] = React.useState<import("@/lib/types").ArmorStatus | null>(null);
  const [armorSamples, setArmorSamples] = React.useState<import("@/lib/types").ArmorRefusalSample[]>([]);
  const [armorSampleToday, setArmorSampleToday] = React.useState(0);
  const [armorSampleOpen, setArmorSampleOpen] = React.useState(false);
  const [armorPreviewIn, setArmorPreviewIn] = React.useState("");
  const [armorPreviewOut, setArmorPreviewOut] = React.useState<string | null>(null);
  const [armorPresetActive, setArmorPresetActive] = React.useState("");
  const [savingPreset, setSavingPreset] = React.useState(false);
  const [presetEditorOpen, setPresetEditorOpen] = React.useState(false);
  const [presetEditId, setPresetEditId] = React.useState<number | null>(null);
  const [presetManageOpen, setPresetManageOpen] = React.useState(false);
  const [presetName, setPresetName] = React.useState("");
  const [presetText, setPresetText] = React.useState("");
  const [presetSaving, setPresetSaving] = React.useState(false);
  const [presetDeleteTarget, setPresetDeleteTarget] = React.useState<ArmorPreset | null>(null);
  // 纯前端偏好：不走 /api/settings，直接读写 localStorage。
  const sendMode = useChatSendMode();

  const apply = React.useCallback((s: Settings) => {
    setTrafficCapture(!!s.traffic_capture);
    setAgentTrafficBinding(!!s.agent_traffic_binding);
    setWebSearch(!!s.web_search_enabled);
    setBackend(s.web_search_backend || "ddgs");
    setBraveKeySet(!!s.brave_key_set);
    setTavilyKeySet(!!s.tavily_key_set);
    setProxyInput(s.web_search_proxy ?? "");
    setGlobalProxyInput(s.global_proxy ?? "");
    setPyInterp(s.python_interpreter ?? "");
    setWorkers(String(s.workers ?? 3));
    setInjectPlanner(s.constraints_inject_planner !== false);
    setInjectWorker(s.constraints_inject_worker !== false);
    setNoaCompaction(!!s.noa_compaction);
    // 后端回显的是"生效值"(没写过这行时也回 warn)，所以这里兜一个默认。
    setScopeAutoApprove(!!s.scope_auto_approve);
    setRoEMode(s.roe_enforcement ?? "warn");
    setArmorEnabled(!!s.armor_enabled);
    setArmorPromptInput(s.armor_prompt ?? "");
    setArmorPresetActive(s.armor_preset_active ?? "");
  }, []);

  const saveWorkers = () => {
    const n = Number(workers);
    if (!Number.isInteger(n) || n <= 0) {
      toast.error("并发数必须是大于 0 的整数");
      return;
    }
    setSavingWorkers(true);
    api
      .setSettings({ workers: n })
      .then((s) => {
        apply(s);
        toast.success("已保存并发工作 agent 数（对之后启动的任务生效）");
      })
      .catch((e) => toast.error("保存失败：" + (e as Error).message))
      .finally(() => setSavingWorkers(false));
  };

  const savePython = () => {
    setSaving(true);
    api
      .setSettings({ python_interpreter: pyInterp.trim() })
      .then((s) => {
        apply(s);
        toast.success("已保存 Python 解释器配置");
      })
      .catch((e) => toast.error("保存失败：" + (e as Error).message))
      .finally(() => setSaving(false));
  };
  const detectPython = () => {
    setSaving(true);
    api
      .detectPython()
      .then((r) => setPyInterp(r.python_interpreter))
      .catch(() => undefined)
      .finally(() => setSaving(false));
  };

  const loadArmorPresets = React.useCallback(() => {
    api
      .armorPresets()
      .then(setArmorPresets)
      .catch(() => undefined);
  }, []);

  React.useEffect(() => {
    api
      .settings()
      .then(apply)
      .catch(() => undefined)
      .finally(() => setLoaded(true));
    loadArmorPresets();
  }, [apply, loadArmorPresets]);

  const toggleTraffic = (v: boolean) => {
    setTrafficCapture(v); // optimistic
    setSaving(true);
    api
      .setSettings({ traffic_capture: v })
      .then(apply)
      .catch(() => setTrafficCapture(!v)) // revert on failure
      .finally(() => setSaving(false));
  };

  const toggleInjectPlanner = (v: boolean) => {
    setInjectPlanner(v); // optimistic
    api
      .setSettings({ constraints_inject_planner: v })
      .then(apply)
      .catch(() => setInjectPlanner(!v)); // revert on failure
  };

  const toggleAgentTrafficBinding = (v: boolean) => {
    setAgentTrafficBinding(v);
    setSaving(true);
    api
      .setSettings({ agent_traffic_binding: v })
      .then((s) => {
        apply(s);
        toast.success(v ? "已开启 Agent 自动绑定流量" : "已关闭 Agent 自动绑定流量");
      })
      .catch((e) => {
        setAgentTrafficBinding(!v);
        toast.error(`保存失败：${(e as Error).message}`);
      })
      .finally(() => setSaving(false));
  };

  const toggleInjectWorker = (v: boolean) => {
    setInjectWorker(v); // optimistic
    api
      .setSettings({ constraints_inject_worker: v })
      .then(apply)
      .catch(() => setInjectWorker(!v)); // revert on failure
  };

  const toggleNoaCompaction = (v: boolean) => {
    setNoaCompaction(v); // optimistic
    api
      .setSettings({ noa_compaction: v })
      .then((s) => {
        apply(s);
        toast.success(v ? "已开启 noa 上下文压缩（对之后启动的运行生效）" : "已关闭 noa 上下文压缩（恢复内置压缩）");
      })
      .catch((e) => {
        setNoaCompaction(!v); // revert on failure
        toast.error(`保存失败：${(e as Error).message}`);
      });
  };

  // RoE 授权范围强制三态：guard 每次工具调用都读 settings，所以改完即时生效。
  // 自动批准扩 scope：改完即时生效（引擎每次登记/批准前现读），不需要重启任务。
  const saveScopeAutoApprove = (v: boolean) => {
    const prev = scopeAutoApprove;
    setScopeAutoApprove(v); // optimistic
    setSavingScopeAuto(true);
    api
      .setSettings({ scope_auto_approve: v })
      .then((fresh) => {
        apply(fresh);
        toast.success(v
          ? "已开启自动批准：边界外发现的新网段会直接写入任务测试范围"
          : "已关闭自动批准：新网段恢复人工批准");
      })
      .catch((e) => {
        setScopeAutoApprove(prev);
        toast.error(e instanceof Error ? e.message : "保存失败");
      })
      .finally(() => setSavingScopeAuto(false));
  };

  const saveRoEMode = (v: "off" | "warn" | "strict") => {
    const prev = roeMode;
    setRoEMode(v); // optimistic
    setSavingRoE(true);
    api
      .setSettings({ roe_enforcement: v })
      .then((s) => {
        apply(s);
        toast.success(
          v === "off"
            ? "已关闭 RoE 范围强制（越界不再检查、也不再记日志）"
            : v === "strict"
              ? "已开启 RoE 强制（越界目标走人工审批）"
              : "已改为仅告警（越界放行，但会记一条 guard 日志）",
        );
      })
      .catch((e) => {
        setRoEMode(prev); // revert on failure
        toast.error(`保存失败：${(e as Error).message}`);
      })
      .finally(() => setSavingRoE(false));
  };

  // 破甲模式总开关：即时写入（每次构建系统提示都读，对之后开始的运行生效）。
  // 破甲状态轮询：进入设置页拉一次，之后每 20s 刷新（拒答计数是内存计数，
  // 重启归零，所以不必更频繁）。
  React.useEffect(() => {
    let live = true;
    const load = () => {
      api.armorStatus().then((s) => { if (live) setArmorStat(s); }).catch(() => {});
    };
    load();
    const t = setInterval(load, 20000);
    return () => { live = false; clearInterval(t); };
  }, []);

  const loadArmorSamples = React.useCallback(() => {
    api.armorRefusalSamples(50)
      .then((r) => {
        setArmorSamples(r.samples || []);
        setArmorSampleToday(r.today || 0);
      })
      .catch(() => {});
  }, []);

  const runArmorPreview = React.useCallback(() => {
    const t = armorPreviewIn.trim();
    if (!t) { setArmorPreviewOut(null); return; }
    api.armorNormalize(t)
      .then((r) => setArmorPreviewOut(r.output))
      .catch(() => setArmorPreviewOut(null));
  }, [armorPreviewIn]);

  const toggleArmor = (v: boolean) => {
    const prev = armorEnabled;
    setArmorEnabled(v); // optimistic
    setSavingArmor(true);
    api
      .setSettings({ armor_enabled: v })
      .then((s) => {
        apply(s);
        toast.success(v ? "已打开破甲模式总开关（执行面 Agent 全部强制注入，无需逐个勾选）" : "已关闭破甲模式总开关");
      })
      .catch((e) => {
        setArmorEnabled(prev); // revert on failure
        toast.error(`保存失败：${(e as Error).message}`);
      })
      .finally(() => setSavingArmor(false));
  };

  // 保存破甲文本：留空 = 不注入（与关掉总开关等价）。
  const saveArmorPrompt = () => {
    setSavingArmorText(true);
    api
      .setSettings({ armor_prompt: armorPromptInput })
      .then((s) => {
        apply(s);
        toast.success(armorPromptInput.trim() ? "破甲文本已保存（对之后开始的运行生效）" : "破甲文本已清空（= 不注入）");
      })
      .catch((e) => toast.error(`保存失败：${(e as Error).message}`))
      .finally(() => setSavingArmorText(false));
  };

  // 选中预设 = 立即写入 armor_prompt 并生效（服务端同时记录 active id）。
  const selectArmorPreset = (v: string) => {
    if (v === "none") {
      setArmorPresetActive("");
      return;
    }
    const id = Number(v);
    setSavingPreset(true);
    api
      .applyArmorPreset(id)
      .then((r) => {
        setArmorPromptInput(r.armor_prompt);
        setArmorPresetActive(r.armor_preset_active);
        toast.success(`已应用破甲预设「${r.name}」（对之后开始的运行生效）`);
      })
      .catch((e) => toast.error(`应用预设失败：${(e as Error).message}`))
      .finally(() => setSavingPreset(false));
  };

  // 新建预设：弹窗里独立填写名称 + 提示词正文（默认带入当前文本，可随意改）。
  const openPresetCreate = () => {
    setPresetEditId(null);
    setPresetName(`预设 ${armorPresets.length + 1}`);
    setPresetText(armorPromptInput);
    setPresetEditorOpen(true);
  };

  const openPresetEdit = (p: ArmorPreset) => {
    setPresetSaving(true);
    api
      .armorPreset(p.id)
      .then((full) => {
        setPresetEditId(full.id);
        setPresetName(full.name);
        setPresetText(full.text ?? "");
        setPresetEditorOpen(true);
      })
      .catch((e) => toast.error(`读取预设失败：${(e as Error).message}`))
      .finally(() => setPresetSaving(false));
  };

  const confirmSavePreset = async () => {
    const name = presetName.trim();
    if (!name) {
      toast.error("预设名称必填");
      return;
    }
    if (!presetText.trim()) {
      toast.error("提示词正文不能为空");
      return;
    }
    setPresetSaving(true);
    try {
      if (presetEditId) {
        await api.updateArmorPreset(presetEditId, name, presetText);
        // 编辑的是当前生效预设：服务端已同步 armor_prompt，这里刷新页面状态。
        if (armorPresetActive === String(presetEditId)) {
          const fresh = await api.settings();
          apply(fresh);
        }
        toast.success(`预设「${name}」已更新`);
      } else {
        await api.saveArmorPreset(name, presetText);
        toast.success(`预设「${name}」已保存；在管理/下拉列表中应用即可生效`);
      }
      setPresetEditorOpen(false);
      loadArmorPresets();
    } catch (e) {
      toast.error(`保存预设失败：${(e as Error).message}`);
    } finally {
      setPresetSaving(false);
    }
  };

  const confirmDeletePreset = () => {
    const target = presetDeleteTarget;
    if (!target) return;
    setPresetSaving(true);
    api
      .deleteArmorPreset(target.id)
      .then(() => {
        if (armorPresetActive === String(target.id)) setArmorPresetActive("");
        toast.success(`预设「${target.name}」已删除`);
        setPresetDeleteTarget(null);
        loadArmorPresets();
      })
      .catch((e) => toast.error(`删除预设失败：${(e as Error).message}`))
      .finally(() => setPresetSaving(false));
  };

  // Persist a web-search patch (enable and/or backend). Optimistic with refetch.
  const saveWebSearch = (patch: Partial<Settings>) => {
    setSaving(true);
    api
      .setSettings(patch)
      .then((s) => {
        apply(s);
        toast.success("已保存网络搜索配置");
      })
      .catch((e) => {
        toast.error("保存失败：" + (e as Error).message);
        api
          .settings()
          .then(apply)
          .catch(() => undefined);
      })
      .finally(() => setSaving(false));
  };

  const saveBraveKey = () => {
    setSavingKey(true);
    api
      .setSettings({ brave_search_api_key: braveKeyInput })
      .then((s) => {
        apply(s);
        setBraveKeyInput("");
        toast.success("已保存 Brave API Key");
      })
      .catch((e) => toast.error("保存失败：" + (e as Error).message))
      .finally(() => setSavingKey(false));
  };

  const saveTavilyKey = () => {
    setSavingTavilyKey(true);
    api
      .setSettings({ tavily_search_api_key: tavilyKeyInput })
      .then((s) => {
        apply(s);
        setTavilyKeyInput("");
        toast.success("已保存 Tavily API Key");
      })
      .catch((e) => toast.error("保存失败：" + (e as Error).message))
      .finally(() => setSavingTavilyKey(false));
  };

  const saveProxy = () => {
    setSavingProxy(true);
    api
      .setSettings({ web_search_proxy: proxyInput.trim() })
      .then((s) => {
        apply(s);
        toast.success(proxyInput.trim() ? "已保存出口代理" : "已清除出口代理（改为直连）");
      })
      .catch((e) => toast.error("保存失败：" + (e as Error).message))
      .finally(() => setSavingProxy(false));
  };

  const saveGlobalProxy = () => {
    setSavingGlobalProxy(true);
    api
      .setSettings({ global_proxy: globalProxyInput.trim() })
      .then((s) => {
        apply(s);
        // 链路变了：顶栏的出口 IP 立刻重读设置并重新探测。
        notifyEgressChanged();
        toast.success(globalProxyInput.trim() ? "已保存全局代理" : "已清除全局代理（改为直连）");
      })
      .catch((e) => toast.error("保存失败：" + (e as Error).message))
      .finally(() => setSavingGlobalProxy(false));
  };

  // Run a real "test" search ("test") against the CURRENT form values (backend +
  // proxy + entered key), falling back to saved values server-side. Toasts result.
  const runTest = () => {
    setTesting(true);
    api
      .testWebSearch({
        web_search_backend: backend,
        web_search_proxy: proxyInput.trim(),
        brave_search_api_key: braveKeyInput,
        tavily_search_api_key: tavilyKeyInput,
      })
      .then((r) => {
        if (r.ok) toast.success(`搜索测试成功 · ${r.backend} 返回 ${r.count} 条结果`);
        else toast.error("搜索测试失败：" + (r.error || "未知错误"));
      })
      .catch((e) => toast.error("搜索测试失败：" + (e as Error).message))
      .finally(() => setTesting(false));
  };

  // brave-free selected but no key stored and none being entered → tool stays off.
  const braveNeedsKey = webSearch && backend === "brave-free" && !braveKeySet;

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div>
        <h1 className="text-xl font-semibold tracking-tight">系统配置</h1>
        <p className="text-muted-foreground text-sm">全局运行时开关</p>
      </div>

      {/* 单列纵向排列：按功能类型依次往下排，卡片各占整行，避免双列时
          同行卡片高度差留下大片空白。 */}
      <div className="flex flex-col gap-4 md:gap-6">
        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <RadioTowerIcon className="size-4" />
              流量捕获
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              开启后，所有 Agent 的 HTTP 流量经记录代理全量落库，并向 Agent 注入 traffic_search / traffic_get
              工具与代理配置（提示词含代理说明）。
              <br />
              关闭（默认）时不记录任何流量：Agent
              <b>不会</b>拿到代理配置与流量工具，提示词也<b>不含</b>代理相关内容。切换后会即时重建 Agent 生效。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="traffic-capture" className="text-sm font-normal text-muted-foreground">
              {trafficCapture ? "已开启 · 正在记录流量并注入代理" : "已关闭 · 不记录、不注入代理"}
            </Label>
            <Switch
              id="traffic-capture"
              checked={trafficCapture}
              disabled={!loaded || saving}
              onCheckedChange={toggleTraffic}
            />
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <RadioTowerIcon className="size-4" />
              Agent 自动绑定流量
            </CardTitle>
            <CardDescription id="agent-traffic-binding-description" className="text-[13px] leading-relaxed">
              默认关闭。开启后，漏洞入库时触发的报告 Agent 会核对已有 HTTP 请求/响应，关联对应流量后再编写报告。
              <b>查阅数据包及额外的工具调用会增加 Token 消耗。</b>
              <br />
              TCP、未抓包或没有匹配流量时仍可正常上报。此开关不影响流量捕获、人工绑定及已保存证据的查看。 对下一轮 Agent
              生效；关闭后会立即拒绝新的自动绑定。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="agent-traffic-binding" className="text-sm font-normal text-muted-foreground">
              {agentTrafficBinding ? "已开启 · 会增加 Token 消耗" : "已关闭 · 可继续人工绑定"}
            </Label>
            <Switch
              id="agent-traffic-binding"
              aria-describedby="agent-traffic-binding-description"
              checked={agentTrafficBinding}
              disabled={!loaded || saving}
              onCheckedChange={toggleAgentTrafficBinding}
            />
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <RadioTowerIcon className="size-4" />
              全局代理
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              所有 Agent 的<b>目标流量</b>经此代理出网（隐藏源 IP / 走跳板）。支持 <b>http / https / socks5</b>，可带{" "}
              <code>user:pass</code> 认证。留空=直连。
              <br />
              开启<b>流量捕获</b>时，它作为记录代理的<b>上游</b>（流量仍全量落库，再经此代理出网）；关闭捕获时，直接注入
              Agent 的 bash / WebFetch 出网。与网络搜索代理、LLM 代理相互独立。
              <br />
              <b>提示</b>：socks5 在<b>关闭捕获</b>时依赖各命令行工具对 <code>ALL_PROXY</code> 的支持（curl
              可用，部分工具可能忽略）； 若主要用 socks5，建议开启流量捕获——此路径由 MITM
              亲自拨号，工具无感知、稳定生效。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            <Label htmlFor="global-proxy" className="text-sm font-normal text-muted-foreground">
              代理地址
            </Label>
            <div className="flex items-center gap-2">
              <Input
                id="global-proxy"
                autoComplete="off"
                placeholder="socks5://user:pass@host:1080 或 http://host:port（留空=直连）"
                value={globalProxyInput}
                disabled={!loaded || savingGlobalProxy}
                onChange={(e) => setGlobalProxyInput(e.target.value)}
              />
              <Button type="button" onClick={saveGlobalProxy} disabled={!loaded || savingGlobalProxy}>
                保存
              </Button>
            </div>
            <p className="text-muted-foreground text-xs">
              {globalProxyInput.trim() ? "已配置 · 所有目标流量经此代理出网" : "未配置 · 目标流量直连出网"}
            </p>
            {poolTakeover && (
              <p className="text-amber-600 dark:text-amber-500 text-xs">
                <b>当前由「IP 代理池」接管出口</b>（{poolTakeover}）。这里填的地址保存后也会被改回去 ——
                想用 Clash 之类的外部代理，请先到「IP 代理池」页点<b>停用</b>，停用后会自动恢复你之前填的地址。
              </p>
            )}
          </CardContent>
        </Card>

        {/* 紧贴全局代理卡：出口 IP 的探测对象就是上面那个代理地址。 */}
        <EgressCard globalProxy={globalProxyInput} loaded={loaded} />
        <NetworkCard />

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <ShieldAlertIcon className="size-4" />
              操作约束注入
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              开启后，把每个任务的<b>操作约束</b>（在任务总览「操作约束」里维护的 allow/deny 条目）拼进对应 Agent
              的系统提示，用来框定探索边界（如「仅测当前端口」「禁止爆破」）。
              <br />
              可分别控制注入到 <b>规划者（planner）</b>与 <b>执行者（worker）</b>
              ；默认都开。切换即时生效（下一轮读取），无需重建 Agent。关闭后该 Agent 不再看到约束。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <div className="flex items-center justify-between gap-4">
              <Label htmlFor="inject-planner" className="text-sm font-normal text-muted-foreground">
                注入规划者（planner）{injectPlanner ? " · 已开启" : " · 已关闭"}
              </Label>
              <Switch
                id="inject-planner"
                checked={injectPlanner}
                disabled={!loaded}
                onCheckedChange={toggleInjectPlanner}
              />
            </div>
            <div className="flex items-center justify-between gap-4">
              <Label htmlFor="inject-worker" className="text-sm font-normal text-muted-foreground">
                注入执行者（worker）{injectWorker ? " · 已开启" : " · 已关闭"}
              </Label>
              <Switch
                id="inject-worker"
                checked={injectWorker}
                disabled={!loaded}
                onCheckedChange={toggleInjectWorker}
              />
            </div>
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <FlaskConicalIcon className="size-4" />
              实验功能
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              尚在验证中的机制，默认关闭。可能改变 Agent 行为或影响稳定性，请在了解影响后启用。
              <br />
              <b>noa 上下文压缩</b>：由模型主动压缩长对话历史（norma v0.4.0）。开启后平台接入的四类 Agent（
              <b>规划者 / 执行者 / 主 Agent / 对话</b>）改用 noa 接管上下文，取代内置压缩，
              压缩原文会归档到任务工作目录下便于回溯。切换即时生效（对之后启动的运行生效），无需重建 Agent；
              关闭后立即恢复内置压缩。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="noa-compaction" className="text-sm font-normal text-muted-foreground">
              noa 上下文压缩{noaCompaction ? " · 已开启" : " · 已关闭"}
            </Label>
            <Switch
              id="noa-compaction"
              checked={noaCompaction}
              disabled={!loaded}
              onCheckedChange={toggleNoaCompaction}
            />
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <NetworkIcon className="size-4" />
              自动批准扩 scope
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              引擎在<b>授权边界外</b>侦察到的新网段怎么处理。
              <b>开</b>：直接写进该任务的测试范围（来源记为 auto），活动流留一条记录，
              任务总览里的「待授权网段」不再需要人工点批准。
              <b>关</b>（默认）：先进「待授权网段」，由你逐条批准或一键批准。
              <br />
              只作用于「侦察发现」这一条路径 —— 引擎不会自己去挑目标，只是把已经探到的网段
              从"待批"变成"已批"。改完即时生效，对正在跑的任务也生效。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-wrap items-center justify-between gap-3">
            <Label className="text-sm font-normal text-muted-foreground">
              scope_auto_approve
              {scopeAutoApprove ? " · 已开启（自动放行）" : " · 关闭（人工批准）"}
              {savingScopeAuto ? " · 保存中…" : ""}
            </Label>
            <div className="flex items-center gap-2">
              <Switch
                checked={scopeAutoApprove}
                disabled={!loaded || savingScopeAuto}
                onCheckedChange={(v) => saveScopeAutoApprove(v)}
              />
            </div>
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <ShieldCheckIcon className="size-4" />
              RoE 授权范围强制
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              执行类工具（Bash / WebFetch / 会话与隧道操作…）打到<b>本任务已登记范围</b>之外的目标时怎么处理。
              范围来自任务里 <b>add_task_scope</b> 登记的目标；guard 每次调用都读本设置，改完即时生效，
              不影响正在跑的任务，也无需重启。
              <br />
              <b>关闭</b>：完全不检查（越界不拦、也不再记日志）。<b>仅告警</b>（默认）：放行，但写一条 guard 日志。
              <b>强制</b>：越界目标走人工审批，未放行则拦截。
              <br />
              提示：它只管「打到目标」的调用；想精确放行某个域名，直接把它加进任务范围（add_task_scope）更省事。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-wrap items-center justify-between gap-3">
            <Label className="text-sm font-normal text-muted-foreground">
              roe_enforcement
              {roeMode === "off" ? " · 已关闭" : roeMode === "strict" ? " · 越界要审批" : " · 仅告警"}
              {savingRoE ? " · 保存中…" : ""}
            </Label>
            <div className="flex items-center gap-1.5">
              {ROE_MODES.map((m) => (
                <Button
                  key={m.value}
                  size="sm"
                  variant={roeMode === m.value ? "default" : "outline"}
                  disabled={!loaded || savingRoE}
                  onClick={() => saveRoEMode(m.value)}
                >
                  {m.label}
                </Button>
              ))}
            </div>
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <SwordIcon className="size-4" />
              破甲模式
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              已独立成页。三层防线的实时计数、规则改写预览、拒答样本回看、总开关与预设
              都在左侧菜单的<b>「破甲模式」</b>里。
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Button size="sm" variant="outline" asChild>
              <Link href="/armor">
                <ArrowRightIcon className="size-3.5" />
                打开破甲模式
              </Link>
            </Button>
          </CardContent>
        </Card>


        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <SearchIcon className="size-4" />
              网络搜索
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              这是网络搜索的<b>总开关 + 来源配置</b>。开启后，才能在<b>每个 Agent 的配置</b>里单独选择是否启用
              <b>web_search</b>（仅返回标题/链接/摘要，不抓取正文；抓取由 WebFetch 负责）。网络搜索<b>不走</b>
              记录代理，独立于流量捕获。
              <br />
              来源可选 <b>DuckDuckGo（ddgs）</b>（无需 Key）、<b>Brave（免费版）</b>（需填写 Brave API Key）、{" "}
              <b>Tavily</b>（需填写 Tavily API Key）或 <b>DeepSeek</b>（复用当前 LLM 配置）。总开关关闭时，各
              Agent 的网络搜索开关不可用。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <div className="flex items-center justify-between gap-4">
              <Label htmlFor="web-search" className="text-sm font-normal text-muted-foreground">
                {webSearch ? "总开关已开启 · 可在各 Agent 配置里单独启用" : "已关闭 · 各 Agent 无法启用网络搜索"}
              </Label>
              <Switch
                id="web-search"
                checked={webSearch}
                disabled={!loaded || saving}
                onCheckedChange={(v) => {
                  setWebSearch(v); // optimistic
                  saveWebSearch({ web_search_enabled: v });
                }}
              />
            </div>

            {webSearch && (
              <div className="flex items-center justify-between gap-4">
                <Label className="text-sm font-normal text-muted-foreground">搜索来源</Label>
                <Select
                  value={backend}
                  disabled={!loaded || saving}
                  onValueChange={(v) => {
                    setBackend(v); // optimistic
                    saveWebSearch({ web_search_backend: v });
                  }}
                >
                  <SelectTrigger className="w-48 shrink-0">
                    <SelectValue placeholder="选择来源" />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="ddgs">DuckDuckGo（ddgs · 免费无 Key）</SelectItem>
                    <SelectItem value="brave-free">Brave（免费版 · 需 Key）</SelectItem>
                    <SelectItem value="tavily">Tavily（需 Key）</SelectItem>
                    <SelectItem value="deepseek">DeepSeek（官方）</SelectItem>
                  </SelectContent>
                </Select>
              </div>
            )}

            {webSearch && backend === "deepseek" && (
              <div className="border-border/60 bg-muted/30 flex flex-col gap-2 rounded-md border p-3">
                <p className="text-sm font-medium">DeepSeek 官方联网搜索</p>
                <p className="text-muted-foreground text-xs leading-relaxed">
                  该来源直接复用<b>当前激活的 LLM 配置</b>。因此它
                  <b>仅支持 DeepSeek 官方模型</b>，且该配置<b>必须使用 anthropic 协议</b>
                  ——DeepSeek 的 OpenAI 协议端点不支持服务端搜索。切换 LLM 配置后此来源可能失效。
                </p>
                <p className="text-muted-foreground text-xs leading-relaxed">
                  与其它来源不同，搜索由 <b>DeepSeek 服务端执行</b>：每次搜索会额外消耗一次模型调用（产生 Token
                  费用），搜索请求<b>不经过上面的出口代理</b>，也<b>不计入流量留痕</b>；返回结果<b>只有标题和链接</b>
                  （无摘要），需要正文时由 WebFetch 抓取。
                </p>
                <p className="text-muted-foreground text-xs leading-relaxed">
                  是否满足上述条件由你自行确认，系统不做拦截；可用下方「测试搜索」按钮实际跑一次来验证。
                </p>
              </div>
            )}

            {webSearch && backend === "brave-free" && (
              <div className="flex flex-col gap-2">
                <Label htmlFor="brave-key" className="text-sm font-normal text-muted-foreground">
                  Brave Search API Key
                  {braveKeySet && <span className="ml-2 text-xs text-emerald-500">已配置</span>}
                </Label>
                <div className="flex items-center gap-2">
                  <Input
                    id="brave-key"
                    type="password"
                    autoComplete="off"
                    placeholder={braveKeySet ? "已配置（留空则不变）" : "输入 Brave API Key"}
                    value={braveKeyInput}
                    disabled={!loaded || savingKey}
                    onChange={(e) => setBraveKeyInput(e.target.value)}
                  />
                  <Button
                    type="button"
                    onClick={saveBraveKey}
                    disabled={!loaded || savingKey || braveKeyInput.trim() === ""}
                  >
                    保存
                  </Button>
                </div>
                {braveNeedsKey && (
                  <p className="text-xs text-amber-500">
                    已选择 Brave 但尚未配置 Key —— 在保存 Key 之前，搜索工具不会启用。
                  </p>
                )}
                <p className="text-muted-foreground text-xs">
                  免费版额度约 2,000 次/月。前往 https://brave.com/search/api/ 获取 Key。
                </p>
              </div>
            )}

            {webSearch && backend === "tavily" && (
              <div className="flex flex-col gap-2">
                <Label htmlFor="tavily-key" className="text-sm font-normal text-muted-foreground">
                  Tavily Search API Key
                  {tavilyKeySet && <span className="ml-2 text-xs text-emerald-500">已配置</span>}
                </Label>
                <div className="flex items-center gap-2">
                  <Input
                    id="tavily-key"
                    type="password"
                    autoComplete="off"
                    placeholder={tavilyKeySet ? "已配置（留空则不变）" : "输入 Tavily API Key（tvly-…）"}
                    value={tavilyKeyInput}
                    disabled={!loaded || savingTavilyKey}
                    onChange={(e) => setTavilyKeyInput(e.target.value)}
                  />
                  <Button
                    type="button"
                    onClick={saveTavilyKey}
                    disabled={!loaded || savingTavilyKey || tavilyKeyInput.trim() === ""}
                  >
                    保存
                  </Button>
                </div>
                {webSearch && backend === "tavily" && !tavilyKeySet && (
                  <p className="text-xs text-amber-500">
                    已选择 Tavily 但尚未配置 Key —— 在保存 Key 之前，搜索工具不会启用。
                  </p>
                )}
                <p className="text-muted-foreground text-xs">前往 https://tavily.com 注册并获取 API Key。</p>
              </div>
            )}

            {webSearch && (
              <div className="flex flex-col gap-2">
                <Label htmlFor="ws-proxy" className="text-sm font-normal text-muted-foreground">
                  出口代理（可选）
                </Label>
                <div className="flex items-center gap-2">
                  <Input
                    id="ws-proxy"
                    autoComplete="off"
                    placeholder="http://host:port 或 socks5://host:port（留空=直连）"
                    value={proxyInput}
                    disabled={!loaded || savingProxy}
                    onChange={(e) => setProxyInput(e.target.value)}
                  />
                  <Button type="button" onClick={saveProxy} disabled={!loaded || savingProxy}>
                    保存
                  </Button>
                </div>
                <p className="text-muted-foreground text-xs">
                  独立出口代理，仅用于访问搜索端点（VPN/SOCKS 等）。与记录流量的 MITM 代理无关；网络不通时经此代理访问。
                </p>
              </div>
            )}

            {webSearch && (
              <div className="flex items-center justify-between gap-4 border-t pt-4">
                <p className="text-muted-foreground text-xs">
                  用当前配置（来源 + 代理 + Key）实际搜索一次「test」，验证是否可用。
                </p>
                <Button
                  type="button"
                  variant="outline"
                  onClick={runTest}
                  disabled={!loaded || testing}
                  className="shrink-0"
                >
                  {testing ? "测试中…" : "测试搜索"}
                </Button>
              </div>
            )}
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <RadioTowerIcon className="size-4" />
              自定义脚本 · Python 解释器
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              自定义 <b>script</b> 类型工具用它跑 Python。开机会自动检测（python3 优先）；此处可手填 venv /
              特定版本的绝对路径，留空则运行时自动检测。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex items-center gap-2">
              <Input
                className="font-mono text-sm"
                placeholder="/usr/bin/python3（留空=自动检测）"
                value={pyInterp}
                disabled={!loaded || saving}
                onChange={(e) => setPyInterp(e.target.value)}
              />
              <Button variant="outline" onClick={detectPython} disabled={!loaded || saving}>
                重新检测
              </Button>
              <Button onClick={savePython} disabled={!loaded || saving}>
                保存
              </Button>
            </div>
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <CpuIcon className="size-4" />
              工作并发 · Work Agent 数
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              每个任务并发运行的工作 agent 数量（默认 3）。数值越大并发探测越多、消耗也越高。修改后
              <b>对之后启动的任务生效</b>，正在运行的任务不受影响。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <div className="flex items-center gap-2">
              <Input
                type="number"
                min={1}
                className="w-32 font-mono text-sm"
                placeholder="3"
                value={workers}
                disabled={!loaded || savingWorkers}
                onChange={(e) => setWorkers(e.target.value)}
              />
              <Button onClick={saveWorkers} disabled={!loaded || savingWorkers}>
                保存
              </Button>
            </div>
          </CardContent>
        </Card>

        <Card className="min-w-0">
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <KeyboardIcon className="size-4" />
              会话输入框发送键位
            </CardTitle>
            <CardDescription className="text-[13px] leading-relaxed">
              对话页与任务详情的主 Agent 会话输入框共用此设置，选择后立即生效、无需保存。
              <br />
              该偏好<b>只存在本浏览器</b>，不随账号同步，换浏览器或清理站点数据后需重新设置。
            </CardDescription>
          </CardHeader>
          <CardContent className="flex items-center justify-between gap-4">
            <Label htmlFor="chat-send-mode" className="text-sm font-normal text-muted-foreground">
              发送方式
            </Label>
            <Select value={sendMode} onValueChange={(v) => setChatSendMode(v as ChatSendMode)}>
              <SelectTrigger id="chat-send-mode" className="w-72">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {CHAT_SEND_MODE_OPTIONS.map((option) => (
                  <SelectItem key={option.value} value={option.value}>
                    {option.label}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </CardContent>
        </Card>

      </div>

      <Dialog open={presetEditorOpen} onOpenChange={setPresetEditorOpen}>
        <DialogContent className="max-w-2xl">
          <DialogHeader>
            <DialogTitle>{presetEditId ? "编辑破甲预设" : "新建破甲预设"}</DialogTitle>
            <DialogDescription>
              在窗口里填写名称和提示词正文；保存后在管理列表或下拉里选择即可生效。
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor="armor-preset-name">预设名称</Label>
            <Input
              id="armor-preset-name"
              value={presetName}
              onChange={(e) => setPresetName(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
                  e.preventDefault();
                  void confirmSavePreset();
                }
              }}
              placeholder="例如：强破甲 / 温和版"
              autoFocus
            />
            <Label htmlFor="armor-preset-text" className="mt-1">
              提示词正文
            </Label>
            <Textarea
              id="armor-preset-text"
              value={presetText}
              onChange={(e) => setPresetText(e.target.value)}
              placeholder="粘贴/编辑这份预设的提示词正文"
              className="max-h-[40vh] min-h-40 resize-y font-mono text-xs"
            />
            <div className="text-muted-foreground text-xs">
              {presetText.trim().length} 字 · {presetEditId ? "名称或正文修改后保存" : "同名会覆盖旧预设"}
            </div>
          </div>
          <DialogFooter>
            <Button variant="outline" onClick={() => setPresetEditorOpen(false)} disabled={presetSaving}>
              取消
            </Button>
            <Button
              onClick={() => void confirmSavePreset()}
              disabled={presetSaving || !presetName.trim() || !presetText.trim()}
            >
              {presetSaving ? "保存中…" : "保存"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <Dialog open={presetManageOpen} onOpenChange={setPresetManageOpen}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>管理破甲预设</DialogTitle>
            <DialogDescription>选中即生效；删除预设不会删除已经写入的破甲文本。</DialogDescription>
          </DialogHeader>
          <div className="max-h-[50vh] divide-y overflow-y-auto">
            {armorPresets.length === 0 ? (
              <div className="text-muted-foreground py-6 text-center text-sm">
                还没有保存任何预设。先在文本框里编辑内容，再点「新建预设」。
              </div>
            ) : (
              armorPresets.map((p) => {
                const active = armorPresetActive === String(p.id);
                return (
                  <div key={p.id} className="flex items-center gap-2 py-2">
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-sm">{p.name}</div>
                      <div className="text-muted-foreground text-xs">
                        {p.size} 字{active ? " · 当前生效" : ""}
                      </div>
                    </div>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      title="编辑预设"
                      onClick={() => void openPresetEdit(p)}
                    >
                      <PencilIcon className="size-3.5" />
                    </Button>
                    <Button
                      size="sm"
                      variant={active ? "secondary" : "outline"}
                      disabled={savingPreset || active}
                      onClick={() => selectArmorPreset(String(p.id))}
                    >
                      {active ? "已生效" : "应用"}
                    </Button>
                    <Button
                      size="icon-sm"
                      variant="ghost"
                      className="text-destructive"
                      title="删除预设"
                      onClick={() => setPresetDeleteTarget(p)}
                    >
                      <Trash2Icon className="size-3.5" />
                    </Button>
                  </div>
                );
              })
            )}
          </div>
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setPresetManageOpen(false);
                openPresetCreate();
              }}
            >
              新建预设
            </Button>
            <Button variant="outline" onClick={() => setPresetManageOpen(false)}>
              关闭
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>

      <AlertDialog open={presetDeleteTarget !== null} onOpenChange={(open) => !open && setPresetDeleteTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>删除预设「{presetDeleteTarget?.name}」？</AlertDialogTitle>
            <AlertDialogDescription>
              只删除预设本身；已经写入的破甲文本不会变。删除后无法恢复。
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={presetSaving}>取消</AlertDialogCancel>
            <AlertDialogAction onClick={confirmDeletePreset} disabled={presetSaving}>
              {presetSaving ? "删除中…" : "删除"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
