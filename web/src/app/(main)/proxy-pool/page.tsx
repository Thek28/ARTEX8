"use client";

// IP 代理池页：网关账密 / 静态代理 → 生成节点 → 启用后 agent 自动换 IP。
//
// 为什么需要这个页：
//   打靶时目标 WAF 会按来源 IP 封（403/429/人机验证）。以前只能手改 global_proxy
//   或换 VPS，现在贴一个订阅链接就有几十个节点可用，被封了自动换下一个。
//
// 三层状态在这里能看清：
//   1. 订阅层  —— 拉到了几个节点
//   2. 进程层  —— mihomo 是否在跑、监听哪个本地端口
//   3. 节点层  —— 每个节点的延迟、哪个在用
//
// 关键交互约束：
//   · 「拉取」只解析不启用，让用户先看清有多少节点，避免订阅错还静默生效
//   · 「启用」才拉起 mihomo 并写 global_proxy
//   · 测速/切换都要求已启用（没进程时无意义）

import * as React from "react";
import {
  ActivityIcon,
  CircleDotIcon,
  Globe2Icon,
  Loader2Icon,
  NetworkIcon,
  PlayIcon,
  PlusIcon,
  RadarIcon,
  RefreshCwIcon,
  ShuffleIcon,
  SquareIcon,
  ZapIcon,
} from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Input } from "@/components/ui/input";
import type { ProxyUpstreamCandidate } from "@/lib/types";
import { Label } from "@/components/ui/label";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Switch } from "@/components/ui/switch";
import { api, type ProxyPoolState } from "@/lib/api";
import { notifyEgressChanged } from "@/lib/egress";

// 常用国家/地区。CLIProxy 支持 ISO 3166-1 全量，这里列主要的；
// 冷门地区也能用 —— 后端接受任意两字母代码。
const COMMON_REGIONS: [string, string][] = [
  ["Rand", "全球随机"], ["US", "美国"], ["JP", "日本"], ["SG", "新加坡"],
  ["HK", "中国香港"], ["TW", "中国台湾"], ["KR", "韩国"], ["GB", "英国"],
  ["DE", "德国"], ["FR", "法国"], ["NL", "荷兰"], ["CA", "加拿大"],
  ["AU", "澳大利亚"], ["SE", "瑞典"], ["CH", "瑞士"], ["IT", "意大利"],
  ["ES", "西班牙"], ["BR", "巴西"], ["IN", "印度"], ["TH", "泰国"],
  ["VN", "越南"], ["MY", "马来西亚"], ["ID", "印尼"], ["PH", "菲律宾"],
  ["TR", "土耳其"], ["AE", "阿联酋"], ["RU", "俄罗斯"], ["MX", "墨西哥"],
];

