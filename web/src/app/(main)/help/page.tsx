import Link from "next/link";

import {
  ArrowRightIcon,
  BookOpenIcon,
  BugIcon,
  NetworkIcon,
  RadarIcon,
  RocketIcon,
  ShieldAlertIcon,
  SquareTerminalIcon,
  TargetIcon,
} from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Separator } from "@/components/ui/separator";

/**
 * 上手说明页。
 *
 * 注意：这个页面**只写操作说明，绝不写任何口令 / 密钥 / 连接串**。
 * 常见翻车方式：这类说明页把数据库口令与登录口令写进了正文，而页面本身又是
 * 免认证的公开路由 —— 等于把钥匙挂在墙上。这里放在 (main) 组内，未登录看不到，
 * 内容也全是纯操作描述。
 */

const STEPS = [
  {
    n: 1,
    title: "填目标",
    body: "在仪表盘的「快速开始」里填目标地址，例如 example.com 或 1.2.3.4。不用写 http://，平台会自己补。",
  },
  {
    n: 2,
    title: "选模式",
    body: "不知道选哪个就点第一个「我不确定 · 全流程」。想只摸底就选「先侦察」，想直取后台就选「打后台」。",
  },
  {
    n: 3,
    title: "点开始",
    body: "之后它会自己跑。到「对话」页能看实时过程，到「任务」页能看状态、复制结论、出报告。",
  },
];

const MODES = [
  ["我不确定 · 全流程", "默认选项。先侦察摸清家底，再按发现逐层推进。"],
  ["先侦察", "只做资产发现与信息收集，不发起任何利用。"],
  ["拿权限", "找可利用入口，成功后建立立足点并记录复现步骤。"],
  ["打后台", "定位登录入口、试弱口令、查认证绕过与越权。"],
  ["拖数据库", "证明能读到数据即可，不批量导出业务数据。"],
  ["取订单料", "只取他人订单与支付数据（卡号/有效期/CVV），绕过\"只能看自己订单\"的限制。"],
  ["留后门", "在已有权限上建立持续访问，同时记录清理方式。"],
  ["打内网", "从外网立足点横向：摸网段、找域控/数据库/运维面板，取得内网主机权限。"],
  ["打到出金", "还原出款链路（通道/限额/风控/对账）→ 拿商户凭证 → 实际下发代付或提现，以到账为准。"],
  ["全流程", "外网打点 → 内网横向 → 核心目标，一路到底。"],
];

const PAGES = [
  { icon: TargetIcon, name: "任务", body: "一次作业的账本：状态、引擎模式、目标进度、失败原因、出报告。" },
  { icon: NetworkIcon, name: "资产", body: "跨任务共享的资产真值库（域名→子域→服务→端点），带测试覆盖度。" },
  { icon: BugIcon, name: "漏洞", body: "确认过的 finding + 证据；可复测、可改处置状态。" },
  { icon: BookOpenIcon, name: "知识库", body: "打过的 PoC 与结论，按目标检索复用；命中会带出当时的判据。" },
  { icon: SquareTerminalIcon, name: "WebShell / C2", body: "拿到入口之后的会话管理与命令下发。" },
  { icon: RadarIcon, name: "内网作战", body: "立足点会话、多层隧道、凭据台账、内网拓扑一张图。" },
  { icon: ShieldAlertIcon, name: "拦截与审批", body: "危险命令的放行规则，以及谁批准了什么 —— 出了问题查这里。" },
];

