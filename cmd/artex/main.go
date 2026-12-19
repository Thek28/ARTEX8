// Command artex runs the ARTEX backend: the PostgreSQL stores (asset graph +
// per-task exploration graphs), the event-driven exploration engine, and the
// JSON HTTP API consumed by the shadcn/ui frontend. SQLite survives only as
// the traffic recorder's local index (see traffic/).
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/config"
	"github.com/Autumn-27/artex/kb"
	"github.com/Autumn-27/artex/licensing"
	"github.com/Autumn-27/artex/selfupdate"
	"github.com/Autumn-27/artex/server"
)

// version is the build version, injected at release time via
// -ldflags "-X main.version=<tag>". 本地构建也带上当前版本号，方便在界面上确认
// 跑的是哪一版；正式打包仍用 -ldflags 覆盖成发布 tag。
var version = "0.4.12"

const banner = `
    _    ____ _____ _______  __
   / \  |  _ \_   _| ____\ \/ /
  / _ \ | |_) || | |  _|  \  /
 / ___ \|  _ < | | | |___ /  \
/_/   \_\_| \_\|_| |_____/_/\_\
`

// printBanner writes the startup banner + version/runtime info to stdout.
func printBanner(addr string) {
	fmt.Print(banner)
	fmt.Println("  AI 自主渗透测试系统")
	fmt.Printf("  版本 %s  ·  %s/%s  ·  %s  ·  监听 %s\n\n",
		version, runtime.GOOS, runtime.GOARCH, runtime.Version(), addr)
	// 版权声明：法律层面明确权利与禁止行为；同时保证这段常量被编译器保留
	// 在二进制里（有引用才不会被优化掉）。
	log.Printf("[license] %s", licensing.LegalNotice)
}

// main only maps run's result onto the process exit code. The exit code is part
// of the update protocol — the supervising start script reads it to decide
// whether to relaunch us (see selfupdate.ExitRestart) — so the body has to live
// in a function that can *return* rather than os.Exit past its own defers.
// isIPv4LoopbackListen 判定监听地址是否"仅 IPv4 回环"（127.0.0.1:8787 / 127.0.0.1 等）。
// 只给这种地址补 IPv6 回环监听：0.0.0.0、具体网卡 IP 或 [::] 都不动（那属于显式放开）。
func isIPv4LoopbackListen(addr string) bool {
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	return host == "127.0.0.1" || strings.HasPrefix(host, "127.")
}

// portOfListen 取监听地址里的端口（"127.0.0.1:8787" → "8787"；裸 ":8787" 也支持）。
func portOfListen(addr string) string {
	if _, p, err := net.SplitHostPort(addr); err == nil {
		return p
	}
	if i := strings.LastIndexByte(addr, ':'); i >= 0 {
		return addr[i+1:]
	}
	return "8787"
}

func main() {
	os.Exit(run())
}