export default function ProxyPoolPage() {
  const [st, setSt] = React.useState<ProxyPoolState | null>(null);
  // 池类型：gateway（网关账密）| static（静态代理）
  const [kind, setKind] = React.useState<"gateway" | "static">("gateway");
  // 网关表单
  const [gwHost, setGwHost] = React.useState("");
  const [gwPort, setGwPort] = React.useState("3010");
  const [gwUser, setGwUser] = React.useState("");
  // 账号 + 地区 + 会话类型：比手填一长串 username 直观
  const [gwAccount, setGwAccount] = React.useState("");
  const [gwRegion, setGwRegion] = React.useState("Rand");
  const [gwSession, setGwSession] = React.useState("sticky");
  const [gwPass, setGwPass] = React.useState("");
  const [gwNodes, setGwNodes] = React.useState("10");
  const [gwDur, setGwDur] = React.useState("15");
  const [gwScheme, setGwScheme] = React.useState("http");
  // 前置代理：连网关前先经它出去（CLIProxy 拒绝大陆 IP 直连时用）
  const [gwUpstream, setGwUpstream] = React.useState("");
  // 粘贴接入串：服务商控制台给的是 curl 一长串（代理地址 + -U "账号:密码"），
  // 拆成 10 个字段很烦且容易错（账号里还夹着 -region-/-sid-/-t- 参数）。
  // 这里让用户整串贴进来，自动解析后回填下面所有字段。
  const [gwPaste, setGwPaste] = React.useState("");
  // 手动字段默认收起：地址/端口/账号/密码/地区/会话/时长全都能从上一步的
  // 接入串里解析出来，展开只是为了微调（换地区、改节点数）。
  const [gwAdvanced, setGwAdvanced] = React.useState(false);

  // 前置代理拆成 4 个字段，而不是一个 URL 输入框 ——
  // 长效静态 ISP（ClipProxy 那种）给的是「IP:端口 + 用户名 + 密码」，
  // 让用户自己拼 http://user:pass@host:port 很容易漏编码
  // （密码里带 @ / : / # 就废了）。这里分开填，保存时再拼并做 URL 编码。
  const [upScheme, setUpScheme] = React.useState("http");
  const [upHostPort, setUpHostPort] = React.useState("");
  // 「识别本机」：扫一遍常见代理端口，点候选直接填进上面四栏。
  // 用户换了客户端或改了端口，不用自己翻软件设置查端口号。
  const [detecting, setDetecting] = React.useState(false);
  const [detected, setDetected] = React.useState<ProxyUpstreamCandidate[]>([]);
  const [upUser, setUpUser] = React.useState("");
  const [upPass, setUpPass] = React.useState("");

  // URL → 4 字段（回填）。解析失败就整串塞进 host:port，不丢用户数据。
  React.useEffect(() => {
    const raw = (gwUpstream || "").trim();
    if (!raw) return;
    try {
      const u = new URL(raw);
      setUpScheme(u.protocol.replace(":", "") || "http");
      setUpHostPort(u.port ? `${u.hostname}:${u.port}` : u.hostname);
      setUpUser(decodeURIComponent(u.username || ""));
      setUpPass(decodeURIComponent(u.password || ""));
    } catch {
      setUpHostPort(raw);
    }
  }, [gwUpstream]);

  // 4 字段 → URL（保存用）。host:port 空就返回空串（= 直连）。
  async function detectUpstream() {
    setDetecting(true);
    setDetected([]);
    try {
      const r = await api.detectProxyUpstream();
      const items = r.items || [];
      setDetected(items);
      if (items.length === 0) {
        toast.warning("没找到可用的本机代理", {
          description: "确认 Clash / v2rayN 之类已经启动；也可以手动填 IP:端口。",
        });
      }
    } catch (e) {
      toast.error("识别失败：" + (e as Error).message);
    } finally {
      setDetecting(false);
    }
  }

  function applyCandidate(url: string) {
    try {
      const u = new URL(url);
      setUpScheme(u.protocol.replace(":", "") || "http");
      setUpHostPort(u.port ? `${u.hostname}:${u.port}` : u.hostname);
      toast.success("已填入 " + u.host);
    } catch {
      setUpHostPort(url);
    }
  }

  const composedUpstream = React.useMemo(() => {
    const hp = upHostPort.trim();
    if (!hp) return "";
    const scheme = ["http", "https", "socks5"].includes(upScheme) ? upScheme : "http";
    const u = upUser.trim();
    const p = upPass;
    if (!u) return `${scheme}://${hp}`;
    return `${scheme}://${encodeURIComponent(u)}:${encodeURIComponent(p)}@${hp}`;
  }, [upScheme, upHostPort, upUser, upPass]);
  // 静态代理由用户粘贴清单（每行一条），这里只存原文
  const [stLines, setStLines] = React.useState("");

  const [loading, setLoading] = React.useState(false);
  const [busy, setBusy] = React.useState<string>("");
  const [initialized, setInitialized] = React.useState(false);

  const reload = React.useCallback(async (silent = false, probe = false) => {
    try {
      const s = await api.proxyPoolState(probe);
      setSt(s);
      if (!initialized) {
        setKind(
            // 订阅模式已移除：老配置里 kind=subscription 的一律按网关展示
            // （它们本来就是靠内置前置拉机场节点，那条路已经下线）
            s.kind === "static" ? "static" : "gateway",
          );
        if (s.gateway) {
          setGwHost(s.gateway.host || "");
          setGwPort(String(s.gateway.port || 3010));
          setGwUser(s.gateway.username || "");
          setGwAccount(s.gateway.account || "");
          setGwRegion(s.gateway.region || "Rand");
          setGwSession(s.gateway.session_type || "sticky");
          // 密码不回填明文（后端也不返回），留空表示"不修改"
          setGwNodes(String(s.gateway.node_count || 10));
          setGwDur(String(s.gateway.duration || 15));
          setGwScheme(s.gateway.scheme || "http");
          const gwUp = (s.gateway && s.gateway.upstream) || "";
          setGwUpstream(gwUp);
          if (s.static) {
            setStLines(s.static.lines || "");
            setUpScheme(s.static.scheme || "http");
            // 静态池的前置代理也复用同一组 4 字段回填，但**只在网关没填时**补位。
            // 原来是无条件覆盖：static.upstream 里只要有个旧值（比如早先留下的
            // 7892），每次进页面都会把用户刚给网关切好的 7897 顶掉，看起来像
            // 「填了保存不上」。
            if (!gwUp && s.static.upstream) setGwUpstream(s.static.upstream);
          }
        }
        setInitialized(true);
      }
    } catch (e) {
      if (!silent) toast.error(`读取状态失败：${(e as Error).message}`);
    }
  }, [initialized]);

  React.useEffect(() => {
    reload();
    // 有进程在跑时 5 秒刷一次，否则 20 秒 —— 避免无谓轮询
    const iv = setInterval(() => reload(true), st?.mihomo_running ? 5000 : 20000);
    return () => clearInterval(iv);
  }, [reload, st?.mihomo_running]);

  // parseGatewayPaste 解析服务商给的接入串。支持：
  //   curl -x us.xxx.io:3010 -U "acct-region-Rand-sid-abc-t-5:pass"
  //   curl --socks5 us.xxx.io:3010 -U "acct:pass"
  //   http://acct:pass@us.xxx.io:3010 ｜ socks5://acct:pass@us.xxx.io:3010
  //   acct:pass@us.xxx.io:3010 ｜ us.xxx.io:3010
  function parseGatewayPaste(raw: string) {
    let s = raw.trim();
    // 只在「整串被同一对引号包住」时剥掉外层引号。
    // 早先写成 replace(/^["']|["']$/g,"") 会把 `-U "账号:密码"` 的右引号吃掉，
    // 导致引号不配对、正则回退到 (\S+) 分支，账号里就多出一个前引号。
    if (s.length > 1 && /^["']/.test(s) && s[0] === s[s.length - 1]) {
      s = s.slice(1, -1).trim();
    }
    if (!s) return null;
    const out = { scheme: "http", host: "", port: "", user: "", pass: "" };
    const splitHP = (v: string) => {
      const t = v.replace(/^[a-z0-9]+:\/\//i, "").replace(/\/.*$/, "");
      const i = t.lastIndexOf(":");
      if (i > 0 && /^\d+$/.test(t.slice(i + 1))) {
        out.host = t.slice(0, i);
        out.port = t.slice(i + 1);
      } else {
        out.host = t;
      }
    };
    const splitCred = (c: string) => {
      const i = c.indexOf(":");
      if (i > 0) {
        out.user = c.slice(0, i);
        out.pass = c.slice(i + 1);
      } else {
        out.user = c;
      }
    };

    // ① curl 命令
    if (/^curl\b/i.test(s)) {
      const socksTarget = s.match(/--socks5(?:-hostname)?\s+["']?([^\s"']+)["']?/i);
      const proxyTarget = s.match(/(?:^|\s)(?:-x|--proxy)\s+["']?([^\s"']+)["']?/i);
      const cred = s.match(/(?:^|\s)(?:-U|--proxy-user)\s+(?:"([^"]+)"|'([^']+)'|(\S+))/i);
      const target = socksTarget?.[1] || proxyTarget?.[1] || "";
      if (socksTarget || /^socks5:\/\//i.test(target)) out.scheme = "socks5";
      if (!target) return null;
      splitHP(target);
      const c = cred ? cred[1] || cred[2] || cred[3] || "" : "";
      if (c) splitCred(c);
      return out;
    }

    // ② scheme://[user:pass@]host[:port]（后面的 /path 忽略）
    const urlM = s.match(/^([a-z0-9]+):\/\/(?:([^@/]+)@)?([^/?#]+)/i);
    if (urlM) {
      out.scheme = /socks/i.test(urlM[1]) ? "socks5" : "http";
      if (urlM[2]) {
        const c = urlM[2];
        const i = c.indexOf(":");
        if (i > 0) {
          out.user = decodeURIComponent(c.slice(0, i));
          out.pass = decodeURIComponent(c.slice(i + 1));
        } else {
          out.user = decodeURIComponent(c);
        }
      }
      splitHP(urlM[3]);
      return out;
    }

    // ③ user:pass@host:port（密码里可能有 @，取最后一个 @ 分隔）
    const at = s.lastIndexOf("@");
    if (at > 0) {
      splitCred(s.slice(0, at));
      splitHP(s.slice(at + 1));
      return out;
    }

    // ④ host:port
    splitHP(s);
    return out.host ? out : null;
  }

  function applyGatewayPaste() {
    const r = parseGatewayPaste(gwPaste);
    if (!r || !r.host) {
      toast.error("没解析出网关地址", {
        description: "支持 curl -x/-U、http://账号:密码@地址:端口、地址:端口",
      });
      return;
    }
    setGwHost(r.host);
    setGwPort(r.port || "3010");
    setGwUser(r.user);
    setGwPass(r.pass);
    setGwScheme(r.scheme);
    // 账号交给后端洗净（它会剥掉 -region-/-sid-/-t-），这里留空避免拼两次
    setGwAccount("");
    // 从完整用户名里回填地区，让界面显示跟实际一致
    const rm = r.user.match(/-region-([A-Za-z]+)/i);
    if (rm) {
      const code = rm[1].toLowerCase() === "rand" ? "Rand" : rm[1].toUpperCase();
      setGwRegion(code);
    }
    // 带了固定 sid 说明是粘性会话；只有 region 没 sid 的是轮换
    setGwSession(/-sid-|-st-/i.test(r.user) ? "sticky" : "rotating");
    toast.success(`已解析：${r.scheme}://${r.host}:${r.port || "3010"}`);
  }

  async function handleSaveGateway() {
    const host = gwHost.trim();
    const account = gwAccount.trim() || gwUser.trim();
    if (!host) return toast.error("请填网关地址");
    if (!account) return toast.error("请填账号");
    // 密码留空 = 沿用已保存的（后端不返回明文，所以改地区/节点数时不用重输）
    const hasSavedGateway = !!st?.gateway?.host;
    if (!gwPass.trim() && !hasSavedGateway) return toast.error("请填密码");
    setBusy("gateway");
    try {
      const r = await api.proxyPoolSetGateway({
        host,
        port: Number(gwPort) || 3010,
        username: account,
        account,
        region: gwRegion,
        session_type: gwSession,
        password: gwPass,
        duration: Number(gwDur) || 15,
        node_count: Number(gwNodes) || 10,
        scheme: gwScheme,
        upstream: composedUpstream,
      });
      toast.success(`已生成 ${r.count} 个出口节点`);
      setBusy("");
      await reload(true);
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
      setBusy("");
    }
  }

  async function handleSaveStatic() {
    if (!stLines.trim()) return toast.error("请先粘贴代理清单");
    setBusy("static");
    try {
      const r = await api.proxyPoolSetStatic({
        lines: stLines,
        scheme: upScheme,
        upstream: composedUpstream,
      });
      const errs = (r as { errors?: string[] }).errors ?? [];
      if (errs.length > 0) {
        toast.warning(`导入 ${r.count} 条，${errs.length} 行失败`, {
          description: errs.slice(0, 3).join("；"),
        });
      } else {
        toast.success(`已导入 ${r.count} 个静态出口节点`);
      }
      setBusy("");
      await reload(true);
    } catch (e) {
      toast.error(`导入失败：${(e as Error).message}`);
      setBusy("");
    }
  }

  async function handleRefreshGateway() {
    setBusy("refresh-gw");
    try {
      const r = await api.proxyPoolRefreshGateway();
      toast.success(`已换一批 IP（${r.count} 个新出口）`);
      notifyEgressChanged();
      setBusy("");
      await reload(true, true);
    } catch (e) {
      toast.error(`换 IP 失败：${(e as Error).message}`);
      setBusy("");
    }
  }

  async function handleRotateSID() {
    setBusy("rotate-sid");
    try {
      const r = await api.proxyPoolRotateSID();
      toast.success(`已换出口 IP（节点 ${r.node}）`);
      notifyEgressChanged();
      setBusy("");
      await reload(true, true);
    } catch (e) {
      toast.error(`换 sid 失败：${(e as Error).message}`);
      setBusy("");
    }
  }

  async function handleToggleAutoSwitch(next: boolean) {
    setBusy("autoswitch");
    try {
      await api.proxyPoolSetAutoSwitch(next);
      toast.success(next ? "已开启：命中封禁自动换节点" : "已关闭自动切换");
      await reload(true);
    } catch (e) {
      toast.error(`设置失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  async function handleEnable() {
    setBusy("enable");
    try {
      const r = await api.proxyPoolEnable();
      toast.success(`代理池已启用 · 当前节点 ${r.current_node || "-"}`);
      notifyEgressChanged();  // 让顶栏「出口 IP」立刻重新探测
      await reload(true);
    } catch (e) {
      toast.error(`启用失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  async function handleDisable() {
    setBusy("disable");
    try {
      const r = await api.proxyPoolDisable();
      toast.success(r.restored_proxy
        ? `代理池已停用，出口恢复为 ${r.restored_proxy}`
        : "代理池已停用，出口恢复直连");
      notifyEgressChanged();
      await reload(true);
    } catch (e) {
      toast.error(`停用失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  async function handleTest() {
    setBusy("test");
    try {
      const r = await api.proxyPoolTest();
      if (r.mode === "tcp") {
        toast.success(`${r.alive}/${r.total} 个节点 TCP 可达（未启用，仅连通性）`);
      } else {
        toast.success(`${r.alive}/${r.total} 个节点可用`);
      }
      await reload();
    } catch (e) {
      toast.error(`测速失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  async function handleRotate() {
    setBusy("rotate");
    try {
      const r = await api.proxyPoolRotate();
      toast.success(`已切到 ${r.switched_to}`);
      notifyEgressChanged();
      await reload(true);
    } catch (e) {
      toast.error(`切换失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  async function handleSwitch(name: string) {
    setBusy(`switch:${name}`);
    try {
      const r = await api.proxyPoolSwitch(name);
      toast.success(`已固定到 ${r.current_node || name}`);
      notifyEgressChanged();
      await reload(true);
    } catch (e) {
      toast.error(`切换失败：${(e as Error).message}`);
    } finally {
      setBusy("");
    }
  }

  const nodes = st?.nodes ?? [];
  const alive = nodes.filter((n) => n.alive).length;
  const running = st?.mihomo_running ?? false;
  const enabled = st?.enabled ?? false;

  function delayTone(d: number) {
    if (d <= 0) return "text-muted-foreground";
    if (d < 400) return "text-emerald-500";
    if (d < 900) return "text-amber-500";
    return "text-[#cf3f42]";
  }

  // 节点列表：订阅型与网关型各显示一份（内容取自当前池），
  // 切换 tab 时列表跟着进到对应面板里，避免「上面切了类型、下面还停着另一套」的错觉。
  const nodesCard = (
        <Card className="min-h-0 flex-1">
          <CardHeader className="pb-2">
            <div className="flex items-center justify-between gap-2">
              <CardTitle className="text-base">节点（{nodes.length}）</CardTitle>
              <div className="flex items-center gap-1">
                {/* 测延迟：不用滚到下面的操作区，拉完订阅就能点。
                    走 mihomo 的 delay 接口，所以必须先启用（没进程就测不了）。 */}
                <label className="flex cursor-pointer items-center gap-1.5 text-xs">
                  <Switch
                    checked={!!st?.auto_switch}
                    onCheckedChange={handleToggleAutoSwitch}
                    disabled={busy === "autoswitch"}
                  />
                  <span className="text-muted-foreground">封禁自动换</span>
                </label>
                <Button
                  size="sm"
                  variant="outline"
                  className="h-7 text-xs"
                  onClick={handleTest}
                  disabled={!!busy || nodes.length === 0}
                  title={
                    running
                      ? "逐个节点测真实代理延迟"
                      : "未启用：只测 TCP 连通性（能筛掉死节点，但不代表代理可用）"
                  }
                >
                  {busy === "test" ? (
                    <Loader2Icon className="size-3.5 animate-spin" />
                  ) : (
                    <ActivityIcon className="size-3.5" />
                  )}
                  测延迟
                </Button>
                {st?.active_name ? (
                  <Button
                    size="sm"
                    variant="ghost"
                    className="h-7 text-xs"
                    onClick={() => handleSwitch("")}
                    disabled={!running || !!busy}
                  >
                    取消手动固定
                  </Button>
                ) : null}
              </div>
            </div>
          </CardHeader>
          <CardContent className="p-0">
            {nodes.length === 0 ? (
              <div className="text-muted-foreground flex items-center justify-center py-16 text-sm">
                {kind === "gateway"
                  ? "还没有节点，先填网关账密并点「生成节点」。"
                  : "还没有节点，先在上方贴订阅地址并点「拉取」。"}
              </div>
            ) : (
              <ScrollArea className="h-[min(60vh,520px)]">
                <table className="w-full text-xs">
                  <thead className="bg-muted/40 sticky top-0 backdrop-blur">
                    <tr className="text-muted-foreground">
                      <th className="px-4 py-2 text-left font-medium">节点</th>
                      <th className="px-2 py-2 text-left font-medium">服务器</th>
                      <th className="px-2 py-2 text-right font-medium">延迟</th>
                      <th className="px-2 py-2 text-center font-medium">状态</th>
                      <th className="px-4 py-2 text-right font-medium">操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {nodes.map((n) => {
                      const isCur = st?.current_node === n.name;
                      return (
                        <tr
                          key={`${n.name}-${n.server}:${n.port}`}
                          className={
                            "border-t transition-colors hover:bg-muted/30 " +
                            (isCur ? "bg-emerald-500/5" : "")
                          }
                        >
                          <td className="max-w-[280px] px-4 py-2">
                            <div className="flex min-w-0 items-center gap-2">
                              {isCur ? (
                                <ZapIcon className="size-3 shrink-0 text-emerald-500" />
                              ) : (
                                <span className="size-3 shrink-0" />
                              )}
                              <span className="truncate font-medium" title={n.name}>
                                {n.name}
                              </span>
                            </div>
                          </td>
                          <td className="text-muted-foreground px-2 py-2 font-mono">
                            {n.server}:{n.port}
                          </td>
                          <td className={"px-2 py-2 text-right tabular-nums " + delayTone(n.delay)}>
                            {n.delay > 0 ? `${n.delay}ms` : n.delay < 0 ? "超时" : "—"}
                          </td>
                          <td className="px-2 py-2 text-center">
                            {n.alive ? (
                              <Badge variant="secondary" className="text-[10px]">
                                可用
                              </Badge>
                            ) : n.delay < 0 ? (
                              <Badge variant="destructive" className="text-[10px]">
                                不可用
                              </Badge>
                            ) : (
                              <span className="text-muted-foreground text-[10px]">未测</span>
                            )}
                          </td>
                          <td className="px-4 py-2 text-right">
                            <Button
                              size="sm"
                              variant="ghost"
                              className="h-6 px-2 text-[11px]"
                              disabled={!running || !!busy || isCur}
                              onClick={() => handleSwitch(n.name)}
                            >
                              {busy === `switch:${n.name}` ? "切换中" : "用这个"}
                            </Button>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </ScrollArea>
            )}
          </CardContent>
        </Card>
  );

  return (
    <div className="flex flex-col gap-4 p-4 lg:p-6">
      {/* 顶部：订阅 + 开关 */}
      <Card>
        <CardHeader className="pb-3">
          <CardTitle className="flex items-center gap-2 text-base">
            <NetworkIcon className="size-4" />
            IP 代理池
          </CardTitle>
          <CardDescription>
            节点由内置 mihomo 转成本地 SOCKS5。启用后 agent 的目标流量全部走代理池，
            遇到封禁自动换下一个节点。
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <Tabs
            value={kind}
            onValueChange={(v) => setKind(v as "gateway" | "static")}
            className="flex flex-col gap-3"
          >
            <TabsList className="w-fit">
              <TabsTrigger value="gateway">网关账密</TabsTrigger>
              <TabsTrigger value="static">静态代理</TabsTrigger>
            </TabsList>

            

            <TabsContent value="gateway" className="mt-0 flex flex-col gap-3">
              <div className="rounded-lg border bg-muted/20 px-3 py-2">
                <p className="text-sm font-medium">网关账密</p>
                <p className="text-muted-foreground mt-0.5 text-xs">
                  填服务商给的网关地址和账号密码（CLIProxy / IPIDEA 这类），每个 sid 对应一条独立出口 IP。
                  服务商拒绝大陆 IP 直连网关时，在「前置代理」里填一个能出国的本地代理。
                </p>
              </div>
            <div className="flex flex-col gap-3">
              {/* 粘贴接入串：服务商给的是 curl 一长串，整串贴进来自动拆字段 */}
              <div className="rounded-lg border border-dashed bg-muted/10 px-3 py-2.5">
                <Label htmlFor="gw-paste" className="text-xs font-medium">
                  粘贴接入串（自动填下面所有字段）
                </Label>
                <div className="mt-1.5 flex flex-col gap-2 sm:flex-row sm:items-center">
                  <Input
                    id="gw-paste"
                    value={gwPaste}
                    onChange={(e) => setGwPaste(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        applyGatewayPaste();
                      }
                    }}
                    placeholder='curl -x us2.cliproxy.io:3010 -U "账号-region-Rand-sid-xxx-t-5:密码"'
                    className="w-full font-mono text-xs sm:max-w-[560px]"
                  />
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={applyGatewayPaste}
                    className="shrink-0"
                  >
                    解析填入
                  </Button>
                </div>
                <p className="text-muted-foreground mt-1.5 text-[11px] leading-relaxed">
                  支持 <code className="font-mono">curl -x</code> /{" "}
                  <code className="font-mono">--socks5</code> 加{" "}
                  <code className="font-mono">-U</code>、
                  <code className="font-mono">http://账号:密码@地址:端口</code>、
                  <code className="font-mono">地址:端口</code>。sid 不用填，平台按下面的节点数自己生成。
                </p>
              </div>
              {/* 解析后的摘要 + 节点数 + 手动调整开关。
                  节点数留在外面不进折叠区：它是生成后唯一还会频繁改的参数
                  （50 条测速要 2-4 分钟，实际用 10-15 条就够），
                  收进去就变成"这个功能没了"。 */}
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-md bg-muted/30 px-3 py-2">
                <span className="min-w-0 text-xs">
                  {gwHost ? (
                    <span className="font-mono">
                      {gwScheme}://{gwHost}:{gwPort} ·{" "}
                      {(gwAccount || gwUser || "未填账号").split("-region-")[0]} · {gwRegion} ·{" "}
                      {gwSession === "rotating" ? "轮换 IP" : `粘性 ${gwDur || 15} 分钟`}
                    </span>
                  ) : (
                    <span className="text-muted-foreground">
                      还没填网关信息 —— 粘上面那行，或点右边手动填
                    </span>
                  )}
                </span>
                <div className="flex shrink-0 items-center gap-2">
                  <Label htmlFor="gw-nodes" className="text-xs whitespace-nowrap">
                    节点数
                  </Label>
                  <Input
                    id="gw-nodes"
                    value={gwSession === "rotating" ? "1" : gwNodes}
                    onChange={(e) => setGwNodes(e.target.value)}
                    placeholder="12"
                    className="h-7 w-16 font-mono text-xs"
                    disabled={gwSession === "rotating"}
                  />
                  <Button
                    size="sm"
                    variant="ghost"
                    onClick={() => setGwAdvanced((v) => !v)}
                    className="shrink-0 text-xs"
                  >
                    {gwAdvanced || !gwHost ? "收起手动字段" : "手动调整"}
                  </Button>
                </div>
              </div>
              {(gwAdvanced || !gwHost) && (
              <div className="flex flex-col gap-3">
                <div className="grid w-fit max-w-full gap-2 sm:grid-cols-[260px_100px]">
                  <div className="flex flex-col gap-1.5">
                    <Label htmlFor="gw-host">网关地址</Label>
                    <Input
                      id="gw-host"
                    value={gwHost}
                    onChange={(e) => setGwHost(e.target.value)}
                    placeholder="us2.cliproxy.io"
                    className="font-mono text-xs"
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="gw-port">端口</Label>
                  <Input
                    id="gw-port"
                    value={gwPort}
                    onChange={(e) => setGwPort(e.target.value)}
                    placeholder="3010"
                    className="font-mono text-xs"
                  />
                </div>
              </div>
              <div className="grid w-fit max-w-full gap-2 sm:grid-cols-[220px_200px]">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="gw-account">账号</Label>
                  <Input
                    id="gw-account"
                    value={gwAccount}
                    onChange={(e) => setGwAccount(e.target.value)}
                    placeholder="acct123"
                    className="font-mono text-xs"
                  />
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="gw-region">国家/地区</Label>
                  <select
                    id="gw-region"
                    value={gwRegion}
                    onChange={(e) => setGwRegion(e.target.value)}
                    className="border-input bg-background h-9 rounded-md border px-2 text-xs"
                  >
                    {COMMON_REGIONS.map(([code, label]) => (
                      <option key={code} value={code}>
                        {label}（{code}）
                      </option>
                    ))}
                  </select>
                </div>
              </div>
              <div className="grid w-fit max-w-full gap-2 sm:grid-cols-[280px_120px]">
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="gw-session">会话类型</Label>
                  <select
                    id="gw-session"
                    value={gwSession}
                    onChange={(e) => setGwSession(e.target.value)}
                    className="border-input bg-background h-9 rounded-md border px-2 text-xs"
                  >
                    <option value="sticky">粘性 IP（每条固定，可切换）</option>
                    <option value="rotating">轮换 IP（每次请求自动换）</option>
                  </select>
                </div>
                <div className="flex flex-col gap-1.5">
                  <Label htmlFor="gw-dur2">时长（分钟）</Label>
                  <Input
                    id="gw-dur2"
                    value={gwDur}
                    onChange={(e) => setGwDur(e.target.value)}
                    placeholder="15"
                    className="font-mono text-xs"
                    disabled={gwSession === "rotating"}
                  />
                </div>
              </div>
              <p className="text-muted-foreground text-xs">
                生成格式：<code>{gwAccount || "账号"}-region-{gwRegion}</code>
                {gwSession === "rotating"
                  ? "（轮换模式每次连接换 IP，只需 1 个节点）"
                  : `-sid-随机-t-${gwDur || 15}（每条 sid 一条独立 IP）`}
              </p>
              <div className="flex max-w-[320px] flex-col gap-1.5">
                <Label htmlFor="gw-pass">密码</Label>
                <Input
                  id="gw-pass"
                  type="password"
                  value={gwPass}
                  onChange={(e) => setGwPass(e.target.value)}
                  placeholder={st?.gateway?.host ? "已保存 · 留空表示不修改" : "网关密码"}
                  className="font-mono text-xs"
                />
              </div>
              <div className="flex max-w-[160px] flex-col gap-1.5">
                <Label htmlFor="gw-scheme">协议</Label>
                <select
                  id="gw-scheme"
                  value={gwScheme}
                  onChange={(e) => setGwScheme(e.target.value)}
                  className="border-input bg-background h-9 rounded-md border px-2 text-xs"
                >
                  <option value="http">HTTP</option>
                  <option value="https">HTTPS</option>
                  <option value="socks5">SOCKS5</option>
                </select>
              </div>
              </div>
              )}
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="up-hostport">前置代理（可选）</Label>
                {/* 拆成「协议 + IP:端口 + 用户名 + 密码」四栏。
                    长效静态 ISP 服务商（ClipProxy 之类）给的就是这四样，
                    直接照抄即可，不用自己拼 URL。 */}
                <div className="grid w-fit max-w-full gap-2 sm:grid-cols-[96px_240px]">
                  <select
                    value={upScheme}
                    onChange={(e) => setUpScheme(e.target.value)}
                    className="h-9 rounded-md border bg-background px-2 text-xs"
                    aria-label="前置代理协议"
                  >
                    <option value="http">HTTP</option>
                    <option value="socks5">SOCKS5</option>
                  </select>
                  <Input
                    id="up-hostport"
                    value={upHostPort}
                    onChange={(e) => setUpHostPort(e.target.value)}
                    placeholder="203.0.113.10:443"
                    className="font-mono text-xs"
                  />
                </div>
                {/* 自动识别：扫本机常见代理端口，点一下就能填好协议+IP:端口。
                    换客户端（clash/v2rayN/sing-box）或改过端口的就不用去翻设置页了。 */}
                <div className="flex flex-wrap items-center gap-2">
                  <Button
                    type="button"
                    size="sm"
                    variant="outline"
                    onClick={() => void detectUpstream()}
                    disabled={detecting}
                  >
                    <RadarIcon className="size-3.5" />
                    {detecting ? "识别中…" : "识别本机代理"}
                  </Button>
                  {detected.map((c) => (
                    <button
                      key={c.port}
                      type="button"
                      onClick={() => applyCandidate(c.url)}
                      className="rounded-md border border-dashed px-2 py-1 font-mono text-[11px] hover:bg-accent"
                      title={`点击填入 ${c.url}`}
                    >
                      {c.url.replace(/^https?:\/\//, "")} · {c.delay_ms}ms
                    </button>
                  ))}
                  {!detecting && detected.length === 0 && (
                    <span className="text-[11px] text-muted-foreground">
                      不知道自己的代理端口？点左边按钮自动扫
                    </span>
                  )}
                  <span className="text-[11px] text-muted-foreground">
                    改完点下方「保存并生成节点」才生效
                  </span>
                </div>
                <div className="grid w-fit max-w-full gap-2 sm:grid-cols-[240px_200px]">
                  <Input
                    value={upUser}
                    onChange={(e) => setUpUser(e.target.value)}
                    placeholder="用户名（留空 = 不认证）"
                    className="font-mono text-xs"
                    autoComplete="off"
                  />
                  <Input
                    value={upPass}
                    onChange={(e) => setUpPass(e.target.value)}
                    placeholder="密码"
                    type="password"
                    className="font-mono text-xs"
                    autoComplete="new-password"
                  />
                </div>
                {composedUpstream && (
                  <code className="block truncate rounded bg-muted/40 px-2 py-1 font-mono text-[11px] text-muted-foreground">
                    将使用 {composedUpstream.replace(/:[^:@/]*@/, ":****@")}
                  </code>
                )}
                <p className="text-muted-foreground text-xs">
                  连网关之前先经它出去。<strong>CLIProxy 这类服务会拒绝大陆 IP 直连网关</strong>
                  （报 <code>forbidden ip=… not supported</code>），填一个能出国的代理即可绕开。
                  <br />
                  支持长效静态 ISP（账密模式）：把服务商给的 IP:端口、用户名、密码填上就行。
                  留空表示直连。
                </p>
              </div>
              <p className="text-[11px] text-amber-600 dark:text-amber-500">
                改完网关地址/账号/前置代理后，必须点下面的按钮保存 —— 只填不点，配置不会落库。
              </p>
              <div className="flex flex-wrap gap-2">
                <Button onClick={handleSaveGateway} disabled={busy === "gateway"}>
                  {busy === "gateway" ? (
                    <Loader2Icon className="size-4 animate-spin" />
                  ) : (
                    <PlusIcon className="size-4" />
                  )}
                  {busy === "gateway" ? "保存中…" : "保存并生成节点"}
                </Button>
                {st?.kind === "gateway" && running ? (
                  <>
                    <Button variant="outline" onClick={handleRefreshGateway} disabled={busy === "refresh-gw"}>
                      {busy === "refresh-gw" ? (
                        <Loader2Icon className="size-4 animate-spin" />
                      ) : (
                        <RefreshCwIcon className="size-4" />
                      )}
                      换一批 IP
                    </Button>
                    <Button variant="outline" onClick={handleRotateSID} disabled={busy === "rotate-sid"}>
                      {busy === "rotate-sid" ? (
                        <Loader2Icon className="size-4 animate-spin" />
                      ) : (
                        <ShuffleIcon className="size-4" />
                      )}
                      换当前 sid
                    </Button>
                  </>
                ) : null}
              </div>
              <p className="text-muted-foreground text-xs">
                节点数决定池子里有多少条独立 IP。生成后点「启用」交给 mihomo 管理，
                被封时自动切下一个节点（= 换一条 IP）。
              </p>
            </div>
              {nodesCard}
            </TabsContent>

            <TabsContent value="static" className="mt-0 flex flex-col gap-3">
              <div className="rounded-md border border-border/60 bg-muted/30 px-3 py-2 text-xs text-muted-foreground">
                <strong>长效静态 ISP</strong>：服务商给的是「固定 IP:端口 + 账密」，
                一条一条买。粘贴清单即可，每行一条：
                <code className="ml-1">socks5://user:pass@1.2.3.4:443</code>
                　或　<code>1.2.3.4:8080|user|pass</code>
              </div>

              <div className="flex flex-col gap-1.5">
                <Label>代理清单</Label>
                <textarea
                  value={stLines}
                  onChange={(e) => setStLines(e.target.value)}
                  rows={8}
                  spellCheck={false}
                  className="w-full resize-y rounded-md border bg-background px-3 py-2 font-mono text-xs"
                  placeholder={"socks5://user:pass@203.0.113.10:443\n1.2.3.4:8080|user2|pass2"}
                />
                <p className="text-xs text-muted-foreground">
                  支持 <code>协议://用户:密码@IP:端口</code> 和 <code>IP:端口|用户|密码</code> 两种写法。
                  空行和 <code>#</code> 开头的注释行会被忽略。
                </p>
              </div>

              <div className="flex flex-col gap-1.5">
                <Label>默认协议（仅对 host:port|user|pass 那种写法生效）</Label>
                <select
                  value={upScheme}
                  onChange={(e) => setUpScheme(e.target.value)}
                  className="h-9 w-full rounded-md border bg-background px-2 text-xs sm:w-48"
                >
                  <option value="socks5">SOCKS5</option>
                  <option value="http">HTTP</option>
                  <option value="https">HTTPS</option>
                </select>
              </div>

              <div className="flex flex-col gap-1.5">
                <Label htmlFor="st-up-hostport">前置代理（强烈建议填）</Label>
                {/* ClipProxy 这类服务商的静态 IP 同样封大陆直连（403 Mainland China IP banned），
                    所以几乎必须挂一个能出国的前置。结构同网关模式。 */}
                <div className="grid w-fit max-w-full gap-2 sm:grid-cols-[96px_240px]">
                  <select
                    value="http"
                    disabled
                    className="h-9 rounded-md border bg-muted px-2 text-xs"
                    aria-label="静态池前置协议"
                  >
                    <option value="http">HTTP</option>
                  </select>
                  <Input
                    id="st-up-hostport"
                    value={upHostPort}
                    onChange={(e) => setUpHostPort(e.target.value)}
                    placeholder="127.0.0.1:7892"
                    className="font-mono text-xs"
                  />
                </div>
                <p className="text-xs text-muted-foreground">
                  留空 = 直连。这些静态 IP 大多拒绝大陆 IP，直连会 403 ——
                  填一个能出国的本地代理，每个节点都会自动挂 <code>dialer-proxy</code> 走它。
                </p>
              </div>

              <p className="text-[11px] text-amber-600 dark:text-amber-500">
                粘贴后点下面的按钮才算导入（含前置代理设置）。
              </p>
              <div className="flex flex-wrap gap-2">
                <Button onClick={handleSaveStatic} disabled={busy === "static"}>
                  {busy === "static" ? (
                    <Loader2Icon className="size-4 animate-spin" />
                  ) : (
                    <PlusIcon className="size-4" />
                  )}
                  {busy === "static" ? "保存中…" : "保存并导入节点"}
                </Button>
              </div>
            </TabsContent>
          </Tabs>

          {st?.last_error ? (
            <div className="rounded-md border border-destructive/40 bg-destructive/5 px-3 py-2 text-xs text-destructive">
              上次错误：{st.last_error}
            </div>
          ) : null}

          {/* 被自动剔除的坏节点：订阅里有一个配置不对的节点时，
              mihomo 会拒绝整份配置。平台剔掉它继续用其余的，
              这里把剔掉了什么告诉用户，否则他只会发现"节点少了一个"。 */}
          {st?.skipped?.length ? (
            <div className="rounded-md border border-amber-500/40 bg-amber-500/5 px-3 py-2 text-xs text-amber-700 dark:text-amber-400">
              已自动跳过 {st.skipped.length} 个无效节点：
              <ul className="mt-1 list-disc space-y-0.5 pl-4">
                {st.skipped.map((s) => (
                  <li key={s} className="break-all">{s}</li>
                ))}
              </ul>
            </div>
          ) : null}

          <div className="flex flex-wrap items-center gap-3 border-t pt-3">
            {enabled ? (
              <Button variant="destructive" onClick={handleDisable} disabled={busy === "disable"}>
                {busy === "disable" ? (
                  <Loader2Icon className="size-4 animate-spin" />
                ) : (
                  <SquareIcon className="size-4" />
                )}
                停用
              </Button>
            ) : (
              <Button onClick={handleEnable} disabled={busy === "enable" || nodes.length === 0}>
                {busy === "enable" ? (
                  <Loader2Icon className="size-4 animate-spin" />
                ) : (
                  <PlayIcon className="size-4" />
                )}
                启用
              </Button>
            )}
            <Button variant="outline" onClick={handleTest} disabled={!running || busy === "test"}>
              {busy === "test" ? (
                <Loader2Icon className="size-4 animate-spin" />
              ) : (
                <ActivityIcon className="size-4" />
              )}
              测速
            </Button>
            <Button variant="outline" onClick={handleRotate} disabled={!running || busy === "rotate"}>
              {busy === "rotate" ? (
                <Loader2Icon className="size-4 animate-spin" />
              ) : (
                <ShuffleIcon className="size-4" />
              )}
              换一个
            </Button>

            <div className="ml-auto flex items-center gap-4 text-xs">
              <span className="flex items-center gap-1.5">
                <CircleDotIcon
                  className={"size-3 " + (running ? "text-emerald-500" : "text-muted-foreground")}
                />
                {running ? "mihomo 运行中" : "mihomo 未启动"}
              </span>
              {running ? (
                <span className="text-muted-foreground font-mono">{st?.egress_url}</span>
              ) : null}
              <span className="text-muted-foreground">
                {alive}/{nodes.length} 可用
              </span>
            </div>
          </div>

          {st?.current_node ? (
            <div className="flex items-center gap-2 rounded-md bg-muted/50 px-3 py-2 text-xs">
              <ZapIcon className="size-3.5 text-emerald-500" />
              当前出口节点：
              <span className="font-medium">{st.current_node}</span>
              {st.active_name ? (
                <Badge variant="secondary" className="text-[10px]">
                  手动固定
                </Badge>
              ) : (
                <Badge variant="outline" className="text-[10px]">
                  自动选最快
                </Badge>
              )}
              <span className="text-muted-foreground ml-auto font-mono">
                global_proxy = {st.global_proxy || "(直连)"}
              </span>
            </div>
          ) : null}

          {/* 出口 IP：与顶栏「出口 IP」显示的是同一个值，两边必须对得上 */}
          {running ? (
            <div className="flex flex-wrap items-center gap-2 rounded-md border border-emerald-500/30 bg-emerald-500/5 px-3 py-2 text-xs">
              <Globe2Icon className="size-3.5 text-emerald-500" />
              <span className="text-muted-foreground">出口 IP</span>
              {st?.exit_ip ? (
                <span className="font-mono font-medium">{st.exit_ip}</span>
              ) : st?.exit_error ? (
                <span className="text-amber-600 dark:text-amber-400">
                  探测失败：{st.exit_error}
                </span>
              ) : (
                <span className="text-muted-foreground">探测中…</span>
              )}
              {st?.exit_checked_at ? (
                <span className="text-muted-foreground">
                  · {new Date(st.exit_checked_at).toLocaleTimeString("zh-CN")}
                </span>
              ) : null}
              <Button
                size="sm"
                variant="ghost"
                className="ml-auto h-6 px-2 text-[11px]"
                onClick={() => reload(true, true)}
                disabled={!!busy}
              >
                <RefreshCwIcon className="size-3" />
                重新探测
              </Button>
            </div>
          ) : null}
        </CardContent>
      </Card>

      {/* 日志（排错用） */}
      {running && st?.log_tail?.length ? (
        <Card>
          <CardHeader className="pb-2">
            <CardTitle className="text-sm">mihomo 日志</CardTitle>
          </CardHeader>
          <CardContent>
            <ScrollArea className="h-40">
              <pre className="whitespace-pre-wrap break-all font-mono text-[11px] leading-relaxed">
                {st.log_tail.slice(-60).join("\n")}
              </pre>
            </ScrollArea>
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
