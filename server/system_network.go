package server

// system_network.go — 面板上的「局域网访问」开关。
//
// 为什么需要重启：Go 的 http.Server 绑死一个监听地址，改成 0.0.0.0 只能重启进程。
// 所以这里的交互是「保存配置 → 提示重启 → 用户点重启 → 进程以 ExitRestart(75) 退出
// → start.bat 守护循环立即重拉 → 新进程按 config.allow_lan 绑定新地址」。
//
// 为什么不用环境变量：环境变量改不了正在跑的进程，也没法持久化到下次双击启动。

import (
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Autumn-27/artex/config"
	"github.com/Autumn-27/artex/selfupdate"
)

// systemNetworkState 是 GET /api/system/network 的返回。
type systemNetworkState struct {
	// AllowLAN 是配置里的值（下次启动生效的意图）。
	AllowLAN bool `json:"allow_lan"`
	// ListenAddr 是**当前进程实际**绑定在哪个地址上，用来说明"已生效/待生效"。
	ListenAddr string `json:"listen_addr"`
	// LoopbackOnly 表示当前只听回环（局域网还访问不到）。
	LoopbackOnly bool `json:"loopback_only"`
	// NeedsRestart 表示配置和实际不一致，需要重启才生效。
	NeedsRestart bool `json:"needs_restart"`
	// LocalURLs 列出当前可用的访问地址（含各网卡 IP，方便直接复制）。
	LocalURLs []string `json:"local_urls"`
}

// systemNetworkGet 读当前配置与实际监听状态。
func (s *Server) systemNetworkGet(w http.ResponseWriter, r *http.Request) {
	cfg := config.Load()
	actual := s.listenAddr
	if actual == "" {
		actual = "127.0.0.1:8787"
	}
	loopback := isLoopbackListen(actual)

	st := systemNetworkState{
		AllowLAN:     cfg.AllowLAN,
		ListenAddr:   actual,
		LoopbackOnly: loopback,
		// 配置说"要开"但实际只听回环 → 还没重启
		NeedsRestart: cfg.AllowLAN == loopback,
		LocalURLs:    localURLs(actual, cfg.AllowLAN),
	}
	writeJSON(w, 200, st)
}

// systemNetworkSet 保存 allow_lan 开关。不改运行中的监听——那需要重启。
func (s *Server) systemNetworkSet(w http.ResponseWriter, r *http.Request) {
	var body struct {
		AllowLAN bool `json:"allow_lan"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if err := config.SaveAllowLAN(body.AllowLAN); err != nil {
		writeErr(w, 500, "写入 config.json 失败: "+err.Error())
		return
	}
	log.Printf("[system] 局域网访问开关已设为 %v（需重启生效）", body.AllowLAN)

	cfg := config.Load()
	actual := s.listenAddr
	if actual == "" {
		actual = "127.0.0.1:8787"
	}
	loopback := isLoopbackListen(actual)
	writeJSON(w, 200, systemNetworkState{
		AllowLAN:     cfg.AllowLAN,
		ListenAddr:   actual,
		LoopbackOnly: loopback,
		NeedsRestart: cfg.AllowLAN == loopback,
		LocalURLs:    localURLs(actual, cfg.AllowLAN),
	})
}

// systemRestart 让进程以 ExitRestart 退出，由 start.bat 守护循环立即重拉。
//
// 必须先写响应再退：如果先退出，前端拿不到 200，用户会以为操作失败（实际重启了）。
// 所以这里延迟 300ms 再退，给 net/http 把响应刷出去的时间。
func (s *Server) systemRestart(w http.ResponseWriter, r *http.Request) {
	log.Printf("[system] 收到重启请求，进程将以 exit %d 退出，由守护脚本重拉", selfupdate.ExitRestart)
	writeJSON(w, 200, map[string]any{"ok": true, "restarting": true})

	go func() {
		time.Sleep(300 * time.Millisecond)
		// 走 os.Exit 而不是 return：要跳过 defer 里的清理（关 DB 连接池等会让
		// 退出变慢），守护脚本要的是"立刻"重拉。
		os.Exit(selfupdate.ExitRestart)
	}()
}

// isLoopbackListen 判定监听地址是否只听回环（与 cmd/artex 里的同名函数语义一致）。
func isLoopbackListen(addr string) bool {
	host := addr
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = h
	}
	host = strings.TrimSpace(host)
	if host == "" { // ":8787" = 全网卡
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// localURLs 列出可访问地址：只听回环时给 127.0.0.1，听全网卡时再补各网卡 IP。
func localURLs(addr string, allowLAN bool) []string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		port = "8787"
	}
	out := []string{"http://127.0.0.1:" + port}
	if !allowLAN && isLoopbackListen(addr) {
		return out
	}
	// 枚举本机 IPv4 网卡地址（跳过回环和链路本地 169.254）
	if ifaces, err := net.Interfaces(); err == nil {
		for _, ifc := range ifaces {
			if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
				continue
			}
			addrs, err := ifc.Addrs()
			if err != nil {
				continue
			}
			for _, a := range addrs {
				ipnet, ok := a.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipnet.IP.To4()
				if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
					continue
				}
				out = append(out, "http://"+ip4.String()+":"+port)
			}
		}
	}
	return out
}
