// Command licgenui 是 licgen 的可视化版本：双击 exe 就会在 127.0.0.1 上起一个
// 本地小网页，用来签发 / 校验 ARTEX 授权码，并把每次签发记录追加到 exe 同目录的
// licenses.json。
//
// 仅供分发者自用（页面里带签发密钥的签发能力），不要打进发布包。
//
// 只用标准库 + 项目内的 licensing 包；服务只监听 127.0.0.1，不对外暴露。
package main

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/licensing"
)

// uiHTML 是内嵌的单页界面（同目录的 ui.html），编译时打进 exe，双击即可用。
//
//go:embed ui.html
var uiHTML []byte

const (
	basePort    = 18923           // 首选端口
	portTries   = 20              // 被占用就往后顺延尝试的次数
	historyFile = "licenses.json" // 签发记录文件名（放在 exe 同目录）
)

// historyItem 是 licenses.json 里的一条签发记录。
type historyItem struct {
	Client   string `json:"client"`    // 客户标识
	Expires  string `json:"expires"`   // 到期日 YYYY-MM-DD
	Code     string `json:"code"`      // 授权码
	IssuedAt string `json:"issued_at"` // 签发时间 YYYY-MM-DD HH:MM:SS
}

// app 持有需要跨请求共享的状态（签发记录文件的路径 + 读写锁）。
type app struct {
	mu    sync.Mutex
	hfile string
}

// ── 通用小工具 ──────────────────────────────────────────────────

// writeJSON 统一以 JSON 回包。业务错误也用 200，靠 ok:false + error 表达，
// 这样前端只需要看 body，不用区分 HTTP 状态码。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// fail 是业务失败的回包（ok:false + 中文原因，全部交给前端显示）。
func fail(w http.ResponseWriter, msg string) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": msg})
}

// exeDir 返回 exe 所在目录，签发记录就写在这里（双击运行时就是工具所在目录）。
// 取不到 exe 路径时退回当前工作目录。
func exeDir() string {
	exe, err := os.Executable()
	if err == nil {
		if real, e := filepath.EvalSymlinks(exe); e == nil {
			exe = real
		}
		return filepath.Dir(exe)
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}

// ── 静态页面 ────────────────────────────────────────────────────

// handleIndex 只服务根路径，把内嵌的 ui.html 吐出去。
func handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(uiHTML)
}

// ── /api/sign：签发 ─────────────────────────────────────────────

// signRequest 是签发请求体：{client, days} 或 {client, expire}。
type signRequest struct {
	Client     string `json:"client"`
	Days       *int   `json:"days"`        // 指针：区分「没传」和「传了 0」
	Expire     string `json:"expire"`      // YYYY-MM-DD 或 never（永久），给了就忽略 days
	Machine    string `json:"machine"`     // 绑定设备 ID，必填；多个用逗号分隔
	Mac        string `json:"mac"`         // 绑定网卡标识（12 位 hex）；空 = 不绑定
	MaxDevices int    `json:"max_devices"` // 允许的设备台数上限（1-10），0 视同 1
	AnyDevice  bool   `json:"any_device"`  // 通用授权：不绑定设备，任何机器都能激活
}