func run() int {
	// `artex doctor` 部署预检（期 6)：只读检查，在解析服务 flag / 起任何子系统之前分流。
	if len(os.Args) > 1 && os.Args[1] == "doctor" {
		return runDoctor(os.Args[2:])
	}

	var (
		addr    = flag.String("addr", "", "HTTP listen address。空 = 按 config.json 的 allow_lan 决定（默认 127.0.0.1:8787；allow_lan=true 则 0.0.0.0:8787）。显式传值则以此为准")
		dataDir = flag.String("data", filepath.Join(config.BaseDir(), "data"), "data directory for the traffic recorder and other local state (default: data/ next to the executable)")
		proxy   = flag.String("proxy", "127.0.0.1:8788", "traffic recording proxy address (loopback by default; empty to disable)")
	)
	flag.Parse()

	if root := config.WarnIfSystemTempIsRoot(); root != "" {
		log.Printf("[config] 系统临时目录解析为 %s（TEMP/TMP 未设好）；本版临时文件已改落 data/tmp，老版本曾把临时目录建在这里，可手动清理 artex-* 残留", root)
	}

	// 授权校验已移除（0.3.63 起）：全部部署直接放行，不再读 license.dat。
	// 原来这里调 runLicenseCheck() 并在失败时 return 0，还会 server.Init3(true)
	// 通知 HTTP 层的拦截器；两套机制都已删除，函数只留恒真占位。

	// 单实例守卫：同一套状态（同一个 PostgreSQL 库；没配库时同一个 data 目录）
	// 只允许一个进程。必须在打开任何存储之前拿锁——第二个进程继续启动的话，
	// restoreTaskRuntimes 会执行 ResetRunningIntents，把活跃实例正在跑的
	// running 意图打回 open，表现为任务长时间"未被领取"。
	// 拿不到锁时以 0 退出：start.bat 把 0 视为正常退出，第二个守护进程不会再
	// 拉起新实例，也不会进入崩溃退避循环。
	release, already, lockErr := acquireInstanceLock(instanceKey(*dataDir))
	switch {
	case lockErr != nil:
		log.Printf("[instance] 单实例锁不可用，继续启动（无法防重复启动）: %v", lockErr)
	case already:
		log.Printf("[instance] ARTEX 已在运行（同一数据库/数据目录），本次启动退出")
		fmt.Println("ARTEX 已在运行，本次启动已退出。如需重启，请先运行 停止ARTEX.bat。")
		return 0
	default:
		defer release()
	}

	// hand the build version to the server package so GET /api/health can report it
	// to the frontend top bar.
	server.BuildVersion = version

	// 监听地址：命令行没显式给就按 config.json 的 allow_lan 决定。
	//
	// *addr 是 *string，改指向的值即可 —— 后面 7 处引用（NewGate / httpSrv.Addr /
	// IPv6 回环补听等）都自动拿到解析后的地址，不用逐个改。
	//
	// 为什么允许配置驱动：面板上要能开关「局域网访问」，而监听地址不能热改，
	// 所以开关写进配置文件、重启后由这里生效。
	if strings.TrimSpace(*addr) == "" {
		cfg := config.Load()
		if cfg.AllowLAN {
			*addr = "0.0.0.0:8787"
			// 面板开关开了「局域网访问」就一并关门控：
			// 门控的用途是防公网测绘引擎按指纹扫到面板（不带入口路径一律返回假 nginx）。
			// 用户明确要"同网段直接能打开"，再让他先记入口路径+输口令就本末倒置了。
			//
			// 只在 allow_lan 打开且用户没显式设 ARTEX_GATE 时才动手 ——
			// 显式设了的（想两者都要）尊重用户选择。
			if strings.TrimSpace(os.Getenv("ARTEX_GATE")) == "" {
				_ = os.Setenv("ARTEX_GATE", "off")
			}
		} else {
			*addr = "127.0.0.1:8787"
		}
	}

	printBanner(*addr)

	// capture backend logs into the in-memory sink (still to stderr) so the /logs
	// page can show a live log stream. Do this first, to catch startup logs too.
	server.StartLogCapture()

	// Self-update bootstrap: swap in a staged binary, or count a post-swap boot
	// attempt and roll back if the new build keeps dying. Must run before we open
	// the stores or bind a port — this may end with "exit and let the start script
	// relaunch me", and there is no point paying for either first.
	action, upState := selfupdate.Bootstrap()
	server.SetBootUpdateState(upState)
	if action == selfupdate.Restart {
		return selfupdate.ExitRestart
	}

	// surface which config file the binary reads (absolute, so `go run`'s relative
	// "config.json" — resolved against the CWD — is unambiguous).
	cfgPath := config.Path()
	if abs, e := filepath.Abs(cfgPath); e == nil {
		cfgPath = abs
	}
	if _, e := os.Stat(cfgPath); e == nil {
		log.Printf("[config] 配置文件: %s", cfgPath)
	} else {
		log.Printf("[config] 配置文件: %s (不存在 — 将仅尝试环境变量 ARTEX_PG_DSN)", cfgPath)
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, shutdown := shutdownContext(sigCtx)
	defer shutdown(agent.AbortShutdown)

	mgr, err := server.NewManager(*dataDir, *proxy)
	if err != nil {
		log.Fatalf("open stores: %v", err)
	}
	defer mgr.Close()

	// Surviving this long means a freshly swapped-in build actually works, so drop
	// the upgrade marker and stop counting attempts. Until it fires, every boot
	// increments the count and a build that keeps dying gets rolled back.
	settle := time.AfterFunc(selfupdate.SettleDelay, selfupdate.Settle)
	defer settle.Stop()

	skillDir := config.SkillDir()
	if abs, err := filepath.Abs(skillDir); err == nil {
		skillDir = abs
	}
	log.Printf("[config] skill 目录: %s", skillDir)
	// ARTEX_CALLBACK_ADDR:反弹 shell/隧道(期 3/5)回连平台用;期 1a 仅启动校验提示。
	if cb := config.CallbackAddr(); cb != "" {
		log.Printf("[config] 回连地址(ARTEX_CALLBACK_ADDR): %s", cb)
	} else {
		log.Printf("[config] ARTEX_CALLBACK_ADDR 未设置：反弹 shell/隧道(期 3/5)需要平台回连地址,立足点(webshell)功能不受影响")
	}
	// 让 nuclei 认得包内自带的模板（否则 agent 照着 skill 跑 nuclei 会报找不到模板）。
	// 幂等：已指向正确路径就跳过。
	if st, detail := ensureNucleiConfig(config.BaseDir()); st != "ok" {
		log.Printf("[nuclei] 模板配置 %s：%s", st, detail)
	}

	srv := server.New(ctx, mgr, skillDir, *dataDir, config.BaseDir())
	// 收紧敏感文件权限：config.json 存数据库密码，jwt.key 是登录态签名密钥。
	// Windows 上默认继承目录 ACL（Authenticated Users 可改），这里改成仅当前用户。
	restrictSensitiveFile(config.Path())
	restrictSensitiveFile(filepath.Join(config.BaseDir(), "jwt.key"))

	// 反测绘伪装门控(F14):绑非 loopback 时默认开启,ARTEX_GATE=off 可关。
	gate, err := server.NewGate(*addr, *dataDir, config.BaseDir())
	if err != nil {
		log.Fatalf("gate: %v", err)
	}
	srv.SetGate(gate)
	srv.SetListenAddr(*addr)

	// 受管暂存(F13)的下载 URL 复用主监听地址(工具返回里给 worker 一个可用的绝对 URL)。
	srv.SetStageBaseURL(*addr)

	// Cross-target knowledge base (DSH redteam home: knowledge.db + pocs/).
	// Disabled when unresolved; a broken/missing database logs and stays off
	// instead of failing startup.
	if kbDir := config.KnowledgeDir(); kbDir != "" {
		kbClient, err := kb.Open(kbDir)
		if err != nil {
			log.Printf("[kb] 知识库不可用，已禁用: %v", err)
		} else if kbClient != nil {
			defer func() { _ = kbClient.Close() }()
			srv.SetKnowledge(kbClient)
		}
	} else {
		log.Printf("[kb] 未配置知识库（config.json knowledge_dir / ARTEX_KB_DIR），相关功能停用")
	}
	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("ARTEX %s backend listening on %s (data=%s, workers=%d)", version, *addr, *dataDir, mgr.Workers())
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("serve: %v", err)
		}
	}()

	// 回环双栈：默认只绑 IPv4 127.0.0.1，而不少浏览器把 http://localhost 优先解析成
	// IPv6 ::1 → 换一个浏览器就"打不开"（其实服务只在 IPv4 上听）。当用户给的监听地址
	// 恰好是 IPv4 回环时，在同一端口上额外补一个 [::1] 监听、共用同一个 handler，
	// 让 localhost 在两种解析下都通；其它地址(0.0.0.0 / 具体网卡 IP)不动。
	if isIPv4LoopbackListen(*addr) {
		if ln6, err := net.Listen("tcp", "[::1]:"+portOfListen(*addr)); err != nil {
			log.Printf("[serve] IPv6 回环监听未启用(%v)：用 localhost 访问的浏览器请改用 127.0.0.1", err)
		} else {
			go func() {
				log.Printf("[serve] 回环双栈已启用：[::1]:%s 与 %s 共用同一入口（localhost 两种解析都通）",
					portOfListen(*addr), *addr)
				if err := httpSrv.Serve(ln6); err != nil && err != http.ErrServerClosed {
					log.Printf("[serve] IPv6 回环监听结束: %v", err)
				}
			}()
		}
	}

	// Two ways out: a signal (normal stop → exit 0, the start script stops looping)
	// or a staged update / rollback (→ exit 75, the script relaunches us and the
	// bootstrap above installs the new build).
	code := 0
	select {
	case <-ctx.Done():
	case <-server.RestartRequested():
		code = selfupdate.ExitRestart
		shutdown(agent.AbortShutdown)
	}

	log.Println("shutting down...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutdownCtx)
	return code
}

