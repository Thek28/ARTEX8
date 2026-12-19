"use client";

import * as React from "react";

import { PlusIcon, RefreshCwIcon, ServerIcon, TrashIcon, UploadIcon } from "lucide-react";
import { toast } from "sonner";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { VPSHost, VPSPatch } from "@/lib/types";

// VPS（跳板 / 监听宿主）
//
// 登记后 agent 经 vps_exec 在该机上执行命令（frps / 反弹监听 / 代理出口）；SSH 私钥由平台托管
// （只存服务端、接口只回掩码、绝不进模型上下文）；回调/监听地址优先用登记的 VPS IP。
export function VPSCard() {
  const [list, setList] = React.useState<VPSHost[]>([]);
  const [callbackHost, setCallbackHost] = React.useState("");
  const [loading, setLoading] = React.useState(true);
  const [open, setOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<VPSHost | null>(null);
  const [saving, setSaving] = React.useState(false);
  const [busyID, setBusyID] = React.useState("");

  // 表单
  const [label, setLabel] = React.useState("");
  const [host, setHost] = React.useState("");
  const [port, setPort] = React.useState("22");
  const [user, setUser] = React.useState("root");
  const [sshKey, setSshKey] = React.useState("");
  const [sshPassword, setSshPassword] = React.useState("");
  const [keyFileName, setKeyFileName] = React.useState(""); // 从文件读进来的私钥，记住文件名便于确认
  const [keyPath, setKeyPath] = React.useState("");
  const [note, setNote] = React.useState("");
  const [preferCallback, setPreferCallback] = React.useState(false);
  const [kind, setKind] = React.useState<"ssh" | "socks5">("ssh");
  const [socksUser, setSocksUser] = React.useState("");
  const [socksPassword, setSocksPassword] = React.useState("");
  const [preferEgress, setPreferEgress] = React.useState(false);

  const keyFileRef = React.useRef<HTMLInputElement>(null);

  const load = React.useCallback(() => {
    api
      .vpsList()
      .then((r) => {
        setList(r.vps ?? []);
        setCallbackHost(r.callback_host ?? "");
      })
      .catch((e) => toast.error(`读取 VPS 列表失败：${(e as Error).message}`))
      .finally(() => setLoading(false));
  }, []);

  React.useEffect(() => {
    load();
  }, [load]);

  const openCreate = () => {
    setEditing(null);
    setLabel("");
    setHost("");
    setPort("22");
    setUser("root");
    setSshKey("");
    setSshPassword("");
    setKeyFileName("");
    setKeyPath("");
    setNote("");
    setKind("ssh");
    setSocksUser("");
    setSocksPassword("");
    setPreferEgress(false);
    setPreferCallback(list.length === 0); // 第一台默认当回连/监听出口
    setOpen(true);
  };

  const openEdit = (v: VPSHost) => {
    setEditing(v);
    setLabel(v.label ?? "");
    setHost(v.host ?? "");
    setPort(String(v.port ?? 22));
    setUser(v.user ?? "root");
    setSshKey(""); // 编辑时不回显私钥/口令；留空 = 保留原值
    setSshPassword("");
    setKeyFileName("");
    setKeyPath(v.key_path ?? "");
    setNote(v.note ?? "");
    setKind(v.kind === "socks5" ? "socks5" : "ssh");
    setSocksUser(v.socks_user ?? "");
    setSocksPassword(""); // 不回显，留空 = 保留
    setPreferEgress(!!v.prefer_egress);
    setPreferCallback(!!v.prefer_callback);
    setOpen(true);
  };

  // 读私钥文件：内容直接填进私钥框（等价于手工粘贴），并记住文件名。
  const pickKeyFile = async (f: File | undefined | null) => {
    if (!f) return;
    try {
      const text = await f.text();
      if (!text.trim()) {
        toast.error(`${f.name} 是空文件`);
        return;
      }
      setSshKey(text);
      setKeyFileName(`${f.name}（${f.size} 字节）`);
      if (!/PRIVATE KEY/.test(text)) {
        toast.warning(`已读取 ${f.name}，但内容里没有 "PRIVATE KEY" —— 确认选的是私钥文件；带口令的私钥平台不支持`);
      } else if (/ENCRYPTED/.test(text)) {
        toast.warning(`已读取 ${f.name}：这是【带口令】的私钥，平台不支持，请用无口令版本`);
      } else {
        toast.success(`已读取 ${f.name}（${f.size} 字节），点「保存」即托管`);
      }
    } catch (e) {
      toast.error(`读取文件失败：${(e as Error).message}`);
    }
  };

  const switchKind = (k: "ssh" | "socks5") => {
    setKind(k);
    // 端口只在"还是另一种类型的默认值"时跟着换，避免覆盖手填的端口
    setPort((cur) => (cur === "" || cur === "22" || cur === "1080" ? (k === "socks5" ? "1080" : "22") : cur));
    if (k === "socks5") setPreferCallback(false); // SOCKS5 不参与"回调/监听"，它只管出网
  };

  const save = () => {
    const isSocks = kind === "socks5";
    const patch: VPSPatch = {
      kind,
      label: label.trim(),
      host: host.trim(),
      port: Math.max(1, Math.min(65535, Number(port) || (isSocks ? 1080 : 22))),
      note: note.trim(),
      enabled: true,
    };
    if (isSocks) {
      patch.socks_user = socksUser.trim();
      patch.prefer_egress = preferEgress;
      if (socksPassword) patch.socks_password = socksPassword;
    } else {
      patch.user = user.trim() || "root";
      patch.key_path = keyPath.trim();
      patch.prefer_callback = preferCallback;
    }
    // 私钥：只有真的填了新内容才提交（留空表示保留已托管的那把）。
    if (sshKey.trim()) patch.ssh_key = sshKey.trim();
    if (sshPassword) patch.ssh_password = sshPassword;
    setSaving(true);
    const p = editing ? api.vpsUpdate(editing.id, patch) : api.vpsCreate(patch);
    p.then(() => {
      toast.success(editing ? "已保存该 VPS" : "已登记 VPS（worker / 渗透测试 / 内网横向 可见 vps_exec）");
      setOpen(false);
      load();
    })
      .catch((e) => toast.error(`保存失败：${(e as Error).message}`))
      .finally(() => setSaving(false));
  };

  const check = (v: VPSHost) => {
    setBusyID(v.id);
    api
      .vpsCheck(v.id)
      .then((r) => (r.ok ? toast.success(`连通：${r.message.split("\n")[0]}`) : toast.error(`不通：${r.message}`)))
      .catch((e) => toast.error(`探活失败：${(e as Error).message}`))
      .finally(() => {
        setBusyID("");
        load();
      });
  };

  const remove = (v: VPSHost) => {
    if (!window.confirm(`删除 VPS「${v.label || v.host}」？\n（只删平台里的登记与托管的私钥，不动那台机器上的东西）`)) return;
    setBusyID(v.id);
    api
      .vpsDelete(v.id)
      .then(() => {
        toast.success("已删除登记");
        load();
      })
      .catch((e) => toast.error(`删除失败：${(e as Error).message}`))
      .finally(() => setBusyID(""));
  };

  return (
    <Card className="mb-4 break-inside-avoid md:mb-6">
      <CardHeader>
        <CardTitle className="flex items-center gap-2 text-base">
          <ServerIcon className="size-4" />
          VPS（跳板 / 监听宿主）
        </CardTitle>
        <CardDescription>
          agent 经 <b>vps_exec</b> 工具在选定 VPS 上执行命令（frps / 反弹监听 / 代理出口），
          ssh 密钥平台托管、不进模型上下文。登记后 <b>worker / 渗透测试 / 内网横向</b> 自动可见。
          回调 / 监听地址优先用 VPS IP。
          {callbackHost && (
            <>
              <br />
              当前回连主机：<code className="font-mono">{callbackHost}</code>
            </>
          )}
        </CardDescription>
      </CardHeader>
      <CardContent className="grid gap-3">
        {loading ? (
          <p className="text-muted-foreground text-xs">读取中…</p>
        ) : list.length === 0 ? (
          <p className="text-muted-foreground text-sm">未登记 VPS。</p>
        ) : (
          <ul className="grid gap-2">
            {list.map((v) => (
              <li key={v.id} className="flex flex-wrap items-center gap-2 rounded-md border px-3 py-2">
                <div className="min-w-0">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="truncate text-sm font-medium">{v.label || v.host}</span>
                    <Badge variant="outline">{v.kind === "socks5" ? "SOCKS5 出口" : "SSH 跳板"}</Badge>
                    {v.prefer_egress && <Badge variant="secondary">出口优先</Badge>}
                    {v.prefer_callback && v.kind !== "socks5" && <Badge variant="secondary">回调优先</Badge>}
                    {v.enabled === false && <Badge variant="outline">已停用</Badge>}
                    {v.kind === "socks5" ? (
                      v.has_socks_password ? (
                        <Badge variant="outline">口令已托管</Badge>
                      ) : (
                        <Badge variant="destructive">无口令</Badge>
                      )
                    ) : v.has_key ? (
                      <Badge variant="outline">密钥已托管</Badge>
                    ) : v.key_path ? (
                      <Badge variant="outline">密钥文件</Badge>
                    ) : v.has_password ? (
                      <Badge variant="outline">口令已托管</Badge>
                    ) : (
                      <Badge variant="destructive">无凭据</Badge>
                    )}
                    {v.last_check_at && v.last_check_at !== "1970-01-01T00:00:00Z" && (
                      <Badge variant={v.last_check_ok ? "secondary" : "destructive"}>
                        {v.last_check_ok ? "上次探活通" : "上次探活不通"}
                      </Badge>
                    )}
                  </div>
                  <div className="text-muted-foreground mt-0.5 font-mono text-xs">
                    {v.kind === "socks5"
                      ? `socks5://${v.socks_user || "-"}@${v.host}:${v.port}`
                      : `${v.user}@${v.host}:${v.port}`}
                    {v.note ? ` · ${v.note}` : ""}
                  </div>
                  {v.kind === "socks5" && v.last_check_msg ? (
                    <div className="text-muted-foreground mt-0.5 text-xs">上次探活：{v.last_check_msg}</div>
                  ) : null}
                </div>
                <div className="ml-auto flex items-center gap-1.5">
                  <Button
                    size="sm"
                    variant="outline"
                    disabled={busyID === v.id}
                    onClick={() => check(v)}
                  >
                    <RefreshCwIcon /> 测试
                  </Button>
                  <Button size="sm" variant="outline" onClick={() => openEdit(v)}>
                    编辑
                  </Button>
                  <Button
                    size="sm"
                    variant="ghost"
                    disabled={busyID === v.id}
                    onClick={() => remove(v)}
                  >
                    <TrashIcon /> 删除
                  </Button>
                </div>
              </li>
            ))}
          </ul>
        )}
        <div className="flex items-center justify-between gap-3">
          <span className="text-muted-foreground text-xs">
            私钥只存在平台数据库里，接口只回掩码；agent 拿不到私钥，只会经 vps_exec 使用它。
          </span>
          <Button size="sm" variant="outline" onClick={openCreate}>
            <PlusIcon /> 添加 VPS
          </Button>
        </div>
      </CardContent>

      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="max-w-lg">
          <DialogHeader>
            <DialogTitle>{editing ? "编辑 VPS" : "添加 VPS"}</DialogTitle>
            <DialogDescription>
              填目标可达的那台跳板机。凭据三选一：<b>无口令的 OpenSSH 私钥</b>（整段粘贴）、
              <b>平台本机上的密钥文件路径</b>、或<b>登录口令</b>（都填则优先私钥）。私钥可以点「选择私钥文件」直接上传，
              也可以粘贴；凭据只存平台数据库、不进模型上下文。
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-3">
            <div className="grid gap-1.5">
              <Label>类型</Label>
              <div className="flex items-center gap-1.5">
                <Button
                  size="sm"
                  variant={kind === "ssh" ? "default" : "outline"}
                  onClick={() => switchKind("ssh")}
                >
                  SSH 跳板
                </Button>
                <Button
                  size="sm"
                  variant={kind === "socks5" ? "default" : "outline"}
                  onClick={() => switchKind("socks5")}
                >
                  SOCKS5 出口
                </Button>
                <span className="text-muted-foreground text-xs">
                  {kind === "socks5"
                    ? "只有代理、没有 shell：给 agent 当出网出口用"
                    : "可执行命令（vps_exec），也能当监听/回调宿主"}
                </span>
              </div>
            </div>
            <div className="grid gap-1.5">
              <Label htmlFor="vps-label">名称</Label>
              <Input
                id="vps-label"
                value={label}
                onChange={(e) => setLabel(e.target.value)}
                placeholder="例如 vps-hk（留空则用主机名）"
              />
            </div>
            <div className="grid grid-cols-3 gap-3">
              <div className="col-span-2 grid gap-1.5">
                <Label htmlFor="vps-host">主机（IP / 域名）</Label>
                <Input
                  id="vps-host"
                  value={host}
                  onChange={(e) => setHost(e.target.value)}
                  placeholder="1.2.3.4"
                />
              </div>
              <div className="grid gap-1.5">
                <Label htmlFor="vps-port">端口</Label>
                <Input id="vps-port" value={port} onChange={(e) => setPort(e.target.value)} placeholder="22" />
              </div>
            </div>
            {kind === "socks5" && (
              <>
                <div className="grid gap-1.5">
                  <Label htmlFor="vps-socks-user">SOCKS5 账号</Label>
                  <Input
                    id="vps-socks-user"
                    value={socksUser}
                    onChange={(e) => setSocksUser(e.target.value)}
                    placeholder="dga02"
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="vps-socks-pw">SOCKS5 口令</Label>
                  <Input
                    id="vps-socks-pw"
                    type="password"
                    value={socksPassword}
                    onChange={(e) => setSocksPassword(e.target.value)}
                    placeholder={editing?.has_socks_password ? "已托管口令（留空 = 不修改）" : "口令"}
                    autoComplete="new-password"
                  />
                </div>
                <div className="flex items-center gap-3 border-t pt-3">
                  <Switch id="vps-egress" checked={preferEgress} onCheckedChange={setPreferEgress} />
                  <div className="grid gap-0.5">
                    <Label htmlFor="vps-egress" className="text-sm">出口优先</Label>
                    <span className="text-muted-foreground text-xs">
                      把它设为平台全局出口（打目标的流量都从它出去）；勾多台时按 id 取第一台
                    </span>
                  </div>
                </div>
              </>
            )}
            {kind === "ssh" && (
              <>
                <div className="grid gap-1.5">
                  <Label htmlFor="vps-user">用户名</Label>
                  <Input id="vps-user" value={user} onChange={(e) => setUser(e.target.value)} placeholder="root" />
                </div>
                <div className="grid gap-1.5">
                  <div className="flex items-center justify-between gap-2">
                    <Label htmlFor="vps-key">SSH 私钥</Label>
                    <div className="flex items-center gap-2">
                      {keyFileName && (
                        <span className="text-muted-foreground truncate text-xs">已读取：{keyFileName}</span>
                      )}
                      <Button size="sm" variant="outline" onClick={() => keyFileRef.current?.click()}>
                        <UploadIcon /> 选择私钥文件
                      </Button>
                    </div>
                  </div>
                  <input
                    ref={keyFileRef}
                    type="file"
                    className="hidden"
                    accept=".pem,.key,.txt,.ppk,text/plain,application/x-pem-file"
                    onChange={(e) => {
                      void pickKeyFile(e.target.files?.[0]);
                      e.target.value = ""; // 允许重复选同一个文件
                    }}
                  />
                  <Textarea
                    id="vps-key"
                    value={sshKey}
                    onChange={(e) => {
                      setSshKey(e.target.value);
                      setKeyFileName("");
                    }}
                    placeholder={
                      editing?.has_key
                        ? "已托管密钥（留空 = 不修改）；要换就整段粘贴，或点右上「选择私钥文件」"
                        : "点右上「选择私钥文件」，或直接粘贴整段私钥"
                    }
                    className="min-h-20 font-mono text-xs"
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="vps-password">或：登录口令</Label>
                  <Input
                    id="vps-password"
                    type="password"
                    value={sshPassword}
                    onChange={(e) => setSshPassword(e.target.value)}
                    placeholder={editing?.has_password ? "已托管口令（留空 = 不修改）" : "口令登录用；与私钥二选一"}
                    autoComplete="new-password"
                  />
                </div>
                <div className="grid gap-1.5">
                  <Label htmlFor="vps-keypath">或：密钥文件路径（平台本机）</Label>
                  <Input
                    id="vps-keypath"
                    value={keyPath}
                    onChange={(e) => setKeyPath(e.target.value)}
                    placeholder="D:\\keys\\vps_hk（与上面的私钥二选一；填了优先用它）"
                    className="font-mono text-xs"
                  />
                </div>
                <div className="flex items-center gap-3 border-t pt-3">
                  <Switch id="vps-prefer" checked={preferCallback} onCheckedChange={setPreferCallback} />
                  <div className="grid gap-0.5">
                    <Label htmlFor="vps-prefer" className="text-sm">回调优先</Label>
                    <span className="text-muted-foreground text-xs">
                      反弹 shell / 隧道的回连地址优先用它的 IP（未勾选任何一台时，默认用第一台启用的）
                    </span>
                  </div>
                </div>
              </>
            )}
          </div>
          <DialogFooter>
            <Button variant="ghost" onClick={() => setOpen(false)}>
              取消
            </Button>
            <Button
              disabled={saving || !host.trim() || (kind === "socks5" && !socksUser.trim())}
              onClick={save}
            >
              {saving ? "保存中…" : "保存"}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </Card>
  );
}