func (a *app) handleSign(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "该接口只接受 POST"})
		return
	}

	var req signRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		fail(w, "请求体不是合法 JSON："+err.Error())
		return
	}

	// 1) 客户标识：必填，且不能含 - 或 |（这两个字符是授权码的分隔符）
	client := strings.TrimSpace(req.Client)
	if client == "" {
		fail(w, "客户标识不能为空")
		return
	}
	if strings.ContainsAny(client, "|-") {
		fail(w, "客户标识不能包含 - 或 |")
		return
	}

	// 2) 算到期日：优先用指定日期，否则按天数（默认 365）
	var exp time.Time
	if s := strings.TrimSpace(req.Expire); s == "never" {
		// 永久授权：零值 time.Time → 编码成 00000000，校验时跳过过期判断
	} else if s != "" {
		t, err := time.ParseInLocation("2006-01-02", s, time.Local)
		if err != nil {
			fail(w, "到期日格式错误，要 YYYY-MM-DD（收到："+s+"）")
			return
		}
		exp = t
	} else {
		d := 365
		if req.Days != nil {
			d = *req.Days
		}
		if d <= 0 {
			fail(w, "天数必须大于 0")
			return
		}
		if d > 36500 {
			fail(w, "天数太大了（上限 36500 天）")
			return
		}
		exp = time.Now().AddDate(0, 0, d)
	}

	// 3) 设备 ID 必填（除非勾了通用授权）；允许多台，受「允许设备数」上限约束
	ids := licensing.NormalizeIDs(req.Machine)
	if len(ids) == 0 && !req.AnyDevice {
		fail(w, "设备 ID 必填：填买家 ARTEX 激活页上显示的 16 位机器码（或勾选「通用授权」）")
		return
	}
	limit := req.MaxDevices
	if limit <= 0 {
		limit = 1
	}
	if limit > licensing.MaxDevices {
		limit = licensing.MaxDevices
	}
	if len(ids) > limit {
		fail(w, fmt.Sprintf("填了 %d 个设备 ID，超过设定的 %d 台上限", len(ids), limit))
		return
	}
	for _, id := range ids {
		// 设备 ID 是 16 位大写 base32；这里只做基本形状检查，避免把错别字签进码里
		if len(id) != 16 {
			fail(w, "设备 ID 应为 16 位（收到 "+id+"，长度 "+fmt.Sprint(len(id))+"）")
			return
		}
	}
	machine := strings.Join(ids, ",")
	if req.AnyDevice {
		machine = "" // 通用授权：不绑定设备，MatchesDevice 对任何机器都放行
	}

	mac := strings.ToUpper(strings.TrimSpace(req.Mac))
	if mac != "" && len(mac) != 12 {
		fail(w, "网卡标识应为 12 位十六进制（收到 "+mac+"）")
		return
	}
	priv, err := licensing.LoadPrivateKey("")
	if err != nil {
		fail(w, "读不到签发私钥："+err.Error())
		return
	}
	code, err := licensing.Generate(client, exp, machine, mac, priv)
	if err != nil {
		fail(w, err.Error())
		return
	}

	// 4) 自检：签出来立刻验一遍，避免把坏码发给客户
	claims, err := licensing.Verify(code)
	if err != nil {
		fail(w, "自检失败："+err.Error())
		return
	}
	expires := claims.ExpiresText()
	content := licensing.RenderLicenseFile(code, claims)

	// 5) 追加签发历史；写失败不影响把码给出去，只在回包里带个 warning
	resp := map[string]any{
		"ok":      true,
		"code":    code,
		"client":  claims.Client,
		"expires": expires,
		"file":    content,
		"machine": claims.Machine,
		"mac":     claims.MAC,
	}
	if err := a.appendHistory(historyItem{
		Client:   claims.Client,
		Expires:  expires,
		Code:     code,
		IssuedAt: time.Now().Format("2006-01-02 15:04:05"),
	}); err != nil {
		resp["warning"] = "授权码已生成，但写入签发历史失败：" + err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

// ── /api/verify：校验 ──────────────────────────────────────────

// verifyRequest 是校验请求体：给 code（裸授权码）或 content（license.dat 全文）。
type verifyRequest struct {
	Code    string `json:"code"`
	Content string `json:"content"`
}

func (a *app) handleVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "该接口只接受 POST"})
		return
	}

	var req verifyRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		fail(w, "请求体不是合法 JSON："+err.Error())
		return
	}

	// 1) 拿到授权码：有整份文件内容就从文件里挑有效行，否则当裸码用
	code := strings.TrimSpace(req.Code)
	if strings.TrimSpace(req.Content) != "" {
		c, err := licensing.ParseLicenseFile(req.Content)
		if err != nil {
			fail(w, err.Error())
			return
		}
		code = c
	}
	if code == "" {
		fail(w, "授权码为空")
		return
	}

	// 2) 校验（过期 / 被改 / 格式错都会在这里返回中文原因）
	claims, err := licensing.Verify(code)
	if err != nil {
		fail(w, err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"client":  claims.Client,
		"expires": claims.Expires.Format("2006-01-02 15:04"),
		"machine": claims.Machine,
		"mac":     claims.MAC,
	})
}

// ── /api/history：签发历史 ─────────────────────────────────────

// loadHistory 读 licenses.json。文件不存在或为空都当成「还没有记录」。
func (a *app) loadHistory() ([]historyItem, error) {
	raw, err := os.ReadFile(a.hfile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if strings.TrimSpace(string(raw)) == "" {
		return nil, nil
	}
	var items []historyItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("%s 内容损坏：%w", filepath.Base(a.hfile), err)
	}
	return items, nil
}

// appendHistory 在锁里「读—追加—整体重写」，避免并发签发时互相覆盖。
func (a *app) appendHistory(it historyItem) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	items, err := a.loadHistory()
	if err != nil {
		return err
	}
	items = append(items, it)
	buf, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.hfile, append(buf, '\n'), 0o644)
}