// shutdownContext deliberately does not derive from signalCtx. If it did, the
// parent's plain context.Canceled could win the race before AbortShutdown was
// attached to the child, losing the diagnostic cause in every running Agent.
func shutdownContext(signalCtx context.Context) (context.Context, context.CancelCauseFunc) {
	ctx, shutdown := context.WithCancelCause(context.Background())
	go func() {
		select {
		case <-signalCtx.Done():
			shutdown(agent.AbortShutdown)
		case <-ctx.Done():
		}
	}()
	return ctx, shutdown
}

// restrictSensitiveFile 把文件权限收紧到当前用户：
//   - Windows：icacls 去掉继承 ACL，只授予当前用户完全控制；
//   - 其它平台：chmod 0600。
//
// 失败只记日志，不阻断启动（受限环境可能没有 icacls 权限）。
func restrictSensitiveFile(path string) {
	if strings.TrimSpace(path) == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(path, 0o600)
		return
	}
	user := strings.TrimSpace(os.Getenv("USERNAME"))
	if user == "" {
		return
	}
	if out, err := exec.Command("icacls", path, "/inheritance:r", "/grant:r", user+":F").CombinedOutput(); err != nil {
		log.Printf("[perm] 收紧 %s 权限失败: %v (%s)", path, err, strings.TrimSpace(string(out)))
	}
}
