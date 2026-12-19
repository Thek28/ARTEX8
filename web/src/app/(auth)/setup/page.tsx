"use client";

import { useEffect, useState } from "react";

import { useRouter } from "next/navigation";

import { ArrowRight } from "lucide-react";

import { CityScene } from "@/components/city-scene";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";
import { auth } from "@/lib/auth";

export default function SetupPage() {
  const router = useRouter();
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [checking, setChecking] = useState(true);
  // 查不到初始化状态时不能默认当成"未初始化"——那样会把初始化表单摆给一个
  // 其实已经设过密码的实例，用户照着填就会覆盖掉原密码。此时关闭入口。
  const [unavailable, setUnavailable] = useState(false);

  useEffect(() => {
    api
      .authStatus()
      .then(({ initialized }) => {
        if (initialized) router.replace("/login");
      })
      .catch((err) => {
        setError(err instanceof Error ? err.message : "无法连接到后端服务");
        setUnavailable(true);
      })
      .finally(() => setChecking(false));
  }, [router]);

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    if (password !== confirm) {
      setError("两次输入的密码不一致");
      return;
    }
    if (password.length < 8) {
      setError("密码长度至少 8 位");
      return;
    }
    setLoading(true);
    setError("");
    try {
      const { token } = await api.initPassword(password);
      auth.setToken(token);
      router.replace("/function/tasks");
    } catch (err) {
      setError(err instanceof Error ? err.message : "初始化失败");
    } finally {
      setLoading(false);
    }
  }

  if (checking) return null;

  return (
    <div className="relative flex h-dvh w-full overflow-hidden bg-[#07090d] text-[#e7eaef]">
      {/* ── 左：三幕场景（与登录页同一套） ─────────────────────────────── */}
      <div className="relative hidden flex-1 overflow-hidden lg:block">
        <CityScene />

        {/* eslint-disable-next-line @next/next/no-img-element */}
        <img
          src="/logo-light.png"
          alt="ARTEX"
          width={140}
          height={93}
          draggable={false}
          className="pointer-events-none absolute left-12 top-8 h-auto w-[140px] select-none"
        />

        <div className="absolute bottom-10 left-12 space-y-1 font-mono text-[11px] leading-relaxed text-[#8f97a6]/70">
          <div>39°41′ N · 75°02′ E</div>
          <div>SECTOR 04 · AUTONOMOUS PENTEST</div>
        </div>
      </div>

      {/* ── 右：设置密码面板 ────────────────────────────────────────────── */}
      <div className="relative flex h-full w-full flex-col border-l border-[rgba(196,208,228,0.10)] bg-[rgba(7,9,13,0.64)] backdrop-blur-xl lg:w-[510px] lg:shrink-0">
        <div className="flex flex-1 flex-col justify-center px-10 lg:px-[64px]">
          <h1 className="text-[28px] font-semibold leading-tight text-[#e7eaef]">设置管理员密码</h1>
          <p className="mt-3 text-[13px] leading-relaxed text-[#6f7786]">
            首次使用，先给这台实例设一个管理员密码。用户名固定为 ARTEX。
          </p>

          <form onSubmit={handleSubmit} className="mt-9 flex w-full max-w-[380px] flex-col gap-6">
            <div className="space-y-2.5">
              <label htmlFor="password" className="block text-[13px] font-medium text-[#a2aab6]">
                新密码（至少 8 位）
              </label>
              <input
                id="password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                autoFocus
                autoComplete="new-password"
                placeholder="请输入密码"
                className="h-[46px] w-full rounded-[8px] border border-[rgba(231,234,239,0.28)] bg-transparent px-4 text-[15px] text-[#e7eaef] outline-none transition-colors placeholder:text-[#5d6572] focus:border-[rgba(231,234,239,0.65)]"
              />
            </div>

            <div className="space-y-2.5">
              <label htmlFor="confirm" className="block text-[13px] font-medium text-[#a2aab6]">
                确认密码
              </label>
              <input
                id="confirm"
                type="password"
                value={confirm}
                onChange={(e) => setConfirm(e.target.value)}
                autoComplete="new-password"
                placeholder="再输入一次"
                className="h-[46px] w-full rounded-[8px] border border-[rgba(231,234,239,0.28)] bg-transparent px-4 text-[15px] text-[#e7eaef] outline-none transition-colors placeholder:text-[#5d6572] focus:border-[rgba(231,234,239,0.65)]"
              />
            </div>

            {error && <p className="text-[13px] text-[#ff6b6b]">{error}</p>}

            <button
              type="submit"
              disabled={loading || !password || !confirm}
              className="flex h-[48px] w-full items-center justify-center gap-2 rounded-[10px] bg-[#e7eaef] text-[14px] font-semibold text-[#0b0c0f] transition-all hover:bg-white disabled:cursor-not-allowed disabled:opacity-45"
            >
              {loading ? "设置中…" : "进入工作台"}
              <ArrowRight className="size-4" />
            </button>
          </form>
        </div>

        <div className="flex flex-col items-center gap-1.5 px-10 pb-8 text-[11px] text-[#6f7786] lg:px-[64px]">
          <div>© 2026 ARTEX · Autonomous Pentest Console</div>
        </div>
      </div>
    </div>
  );
}
