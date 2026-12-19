"use client";

import { createElement, useEffect, useRef, useState } from "react";

import Link from "next/link";
import { useRouter } from "next/navigation";

import { AlertTriangle, ArrowRight, Eye, EyeOff, ShieldCheck } from "lucide-react";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogClose, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

import "./login.css";

// 底部跑马灯文案（纯装饰，不含任何版本信息）。
const TICKER_WORDS = [
  "ARTEX",
  "执行有据，漏洞可见",
  "AGENTS × TOOLS",
  "EVIDENCE FIRST",
  "DESKTOP + MOBILE",
  "SELF-HOSTED",
  "自主渗透测试控制台",
];

// 主视觉两张图（Cindy 首页同款双图），点击切换 + 每 10 秒自动轮播。
const HERO_SLIDES = [
  { src: "/artex/hero-girl.webp", alt: "ARTEX 主视觉 · 黑发女孩与黑猫" },
  { src: "/artex/hero-girl-2.webp", alt: "ARTEX 主视觉 · 回眸" },
];
const HERO_INTERVAL_MS = 10_000;

// 登录人机验证（Cap）公开配置，由 /api/auth/status 下发；后端未配置时为 null。
type CaptchaConfig = { enabled: boolean; site_key: string; api_endpoint: string };

export default function LoginPage() {
  const router = useRouter();
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [checking, setChecking] = useState(true);
  const [agreed, setAgreed] = useState(false);
  const [termsOpen, setTermsOpen] = useState(false);
  const [readToEnd, setReadToEnd] = useState(false);
  const [guestMode, setGuestMode] = useState(false);
  const [guestEnabled, setGuestEnabled] = useState(false);
  const [showPassword, setShowPassword] = useState(false);
  const termsBodyRef = useRef<HTMLDivElement>(null);
  const passwordRef = useRef<HTMLInputElement>(null);
  const [heroIndex, setHeroIndex] = useState(0);
  const heroTimerRef = useRef<number | null>(null);
  const [captcha, setCaptcha] = useState<CaptchaConfig | null>(null);
  const [captchaToken, setCaptchaToken] = useState("");
  const [captchaWidgetReady, setCaptchaWidgetReady] = useState(false);
  const [captchaError, setCaptchaError] = useState("");
  const capWidgetRef = useRef<HTMLElement | null>(null);

  // 主视觉轮播：每 10 秒自动切到下一张；点击图片立即切换并重新计时。
  useEffect(() => {
    heroTimerRef.current = window.setInterval(() => {
      setHeroIndex((i) => (i + 1) % HERO_SLIDES.length);
    }, HERO_INTERVAL_MS);
    return () => {
      if (heroTimerRef.current !== null) window.clearInterval(heroTimerRef.current);
    };
  }, []);

  function handleHeroToggle() {
    setHeroIndex((i) => (i + 1) % HERO_SLIDES.length);
    if (heroTimerRef.current !== null) {
      window.clearInterval(heroTimerRef.current);
      heroTimerRef.current = window.setInterval(() => {
        setHeroIndex((i) => (i + 1) % HERO_SLIDES.length);
      }, HERO_INTERVAL_MS);
    }
  }

  // 滚动到条款底部（含无需滚动即可完整展示的情况）方可点击「同意」。
  function handleTermsScroll() {
    const el = termsBodyRef.current;
    if (!el) return;
    if (el.scrollTop + el.clientHeight >= el.scrollHeight - 8) setReadToEnd(true);
  }

  useEffect(() => {
    if (!termsOpen) return;
    // 打开时重置，并处理内容本就不足一屏、无法触发滚动的场景。
    setReadToEnd(false);
    const el = termsBodyRef.current;
    if (el && el.scrollHeight <= el.clientHeight + 8) setReadToEnd(true);
  }, [termsOpen]);

  useEffect(() => {
    // 已登录直接进主界面（静态导出下无 middleware 代劳这层跳转）。
    const token = auth.getToken();
    if (token) {
      // localStorage 可能仍有凭据但 cookie 已丢失。先同步，再发起全新请求，
      // 避免服务端守卫或路由缓存把跳转送回仍处于 checking 状态的登录页。
      auth.setToken(token);
      window.location.replace("/function/tasks");
      return;
    }
    api
      .authStatus()
      .then(({ initialized, guest_enabled, captcha: captchaCfg }) => {
        if (!initialized) router.replace("/setup");
        setGuestEnabled(Boolean(guest_enabled));
        if (captchaCfg?.enabled && captchaCfg.site_key && captchaCfg.api_endpoint) {
          setCaptcha({
            enabled: true,
            site_key: captchaCfg.site_key,
            api_endpoint: captchaCfg.api_endpoint,
          });
        }
      })
      .catch(() => setError("无法连接到后端服务"))
      .finally(() => setChecking(false));
  }, [router]);

  // 桌面端保留自动聚焦；触屏设备不自动聚焦，避免一打开页面就弹出键盘、顶掉登录按钮。
  useEffect(() => {
    if (checking) return;
    if (typeof window === "undefined") return;
    if (window.matchMedia("(hover: hover) and (pointer: fine)").matches) {
      passwordRef.current?.focus();
    }
  }, [checking]);

  // 加载自托管的 Cap 验证组件（cap-widget）及其 WASM 求解器。
  // 只有后端启用了人机验证才加载；脚本来自本站 /artex/cap/，不依赖外部 CDN。
  useEffect(() => {
    if (!captcha?.enabled || typeof window === "undefined") return;
    let cancelled = false;
    const w = window as unknown as Record<string, unknown>;
    // 必须在组件开始求解前设置：把求解器指向本站静态文件（原版默认走 jsDelivr）。
    w.CAP_CUSTOM_WASM_URL = "/artex/cap/cap_wasm_bg.wasm";
    w.CAP_CUSTOM_HASHWX_URL = "/artex/cap/hashwx.wasm";
    const markReady = () => {
      if (!cancelled) setCaptchaWidgetReady(true);
    };
    if (window.customElements?.get("cap-widget")) {
      markReady();
      return;
    }
    let script = document.querySelector<HTMLScriptElement>("script[data-artex-cap-widget]");
    if (script) {
      script.addEventListener("load", markReady);
      return () => {
        cancelled = true;
        script?.removeEventListener("load", markReady);
      };
    }
    script = document.createElement("script");
    script.src = "/artex/cap/cap-widget.min.js";
    script.async = true;
    script.dataset.artexCapWidget = "1";
    script.addEventListener("load", markReady);
    script.addEventListener("error", () => {
      if (!cancelled) setCaptchaError("人机验证组件加载失败，请刷新页面重试");
    });
    document.head.appendChild(script);
    return () => {
      cancelled = true;
      script?.removeEventListener("load", markReady);
    };
  }, [captcha?.enabled]);

  // 订阅组件事件：求解成功拿到一次性 token；出错/重置时清空。
  useEffect(() => {
    if (!captcha?.enabled || !captchaWidgetReady) return;
    const el = capWidgetRef.current;
    if (!el) return;
    // 隐藏组件右下角的 "Cap" 署名链接（登录卡空间有限，视觉上只保留验证状态）。
    // 组件会在初始化与每次求解时把该链接重新挂回阴影 DOM，用观察器即时移除；
    // 组件本身的 Apache-2.0 许可与版权声明仍随 /artex/cap/LICENSE 保留。
    const shadow = el.shadowRoot;
    const hideCredits = () => {
      shadow?.querySelectorAll(".credits").forEach((node) => node.remove());
    };
    let creditsObserver: MutationObserver | null = null;
    if (shadow) {
      creditsObserver = new MutationObserver(hideCredits);
      creditsObserver.observe(shadow, { childList: true, subtree: true });
      hideCredits();
    }
    const onSolve = (event: Event) => {
      const detail = (event as CustomEvent<{ token?: string }>).detail;
      setCaptchaToken(typeof detail?.token === "string" ? detail.token : "");
      setCaptchaError("");
      hideCredits();
    };
    const onError = (event: Event) => {
      const detail = (event as CustomEvent<{ code?: string; message?: string }>).detail;
      setCaptchaToken("");
      setCaptchaError("人机验证未完成，请点击验证框重试");
      if (detail?.code) console.warn("[cap] error:", detail.code, detail.message ?? "");
    };
    const onReset = () => setCaptchaToken("");
    el.addEventListener("solve", onSolve);
    el.addEventListener("error", onError);
    el.addEventListener("reset", onReset);
    return () => {
      el.removeEventListener("solve", onSolve);
      el.removeEventListener("error", onError);
      el.removeEventListener("reset", onReset);
      creditsObserver?.disconnect();
    };
  }, [captcha?.enabled, captchaWidgetReady]);

  // 重置验证组件（登录失败后 token 已被核销，必须重新验证）。
  function resetCaptcha() {
    setCaptchaToken("");
    const el = capWidgetRef.current as (HTMLElement & { reset?: () => void }) | null;
    try {
      el?.reset?.();
    } catch {
      // 组件尚未升级完成时忽略
    }
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (!agreed) {
      setError("请先阅读并同意《使用须知》");
      return;
    }
    if (captcha?.enabled && !captchaToken) {
      setError("请先完成人机验证");
      return;
    }
    setLoading(true);
    setError("");
    try {
      const { token } = await api.login(
        guestMode ? "guest" : "ARTEX",
        password,
        captcha?.enabled ? captchaToken : undefined,
      );
      auth.setToken(token);
      window.location.replace(guestMode ? "/function/tasks?guest=1" : "/function/tasks");
    } catch (e) {
      const msg = e instanceof Error ? e.message : "";
      if (msg.includes("人机验证") || msg.includes("登录失败次数过多") || msg.includes("暂不可用")) {
        // 验证失败 / 被限速 / 服务暂不可用：直接展示后端给出的具体原因
        setError(msg);
      } else {
        setError(
          msg.includes("游客入口未开启")
            ? "游客入口未开启"
            : guestMode
              ? "游客密码错误"
              : "用户名或密码错误",
        );
      }
      // 任何一次登录失败后旧 token 都已失效（一次性核销），重置验证框等待重新验证
      if (captcha?.enabled) resetCaptcha();
    } finally {
      setLoading(false);
    }
  }

  if (checking) {
    return (
      <div
        role="status"
        className="flex min-h-dvh items-center justify-center bg-[#09090b] font-mono text-xs tracking-[0.18em] text-[#8f97a6]"
      >
        正在检查登录状态…
      </div>
    );
  }

  return (
    <div className="artex-login">
      {/* 背景层：近黑底 + 网格 */}
      <div className="al-sky" aria-hidden="true" />
      <div className="al-grid" aria-hidden="true" />

      {/* 顶栏：品牌 + 站内导航 + 状态（不展示版本号） */}
      <header className="al-topbar">
        <Link href="/login" className="al-brand" aria-label="ARTEX">
          <svg viewBox="0 0 32 32" fill="none" aria-hidden="true">
            <rect x="1" y="1" width="30" height="30" rx="8" fill="#f43d3f" />
            <path d="M11 8l13 8-13 8V8z" fill="#0a090c" />
          </svg>
          <span>ARTEX.</span>
          <small>// CONSOLE</small>
        </Link>

        <nav className="al-nav" aria-label="主导航">
          <Link href="/dashboard">总览</Link>
          <Link href="/function/tasks">任务</Link>
          <Link href="/function/findings">漏洞发现</Link>
          <Link href="/system/kb">知识库</Link>
          <Link href="/system/settings">系统</Link>
        </nav>

        <div className="al-top-right">
          <span className="al-pill">
            <span className="al-dot" aria-hidden="true" />
            SECURE
          </span>
          <span className="al-top-meta">ARTEX CONSOLE</span>
        </div>
      </header>

      <main className="al-layout">
        <section className="al-hero" aria-label="ARTEX">
          {/* 主视觉：Cindy 首页两张女孩原图，点击切换，每 10 秒自动轮播 */}
          <button
            type="button"
            className="al-art"
            onClick={handleHeroToggle}
            aria-label={`切换主视觉图片（当前第 ${heroIndex + 1} 张，共 ${HERO_SLIDES.length} 张）`}
            title="点击切换图片"
          >
            {HERO_SLIDES.map((slide, idx) => (
              // eslint-disable-next-line @next/next/no-img-element
              <img
                key={slide.src}
                src={slide.src}
                alt={slide.alt}
                draggable={false}
                decoding="async"
                className={idx === heroIndex ? "is-active" : undefined}
              />
            ))}
            <span className="al-art-dots" aria-hidden="true">
              {HERO_SLIDES.map((slide, idx) => (
                <i key={slide.src} className={idx === heroIndex ? "is-active" : undefined} />
              ))}
            </span>
          </button>

          <div className="al-side-label" aria-hidden="true">
            ARTEX — AUTONOMOUS PENTEST CONSOLE // EVIDENCE READY
          </div>

          <div className="al-copy">
            <div className="al-micro">
              <b>// 01</b>&nbsp;CONSIDER IT DONE
            </div>
            <div className="al-wordmark" aria-label="ARTEX">
              ART<span className="al-accent">EX</span>
              <span className="al-block" aria-hidden="true" />
            </div>
            <h2 className="al-tagline">
              执行有据，<em>漏洞可见。</em>
            </h2>
            <p className="al-desc">自主渗透测试控制台。多 Agent 协作、任务与流量证据闭环，让每一次发现都有据可查。</p>
            <div className="al-meta" aria-hidden="true">
              <span>
                <i>✦</i>AGENTS × TOOLS
              </span>
              <span>
                <i>✦</i>EVIDENCE FIRST
              </span>
              <span>
                <i>✦</i>DESKTOP + MOBILE
              </span>
              <span>
                <i>✦</i>SELF-HOSTED
              </span>
            </div>
          </div>
        </section>

        <aside className="al-login-panel" aria-label="登录">
          <div className="al-card">
            <div className="al-kicker">SECURE ACCESS // CONSOLE</div>
            <h1 className="al-title">{guestMode ? "游客只读访问" : "登录到工作台"}</h1>
            <p className="al-sub">
              {guestMode ? "输入游客密码，只读浏览 ARTEX" : "使用管理员密码进入 ARTEX"}
            </p>

            <form onSubmit={handleSubmit} className="al-form" noValidate={false}>
              <div className="al-field">
                <label htmlFor="username" className="al-label">
                  用户名
                </label>
                <input id="username" value={guestMode ? "guest" : "ARTEX"} readOnly className="al-input" />
              </div>

              <div className="al-field">
                <label htmlFor="password" className="al-label">
                  密码
                </label>
                <div className="al-password-wrap">
                  <input
                    id="password"
                    type={showPassword ? "text" : "password"}
                    value={password}
                    onChange={(e) => setPassword(e.target.value)}
                    ref={passwordRef}
                    placeholder={guestMode ? "请输入游客密码" : "请输入密码"}
                    autoComplete="off"
                    autoCapitalize="off"
                    autoCorrect="off"
                    spellCheck={false}
                    className="al-input al-input-password"
                  />
                  <button
                    type="button"
                    onClick={() => setShowPassword((v) => !v)}
                    aria-label={showPassword ? "隐藏密码" : "显示密码"}
                    title={showPassword ? "隐藏密码" : "显示密码"}
                    className="al-eye"
                  >
                    {showPassword ? <EyeOff aria-hidden="true" /> : <Eye aria-hidden="true" />}
                  </button>
                </div>
              </div>

              {captcha?.enabled && (
                <div className="al-captcha">
                  {createElement("cap-widget", {
                    ref: (node: HTMLElement | null) => {
                      capWidgetRef.current = node;
                    },
                    "data-cap-api-endpoint": captcha.api_endpoint,
                    "data-cap-theme": "dark",
                    "data-cap-lang": "zh-cn",
                    "data-cap-i18n-initial-state": "点击完成人机验证",
                    "data-cap-i18n-verifying-label": "正在验证…",
                    "data-cap-i18n-solved-label": "验证通过",
                    "data-cap-i18n-error-label": "验证失败，点击重试",
                    "data-cap-i18n-verify-again-label": "重新验证",
                  })}
                  {captchaError && (
                    <p className="al-captcha-error" role="alert">
                      {captchaError}
                    </p>
                  )}
                </div>
              )}

              <div>
                <div className="al-agree">
                  <Checkbox
                    id="agree-terms"
                    checked={agreed}
                    onCheckedChange={(v) => setAgreed(v === true)}
                    className="al-checkbox"
                  />
                  <label htmlFor="agree-terms" className="al-agree-label">
                    我已阅读并同意
                    <button type="button" onClick={() => setTermsOpen(true)}>
                      《用户服务协议》
                    </button>
                    和
                    <button type="button" onClick={() => setTermsOpen(true)}>
                      《隐私政策》
                    </button>
                  </label>
                </div>
                <p className="al-agree-note">
                  确认后在此浏览器长期有效，仅在协议修订后需重新确认。直接点登录也会先打开阅读。
                </p>
              </div>

              {error && (
                <p className="al-error" role="alert">
                  {error}
                </p>
              )}

              <button
                type="submit"
                disabled={loading || !password || !agreed || (Boolean(captcha?.enabled) && !captchaToken)}
                className="al-submit"
              >
                {loading ? "登录中…" : guestMode ? "以游客身份查看" : "登录"}
                <ArrowRight aria-hidden="true" />
              </button>
            </form>

            {guestEnabled && (
              <div className="al-guest">
                <span>还没有账号?</span>
                <button
                  type="button"
                  onClick={() => {
                    setGuestMode((v) => !v);
                    setPassword("");
                    setError("");
                  }}
                >
                  {guestMode ? "返回管理员登录" : "游客只读访问"}
                  <ArrowRight aria-hidden="true" />
                </button>
              </div>
            )}

            <div className="al-foot">
              <span className="al-foot-links">
                <span>© 2026 ARTEX</span>
                <button type="button" onClick={() => setTermsOpen(true)}>
                  使用须知
                </button>
                <a href="https://t.me/laoweiARTEX" target="_blank" rel="noreferrer">
                  联系客服
                </a>
              </span>
              <span>AUTONOMOUS CONSOLE</span>
            </div>
          </div>
        </aside>
      </main>

      {/* 底部跑马灯（纯装饰，不含任何版本信息） */}
      <div className="al-ticker" aria-hidden="true">
        <div className="al-marquee">
          {[0, 1].map((copy) => (
            <span className="al-marquee-group" key={copy}>
              {/* 每组把词条重复两遍：单组宽度足以覆盖 4K 屏，-50% 位移循环时不会露空 */}
              {[...TICKER_WORDS, ...TICKER_WORDS].map((word, index) => (
                <span key={`${copy}-${index}`}>
                  {word}
                  <i>✦</i>
                </span>
              ))}
            </span>
          ))}
        </div>
      </div>


      <Dialog open={termsOpen} onOpenChange={setTermsOpen}>
        <DialogContent className="gap-0 p-0 sm:max-w-2xl">
          <DialogHeader className="flex-row items-center gap-3 border-b px-6 py-4">
            <div className="flex size-10 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary">
              <ShieldCheck className="size-5" />
            </div>
            <div className="space-y-0.5">
              <DialogTitle className="text-base">ARTEX 使用须知与免责声明</DialogTitle>
              <p className="text-xs text-muted-foreground">
                版本 v1.0 · 生效日期 2026-09-18 · 请在登录前完整阅读以下全部条款
              </p>
            </div>
          </DialogHeader>

          <div
            ref={termsBodyRef}
            onScroll={handleTermsScroll}
            className="max-h-[60vh] space-y-5 overflow-y-auto px-6 py-5 text-sm leading-relaxed text-muted-foreground"
          >
            <p className="rounded-lg border bg-muted/40 p-3 text-foreground/80">
              本《使用须知与免责声明》（以下简称"本声明"）是您与 ARTEX
              项目作者及贡献者之间就使用本软件所达成的约定。请您在使用前审慎阅读、充分理解各条款内容，特别是以粗体或色块标注的免责、责任限制及禁止性条款。
              <span className="font-medium text-foreground">
                {" "}
                一旦您下载、安装、访问或以任何方式使用本软件，即视为您已阅读、理解并同意接受本声明的全部约束。
              </span>
            </p>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  1
                </span>
                第一条 · 定义与开源许可
              </h4>
              <p className="pl-7">
                本软件（ARTEX）是一款基于 GNU Affero General Public License
                v3.0（AGPL-3.0）发布的开源程序。您可依据该协议自由使用、复制、修改和分发本软件；但任何衍生作品（包括通过网络向第三方提供的在线服务）均须同样以
                AGPL-3.0 协议开源并向使用者公开对应的完整源代码。AGPL-3.0 完整条款以随附的 LICENSE 文件为准。
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  2
                </span>
                第二条 · 授权使用范围
              </h4>
              <p className="pl-7">
                本软件仅供个人学习、代码研究、安全技术原理探讨，以及在您自行搭建的本地隔离环境中进行技术验证之用，适用于学习、学术研究、代码审阅等非攻击性、非破坏性用途。除本条明确许可的情形外，您不得将本软件用于任何其他目的。
              </p>
            </section>

            <section className="space-y-2">
              <h4 className="flex items-center gap-2 font-medium text-destructive">
                <span className="flex size-5 items-center justify-center rounded-md bg-destructive/10 text-xs font-semibold text-destructive">
                  3
                </span>
                <AlertTriangle className="size-4" />
                第三条 · 禁止行为
              </h4>
              <ul className="ml-7 list-decimal space-y-1.5 rounded-lg border border-destructive/20 bg-destructive/5 p-3 pl-8 text-foreground/80 marker:text-destructive/70">
                <li>
                  严禁对任何网站、线上服务、他人或第三方所有的联网系统发起扫描、探测、利用或攻击（无论是否已获得授权、是否为您自有资产）；
                </li>
                <li>严禁将本软件用于任何实际的渗透测试、攻防对抗、红蓝演练或生产环境；</li>
                <li>严禁将本软件用于非法入侵、数据窃取、勒索、拒绝服务（DoS/DDoS）或任何破坏性、犯罪性活动；</li>
                <li>严禁移除、篡改或规避本软件及其输出中的任何版权、许可或安全提示信息；</li>
                <li>严禁从事任何违反您所在国家或地区法律、法规及监管规定的行为。</li>
              </ul>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  4
                </span>
                第四条 · 知识产权
              </h4>
              <p className="pl-7">
                本软件的著作权及相关知识产权归项目作者及贡献者所有，并在 AGPL-3.0
                协议约定的范围内向您授予相应权利。除该协议明确授予的权利外，本声明未以明示或默示方式授予您任何其他权利。
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  5
                </span>
                第五条 · 数据与隐私
              </h4>
              <p className="pl-7">
                本软件为可自行部署的开源程序，作者不运营任何集中式服务、亦不会收集或上传您的使用数据。您在使用过程中产生、处理或接触的一切数据，均由您自行掌控并负责其合法性与安全性；因数据处理不当引发的任何后果由您自行承担。
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  6
                </span>
                第六条 · 合规与法律责任
              </h4>
              <p className="pl-7">
                您应自行遵守所在国家或地区关于网络安全、数据安全与个人信息保护、计算机犯罪等方面的全部法律法规（在中国大陆包括但不限于《网络安全法》《数据安全法》《个人信息保护法》及相关司法解释）。
                <span className="font-medium text-foreground">
                  {" "}
                  因您违反上述法律法规或本声明约定而产生的一切法律责任与后果，均由您本人独立承担，与本软件作者及贡献者无关。
                </span>
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  7
                </span>
                第七条 · 免责声明与责任限制
              </h4>
              <p className="pl-7">
                本软件按"现状（AS IS）"与"现有（AS
                AVAILABLE）"状态提供，不附带任何明示或默示的担保，包括但不限于对适销性、特定用途适用性、准确性及不侵权的担保。在适用法律允许的最大范围内，本软件作者及贡献者不对因使用或无法使用本软件（无论使用方式是否得当）而导致的任何直接、间接、偶然、特殊或后果性损失承担责任，包括但不限于数据丢失、系统损坏、业务中断、利润损失或法律纠纷。
              </p>
            </section>

            <section className="space-y-1.5">
              <h4 className="flex items-center gap-2 font-medium text-foreground">
                <span className="flex size-5 items-center justify-center rounded-md bg-muted text-xs font-semibold text-muted-foreground">
                  8
                </span>
                第八条 · 条款变更与最终解释
              </h4>
              <p className="pl-7">
                作者有权根据法律法规或项目发展需要不时更新本声明，更新后的版本将随项目发布并自公布之日起生效；您继续使用本软件即视为接受修订后的条款。在法律允许的范围内，本声明的最终解释权归项目作者所有。若本声明任一条款被认定为无效，不影响其余条款的效力。
              </p>
            </section>
          </div>

          <DialogFooter className="mx-0 mb-0 flex-col items-stretch gap-2 rounded-b-xl px-6 sm:flex-row sm:items-center sm:justify-between">
            <p className="text-xs text-muted-foreground">
              {readToEnd ? "您已浏览全部条款" : "请将条款滚动至底部后再确认"}
            </p>
            <DialogClose asChild>
              <Button
                type="button"
                disabled={!readToEnd}
                onClick={() => {
                  setAgreed(true);
                  setError("");
                }}
              >
                我已阅读并同意全部条款
              </Button>
            </DialogClose>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </div>
  );
}