export default function HelpPage() {
  return (
    <div className="flex flex-1 flex-col gap-4 pb-6">
      <div>
        <h1 className="text-lg font-semibold tracking-tight">上手说明</h1>
        <p className="text-xs text-muted-foreground">
          三步就能跑起来 · 下面这些页面按你实际会用到它们的顺序排
        </p>
      </div>

      {/* 三步 */}
      <div className="grid gap-3 sm:grid-cols-3">
        {STEPS.map((s) => (
          <Card key={s.n} className="gap-2">
            <CardHeader className="pb-0">
              <CardTitle className="flex items-center gap-2 text-sm">
                <span className="flex size-5 items-center justify-center rounded bg-primary/15 text-[11px] font-semibold text-primary">
                  {s.n}
                </span>
                {s.title}
              </CardTitle>
            </CardHeader>
            <CardContent>
              <p className="text-xs leading-relaxed text-muted-foreground">{s.body}</p>
            </CardContent>
          </Card>
        ))}
      </div>

      {/* 模式 */}
      <Card className="gap-2">
        <CardHeader className="pb-0">
          <CardTitle className="flex items-center gap-1.5 text-sm">
            <RocketIcon className="size-3.5 text-primary" />
            七个模式分别做什么
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-1.5">
          {MODES.map(([name, body], i) => (
            <div key={name} className="flex items-start gap-2 text-xs">
              <Badge variant={i === 0 ? "default" : "secondary"} className="mt-0.5 shrink-0 text-[10px]">
                {name}
              </Badge>
              <span className="text-muted-foreground">{body}</span>
            </div>
          ))}
          <p className="mt-1 text-[11px] text-muted-foreground">
            模式只决定「给 AI 的目标描述」，跑起来之后它怎么走是按图上的发现自己决定的 ——
            不满意可以随时在对话里叫停或改方向。
          </p>
        </CardContent>
      </Card>

      {/* 页面地图 */}
      <Card className="gap-2">
        <CardHeader className="pb-0">
          <CardTitle className="text-sm">页面地图 · 每个菜单干什么</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {PAGES.map((p) => (
            <div key={p.name} className="flex items-start gap-2">
              <p.icon className="mt-0.5 size-3.5 shrink-0 text-muted-foreground" />
              <div className="text-xs">
                <span className="font-medium">{p.name}</span>
                <span className="ml-1.5 text-muted-foreground">{p.body}</span>
              </div>
            </div>
          ))}
        </CardContent>
      </Card>

      {/* FAQ */}
      <Card className="gap-2">
        <CardHeader className="pb-0">
          <CardTitle className="text-sm">常见问题</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2 text-xs">
          <div>
            <span className="font-medium">数据库起不来？</span>
            <span className="ml-1.5 text-muted-foreground">
              先跑「诊断」，看端口（默认 15433）有没有被占；再看解压路径是不是纯英文。中文路径会让 initdb 直接失败。
            </span>
          </div>
          <Separator className="my-0.5" />
          <div>
            <span className="font-medium">杀软报毒？</span>
            <span className="ml-1.5 text-muted-foreground">
              平台自带渗透工具（fscan / mimikatz / 各种 ELF），被杀软判定很正常。把 data\tools、redteam\toolkit、pgsql 三个目录加白名单即可。
            </span>
          </div>
          <Separator className="my-0.5" />
          <div>
            <span className="font-medium">任务跑一半卡住？</span>
            <span className="ml-1.5 text-muted-foreground">
              到「对话」里问它现在卡在哪；也可以在系统设置里加大心跳间隔。弱模型容易钻牛角尖，换强一点的模型差别很大。
            </span>
          </div>
          <Separator className="my-0.5" />
          <div>
            <span className="font-medium">想让它打内网？</span>
            <span className="ml-1.5 text-muted-foreground">
              先把立足点登记到「内网作战」，再部署隧道（suo5 / chisel 自动选型）。之后 worker 的流量会自动走隧道。
              注意：范围外的新网段需要你在任务详情里手动批准扩 scope。
            </span>
          </div>
        </CardContent>
      </Card>

      <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
        <ArrowRightIcon className="size-3" />
        <Link href="/dashboard" className="underline-offset-2 hover:text-foreground hover:underline">
          回仪表盘，从「快速开始」建第一个任务
        </Link>
      </div>
    </div>
  );
}