// deleteHistory 按 code 删除一条签发记录并整体重写文件。
//
// 按 code 而不是按下标：前端列表是倒序展示的，下标和存储顺序相反；而且并发
// 签发会让下标持续漂移，按下标删很容易删错人。
func (a *app) deleteHistory(code string) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	items, err := a.loadHistory()
	if err != nil {
		return 0, err
	}
	kept := make([]historyItem, 0, len(items))
	for _, it := range items {
		if it.Code != code {
			kept = append(kept, it)
		}
	}
	if len(kept) == len(items) {
		return len(items), errors.New("没找到这条记录（可能已被删除）")
	}
	buf, err := json.MarshalIndent(kept, "", "  ")
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(a.hfile, append(buf, '\n'), 0o644); err != nil {
		return 0, err
	}
	return len(kept), nil
}

// handleHistoryDelete 删除一条签发历史。只动本地台账，客户手上的授权码不受影响。
func (a *app) handleHistoryDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "该接口只接受 POST"})
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		fail(w, "请求格式错误："+err.Error())
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		fail(w, "缺少 code 参数")
		return
	}
	remaining, err := a.deleteHistory(req.Code)
	if err != nil {
		fail(w, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "remaining": remaining})
}

// historyView 是回给前端的记录：在存储字段之外补上 license.dat 全文，
// 这样历史表格里的「下载」不用在前端重新拼模板。
type historyView struct {
	Client   string `json:"client"`
	Expires  string `json:"expires"`
	Code     string `json:"code"`
	IssuedAt string `json:"issued_at"`
	File     string `json:"file"`
}

func (a *app) handleHistory(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "该接口只接受 GET"})
		return
	}

	a.mu.Lock()
	items, err := a.loadHistory()
	a.mu.Unlock()
	if err != nil {
		fail(w, err.Error())
		return
	}

	// 倒序输出：最近签发的排在最前面
	out := make([]historyView, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		// 用库里的 RenderLicenseFile 还原文件内容，保证和当初给客户的一模一样
		exp, perr := time.ParseInLocation("2006-01-02", it.Expires, time.Local)
		file := ""
		if perr == nil {
			file = licensing.RenderLicenseFile(it.Code, &licensing.Claims{Client: it.Client, Expires: exp})
		}
		out = append(out, historyView{
			Client:   it.Client,
			Expires:  it.Expires,
			Code:     it.Code,
			IssuedAt: it.IssuedAt,
			File:     file,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// ── 启动流程 ───────────────────────────────────────────────────

// listen 从 18923 起逐个试，占用就往后顺延，最多试 21 个端口。
func listen() (net.Listener, error) {
	var lastErr error
	for i := 0; i <= portTries; i++ {
		addr := fmt.Sprintf("127.0.0.1:%d", basePort+i) // 只绑回环，不对外
		ln, err := net.Listen("tcp", addr)
		if err == nil {
			return ln, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("127.0.0.1:%d~%d 全部被占用（最后一次错误：%v）",
		basePort, basePort+portTries, lastErr)
}

// openBrowser 尽量用系统默认浏览器打开页面。打不开也不影响服务，用户照打印的地址手动访问。
func openBrowser(url string) {
	time.Sleep(300 * time.Millisecond) // 等 Serve 起来
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		// rundll32 的 FileProtocolHandler 就是「用默认程序打开这个 URL」
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start() // 忽略错误：无浏览器 / 无 DISPLAY 时用户自己点地址
}

// waitEnter 在启动失败时用一下，避免双击的窗口一闪而过看不到原因。
func waitEnter() {
	fmt.Print("\n按回车键退出…")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

func main() {
	a := &app{hfile: filepath.Join(exeDir(), historyFile)}

	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex)
	mux.HandleFunc("/api/sign", a.handleSign)
	mux.HandleFunc("/api/verify", a.handleVerify)
	mux.HandleFunc("/api/history", a.handleHistory)
	mux.HandleFunc("/api/history/delete", a.handleHistoryDelete)

	ln, err := listen()
	if err != nil {
		fmt.Println("✗ 启动失败：", err)
		waitEnter()
		os.Exit(1)
	}

	url := "http://" + ln.Addr().String() + "/"
	fmt.Println("──────────────────────────────────────────────")
	fmt.Println("  ARTEX 授权签发工具")
	fmt.Println("  地址:", url)
	fmt.Println("  记录:", a.hfile)
	fmt.Println("  关闭本窗口即停止服务。")
	fmt.Println("──────────────────────────────────────────────")

	// 先把页面推给浏览器，再进入阻塞的 Serve（这样窗口不会一闪而过）
	go openBrowser(url)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Println("✗ 服务异常退出：", err)
		waitEnter()
		os.Exit(1)
	}
}
