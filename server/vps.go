package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Autumn-27/artex/config"
	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/notify"
	actool "github.com/Autumn-27/norma/tool"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/net/proxy"
)

// 红队 VPS（跳板 / 监听宿主）—— 二开新增。
//
//   - SSH 私钥平台托管：只存 vps_hosts 表，**绝不**进模型上下文；接口一律掩码回传。
//   - agent 经 vps_exec 工具在其上执行命令（frps / 反弹监听 / 代理出口）。
//   - 登记后 worker / 渗透测试 / 内网横向 可见（绑定由 seedVPSToolBinding 一次性补上）。
//   - 回调/监听地址优先用 VPS：callbackHost() 先问这里（见 tunnel.go）。

// ---- 密钥掩码：与 notify 渠道的掩码同一套前缀语义（"__masked__:…尾6位"）----

func vpsMaskKey(k string) string {
	k = strings.TrimSpace(k)
	if k == "" {
		return ""
	}
	// PEM 的尾 6 位全是横线、毫无辨识度，所以显示【公钥指纹】(SHA256:xxxx，与
	// ssh-keygen -lf 一致)——操作员据此能认出"托管的是哪把"，而指纹不含私钥材料。
	if sg, err := ssh.ParsePrivateKey([]byte(k)); err == nil {
		sum := sha256.Sum256(sg.PublicKey().Marshal())
		fp := base64.RawStdEncoding.EncodeToString(sum[:])
		if len(fp) > 12 {
			fp = fp[:12]
		}
		return notify.MaskedPrefix + " SHA256:" + fp
	}
	tail := k
	if len(tail) > 6 {
		tail = tail[len(tail)-6:]
	}
	return notify.MaskedPrefix + ":…" + tail
}

// vpsKeyIsMasked 判定回传值是不是掩码（是 → 表示"保留原有凭据"，不覆盖）。
func vpsKeyIsMasked(v string) bool {
	return strings.HasPrefix(strings.TrimSpace(v), notify.MaskedPrefix)
}

// vpsMaskPassword 口令的掩码：口令不像公钥指纹那样可以公开辨识，所以不给任何尾位提示，
// 只回一个"已托管"标记 —— 够 UI 显示，不泄漏一个字符。
func vpsMaskPassword(pw string) string {
	if strings.TrimSpace(pw) == "" {
		return ""
	}
	return notify.MaskedPrefix
}

// vpsDTO 是对外形状：私钥只给掩码 + 是否有值，密钥原文不出这个函数。
func vpsDTO(v *db.VPSHost) map[string]any {
	return map[string]any{
		"id":                    i64s(v.ID),
		"kind":                  vpsKind(v),
		"socks_user":            v.SocksUser,
		"socks_password_masked": vpsMaskPassword(v.SocksPassword),
		"has_socks_password":    strings.TrimSpace(v.SocksPassword) != "",
		"prefer_egress":         v.PreferEgress,
		"egress_url":            vpsEgressURLMasked(v), // 形状给 UI 看；口令一律掩码，接口不回真口令
		"label":                 v.Label,
		"host":                  v.Host,
		"port":                  v.Port,
		"user":                  v.User,
		"ssh_key_masked":        vpsMaskKey(v.SSHKey),
		"has_key":               strings.TrimSpace(v.SSHKey) != "",
		"password_masked":       vpsMaskPassword(v.SSHPassword),
		"has_password":          strings.TrimSpace(v.SSHPassword) != "",
		"key_path":              v.KeyPath,
		"note":                  v.Note,
		"prefer_callback":       v.PreferCallback,
		"enabled":               v.Enabled,
		"last_check_at":         v.LastCheckAt.Format(time.RFC3339),
		"last_check_ok":         v.LastCheckOK,
		"last_check_msg":        v.LastCheckMsg,
	}
}

// ---- SSH 执行 ----

// vpsSigner 取这台 VPS 的登录私钥：优先密钥文件路径，其次托管的私钥原文。
// 没有私钥时返回 (nil, nil) —— 由调用方改用口令登录。
func (s *Server) vpsSigner(v *db.VPSHost) (ssh.Signer, error) {
	if p := strings.TrimSpace(v.KeyPath); p != "" {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("读密钥文件失败(%s)：%w", p, err)
		}
		sg, err := ssh.ParsePrivateKey(b)
		if err != nil {
			return nil, fmt.Errorf("解析密钥文件失败(%s)：%w", p, err)
		}
		return sg, nil
	}
	if k := strings.TrimSpace(v.SSHKey); k != "" {
		sg, err := ssh.ParsePrivateKey([]byte(k))
		if err != nil {
			return nil, fmt.Errorf("解析托管的私钥失败（需要 OpenSSH 格式且无口令）：%w", err)
		}
		return sg, nil
	}
	return nil, nil
}

// vpsAuthMethods 组装 SSH 认证：有私钥就先用私钥，再附带口令（都填时私钥优先，
// 口令作为备选）；只有口令也能登。
func (s *Server) vpsAuthMethods(v *db.VPSHost) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	sg, err := s.vpsSigner(v)
	if err != nil {
		return nil, err
	}
	if sg != nil {
		methods = append(methods, ssh.PublicKeys(sg))
	}
	if pw := v.SSHPassword; pw != "" {
		methods = append(methods, ssh.Password(pw))
	}
	if len(methods) == 0 {
		return nil, errors.New("这台 VPS 没有可用凭据：在「系统配置 → VPS」里粘贴 SSH 私钥、或填登录口令/密钥文件路径")
	}
	if v != nil && vpsKind(v) == vpsKindSocks5 {
		return nil, errors.New("「" + vpsLabel(v) + "」是 SOCKS5 出口代理，不能执行命令（vps_exec 只走 SSH 跳板）")
	}
	return methods, nil
}

// vpsRun 在指定 VPS 上执行一条命令，返回合并输出与退出码。
// 非零退出码属于业务结果（照常返回输出），只有连不上/超时才当错误。
func (s *Server) vpsRun(ctx context.Context, v *db.VPSHost, cmd string, timeout time.Duration) (string, int, error) {
	auth, err := s.vpsAuthMethods(v)
	if err != nil {
		return "", -1, err
	}
	cfg := &ssh.ClientConfig{
		User:            v.User,
		Auth:            auth,
		HostKeyCallback: s.vpsHostKeyCallback(),
		Timeout:         15 * time.Second,
	}
	client, err := ssh.Dial("tcp", net.JoinHostPort(v.Host, strconv.Itoa(v.Port)), cfg)
	if err != nil {
		return "", -1, fmt.Errorf("SSH 连接 %s@%s:%d 失败：%w", v.User, v.Host, v.Port, err)
	}
	defer client.Close()

	type res struct {
		out []byte
		err error
	}
	done := make(chan res, 1)
	go func() {
		sess, err := client.NewSession()
		if err != nil {
			done <- res{nil, err}
			return
		}
		defer sess.Close()
		b, err := sess.CombinedOutput(cmd)
		done <- res{b, err}
	}()
	select {
	case <-ctx.Done():
		_ = client.Close()
		return "", -1, fmt.Errorf("vps_exec 被取消或超时（%v）：%w", timeout, ctx.Err())
	case r := <-done:
		code := 0
		if r.err != nil {
			var exit *ssh.ExitError
			if errors.As(r.err, &exit) {
				code = exit.ExitStatus()
			} else {
				return string(r.out), -1, r.err
			}
		}
		return string(r.out), code, nil
	}
}

// ---- vps_exec 工具 ----

func (s *Server) toolVPSExec() actool.CoreTool {
	return wrTool("vps_exec",
		"在【平台已登记的 VPS（跳板 / 监听宿主）】上执行一条 shell 命令。用于起 frps（打通内网）、"+
			"起反弹监听、把 VPS 当代理出口——比在目标机上硬开端口稳，也不暴露平台自身 IP。\n"+
			"私钥由平台托管，你拿不到也用不着；命令与输出平台全程留痕。\n"+
			"vps 填「名称或 id」；只登记了一台时可以留空。命令是整条 shell 串（该机器上的 bash/sh）。\n"+
			"非零退出码会照常回显输出与 exit_code，据此判断；长驻进程请自己 nohup/setsid 或配 systemd 后再返回。",
		objSchema(map[string]any{
			"vps":        strParam("哪台 VPS：名称或 id。只登记了一台时可留空"),
			"command":    strParam("要执行的命令，例如 systemctl start frps / nohup ./frps -c frps.toml & / socat TCP-LISTEN:4444 -"),
			"timeout_ms": map[string]any{"type": "integer", "description": "超时毫秒（默认 60000，最大 600000）"},
		}, "command"),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				VPS       string `json:"vps"`
				Command   string `json:"command"`
				TimeoutMS int    `json:"timeout_ms"`
			}
			_ = json.Unmarshal(in, &a)
			cmd := strings.TrimSpace(a.Command)
			if cmd == "" {
				return actool.Errorf("command 不能为空"), nil
			}
			if s.m == nil || s.m.pg == nil {
				return actool.Errorf("平台数据源未连接"), nil
			}
			v, err := s.m.pg.FindVPS(a.VPS)
			if err != nil {
				return actool.Errorf("查 VPS 失败: " + err.Error()), nil
			}
			if v != nil && vpsKind(v) == vpsKindSocks5 {
				return actool.Errorf("「" + vpsLabel(v) + "」是 SOCKS5 出口代理，没有 shell 可执行：它只能用作网络出口（已在系统配置 → 全局出口代理或本卡片「出口优先」里体现）"), nil
			}
			if v == nil {
				if strings.TrimSpace(a.VPS) == "" {
					return actool.Errorf("没有唯一的可用 VPS（未登记或登记了多台）：先在「系统配置 → VPS」登记，或在 vps 参数里指名"), nil
				}
				return actool.Errorf(fmt.Sprintf("找不到名为 %q 的 VPS（或它已被停用）：在「系统配置 → VPS」里确认名称", a.VPS)), nil
			}
			timeout := time.Duration(a.TimeoutMS) * time.Millisecond
			if timeout <= 0 {
				timeout = 60 * time.Second
			}
			if timeout > 10*time.Minute {
				timeout = 10 * time.Minute
			}
			rctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			log.Printf("[vps] 在 %s（%s@%s:%d）执行: %s", v.Label, v.User, v.Host, v.Port, truncateForLog(cmd, 200))
			out, code, err := s.vpsRun(rctx, v, cmd, timeout)
			if err != nil {
				return actool.Errorf("vps_exec 失败: " + err.Error()), nil
			}
			return jsonResult(map[string]any{
				"vps":       vpsLabel(v),
				"host":      v.Host,
				"exit_code": code,
				"output":    actool.Capture(nil, out),
			})
		})
}

func truncateForLog(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// ---- 类型（ssh / socks5）----

const (
	vpsKindSSH    = "ssh"
	vpsKindSocks5 = "socks5"
)

// vpsKind 归一化类型：空/未知按 ssh（老记录默认就是 ssh）。
func vpsKind(v *db.VPSHost) string {
	if v == nil {
		return vpsKindSSH
	}
	if strings.TrimSpace(v.Kind) == vpsKindSocks5 {
		return vpsKindSocks5
	}
	return vpsKindSSH
}

// vpsEgressURL 拼出这台 SOCKS5 的出口 URL（socks5://账号:口令@主机:端口）。
// 账号口令做 URL 编码（口令里可能有 $ # 等字符）；非 SOCKS5 返回空串。
func vpsEgressURL(v *db.VPSHost) string {
	if vpsKind(v) != vpsKindSocks5 || strings.TrimSpace(v.Host) == "" {
		return ""
	}
	up := url.UserPassword(v.SocksUser, v.SocksPassword).String()
	return fmt.Sprintf("socks5://%s@%s:%d", up, v.Host, v.Port)
}

// vpsEgressURLMasked 是给接口回显用的形状版：账号明文、口令掩码，便于人确认"是哪条"，
// 但绝不把口令回传到前端（与 SSH 私钥/其它渠道密钥同一套纪律）。
func vpsEgressURLMasked(v *db.VPSHost) string {
	if vpsKind(v) != vpsKindSocks5 || strings.TrimSpace(v.Host) == "" {
		return ""
	}
	up := url.User(v.SocksUser).String()
	if strings.TrimSpace(v.SocksPassword) != "" {
		up = url.UserPassword(v.SocksUser, notify.MaskedPrefix).String()
	}
	return fmt.Sprintf("socks5://%s@%s:%d", up, v.Host, v.Port)
}

// vpsSocks5Check 走 SOCKS5 拉一次 https://api.ipify.org，返回出口 IP（也就是"用它出网时对方看到的 IP"）。
func vpsSocks5Check(ctx context.Context, v *db.VPSHost) (string, error) {
	var auth *proxy.Auth
	if strings.TrimSpace(v.SocksUser) != "" {
		auth = &proxy.Auth{User: v.SocksUser, Password: v.SocksPassword}
	}
	d, err := proxy.SOCKS5("tcp", net.JoinHostPort(v.Host, strconv.Itoa(v.Port)), auth, proxy.Direct)
	if err != nil {
		return "", fmt.Errorf("SOCKS5 拨号器初始化失败：%w", err)
	}
	cd, ok := d.(proxy.ContextDialer)
	if !ok {
		return "", errors.New("SOCKS5 拨号器不支持带 ctx 的拨号")
	}
	client := &http.Client{
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			DialContext: cd.DialContext,
		},
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.ipify.org", nil)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("经 SOCKS5 出网失败：%w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
	ip := strings.TrimSpace(string(body))
	if resp.StatusCode != 200 || net.ParseIP(ip) == nil {
		return "", fmt.Errorf("SOCKS5 返回异常（HTTP %d）：%s", resp.StatusCode, truncateForLog(ip, 60))
	}
	return ip, nil
}

// applyEgressProxy 重算全局出口：登记的 SOCKS5（出口优先的那台，否则第一台）优先，
// 没有可用 SOCKS5 时才回落到 settings.global_proxy。改完即时下推给 MITM（与 SetGlobalProxy 一致）。
func (s *Server) applyEgressProxy() {
	if s == nil || s.m == nil {
		return
	}
	s.m.ApplyEgressProxy()
}

// ---- HTTP 接口 ----

func (s *Server) pgListVPS(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	rows, err := pg.ListVPS()
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	out := make([]map[string]any, 0, len(rows))
	for _, v := range rows {
		out = append(out, vpsDTO(v))
	}
	// callback_addr 的来源也一并回给 UI：让人一眼看出"当前回连用的是哪台"。
	cb := ""
	if h, ok := preferredVPSHost(pg); ok {
		cb = h
	} else {
		cb = config.CallbackAddr()
	}
	writeJSON(w, 200, map[string]any{"vps": out, "callback_host": cb})
}

func (s *Server) pgCreateVPS(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		Kind           string `json:"kind"` // ssh（默认）| socks5
		SocksUser      string `json:"socks_user"`
		SocksPassword  string `json:"socks_password"`
		PreferEgress   bool   `json:"prefer_egress"`
		Label          string `json:"label"`
		Host           string `json:"host"`
		Port           int    `json:"port"`
		User           string `json:"user"`
		SSHKey         string `json:"ssh_key"`
		SSHPassword    string `json:"ssh_password"`
		KeyPath        string `json:"key_path"`
		Note           string `json:"note"`
		PreferCallback bool   `json:"prefer_callback"`
		Enabled        *bool  `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	v, err := buildVPSFromRequest(nil, vpsReq{
		Kind: req.Kind, SocksUser: req.SocksUser, SocksPassword: req.SocksPassword, PreferEgress: req.PreferEgress,
		Label: req.Label, Host: req.Host, Port: req.Port, User: req.User,
		SSHKey: req.SSHKey, SSHPassword: req.SSHPassword, KeyPath: req.KeyPath, Note: req.Note,
		PreferCallback: req.PreferCallback, Enabled: req.Enabled,
	})
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	created, err := pg.CreateVPS(v)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.applyEgressProxy() // 新增的 SOCKS5（或勾了出口优先）要立刻成为出口
	writeJSON(w, 200, map[string]any{"vps": vpsDTO(created)})
}

func (s *Server) pgUpdateVPS(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "id 非法")
		return
	}
	cur, err := pg.GetVPS(id)
	if err != nil || cur == nil {
		writeErr(w, 404, "VPS 不存在")
		return
	}
	var req struct {
		Kind           *string `json:"kind"`
		SocksUser      *string `json:"socks_user"`
		SocksPassword  *string `json:"socks_password"` // 掩码/缺省 = 保留原口令
		PreferEgress   *bool   `json:"prefer_egress"`
		Label          *string `json:"label"`
		Host           *string `json:"host"`
		Port           *int    `json:"port"`
		User           *string `json:"user"`
		SSHKey         *string `json:"ssh_key"`      // 掩码值/缺省 = 保留原私钥
		SSHPassword    *string `json:"ssh_password"` // 掩码值/缺省 = 保留原口令
		KeyPath        *string `json:"key_path"`     // 显式传空串 = 清掉路径
		Note           *string `json:"note"`
		PreferCallback *bool   `json:"prefer_callback"`
		Enabled        *bool   `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	merged := vpsReq{
		Kind: cur.Kind, SocksUser: cur.SocksUser, PreferEgress: cur.PreferEgress,
		Label: cur.Label, Host: cur.Host, Port: cur.Port, User: cur.User,
		SSHKey: "", SSHPassword: "", KeyPath: cur.KeyPath, Note: cur.Note,
		PreferCallback: cur.PreferCallback, Enabled: &cur.Enabled,
	}
	if req.Kind != nil {
		merged.Kind = *req.Kind
	}
	if req.SocksUser != nil {
		merged.SocksUser = strings.TrimSpace(*req.SocksUser)
	}
	if req.SocksPassword != nil && !vpsKeyIsMasked(*req.SocksPassword) {
		merged.SocksPassword = *req.SocksPassword
	}
	if req.PreferEgress != nil {
		merged.PreferEgress = *req.PreferEgress
	}
	if req.Label != nil {
		merged.Label = *req.Label
	}
	if req.Host != nil {
		merged.Host = *req.Host
	}
	if req.Port != nil {
		merged.Port = *req.Port
	}
	if req.User != nil {
		merged.User = *req.User
	}
	if req.KeyPath != nil {
		merged.KeyPath = *req.KeyPath
	}
	if req.Note != nil {
		merged.Note = *req.Note
	}
	if req.PreferCallback != nil {
		merged.PreferCallback = *req.PreferCallback
	}
	if req.Enabled != nil {
		merged.Enabled = req.Enabled
	}
	// 私钥/口令：掩码或缺省 = 保留旧值（db 层用空串表示保留）。
	if req.SSHKey != nil && !vpsKeyIsMasked(*req.SSHKey) {
		merged.SSHKey = strings.TrimSpace(*req.SSHKey)
	}
	if req.SSHPassword != nil && !vpsKeyIsMasked(*req.SSHPassword) {
		merged.SSHPassword = *req.SSHPassword
	}
	// 说明：私钥留空（或缺省/掩码）→ 这里仍保持空串，db 层据此保留原私钥。
	v, err := buildVPSFromRequest(cur, merged)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	upd, err := pg.UpdateVPS(v)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.applyEgressProxy() // 出口优先/类型/凭据改动后重算出口
	writeJSON(w, 200, map[string]any{"vps": vpsDTO(upd)})
}

func (s *Server) pgDeleteVPS(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "id 非法")
		return
	}
	if err := pg.DeleteVPS(id); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.applyEgressProxy() // 删掉的若是当前出口，需要回落
	writeJSON(w, 200, map[string]any{"deleted": i64s(id)})
}

// pgCheckVPS 探活：跑一条只读命令（echo），把结果记进台账回给 UI。
func (s *Server) pgCheckVPS(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	id, ok := pathInt(r, "id")
	if !ok {
		writeErr(w, 400, "id 非法")
		return
	}
	v, err := pg.GetVPS(id)
	if err != nil || v == nil {
		writeErr(w, 404, "VPS 不存在")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	ok2, msg := false, ""
	if vpsKind(v) == vpsKindSocks5 {
		// SOCKS5：走一次 https://api.ipify.org，把【出口 IP】记进台账（也就是"用它出网时别人看到的 IP"）。
		ip, err := vpsSocks5Check(ctx, v)
		if err != nil {
			msg = err.Error()
		} else {
			ok2 = true
			msg = "SOCKS5 可用，出口 IP = " + ip
		}
	} else {
		out, code, err := s.vpsRun(ctx, v, "echo ARTEX_VPS_OK && uname -a && id -un", 30*time.Second)
		if err != nil {
			msg = err.Error()
		} else if code == 0 && strings.Contains(out, "ARTEX_VPS_OK") {
			ok2, msg = true, strings.TrimSpace(out)
		} else {
			msg = fmt.Sprintf("退出码 %d：%s", code, truncateForLog(out, 200))
		}
	}
	if e := pg.SetVPSCheck(id, ok2, msg); e != nil {
		log.Printf("[vps] 记录探活结果失败: %v", e)
	}
	writeJSON(w, 200, map[string]any{"ok": ok2, "message": msg})
}

// ---- 请求合并/校验 ----

type vpsReq struct {
	Kind           string
	SocksUser      string
	SocksPassword  string
	PreferEgress   bool
	Label          string
	Host           string
	Port           int
	User           string
	SSHKey         string
	SSHPassword    string
	KeyPath        string
	Note           string
	PreferCallback bool
	Enabled        *bool
}

// buildVPSFromRequest 归一化 + 校验（cur 为 nil 表示新建）。
func buildVPSFromRequest(cur *db.VPSHost, req vpsReq) (*db.VPSHost, error) {
	v := &db.VPSHost{}
	if cur != nil {
		*v = *cur
	}
	v.Label = strings.TrimSpace(req.Label)
	v.Host = strings.TrimSpace(req.Host)
	v.User = strings.TrimSpace(req.User)
	v.KeyPath = strings.TrimSpace(req.KeyPath)
	v.Note = strings.TrimSpace(req.Note)
	v.PreferCallback = req.PreferCallback
	v.Enabled = true
	if req.Enabled != nil {
		v.Enabled = *req.Enabled
	}
	v.Kind = vpsKind(&db.VPSHost{Kind: req.Kind})
	v.SocksUser = strings.TrimSpace(req.SocksUser)
	v.PreferEgress = req.PreferEgress
	v.Port = req.Port
	if v.Port == 0 {
		if v.Kind == vpsKindSocks5 {
			v.Port = 1080
		} else {
			v.Port = 22
		}
	}
	if v.Host == "" {
		return nil, errors.New("主机（IP 或域名）不能为空")
	}
	if v.Port < 1 || v.Port > 65535 {
		return nil, errors.New("端口必须在 1-65535")
	}
	if v.Kind == vpsKindSocks5 {
		if v.SocksUser == "" {
			return nil, errors.New("SOCKS5 出口需要账号（socks_user）")
		}
		v.User = "" // SOCKS5 不用 SSH 用户名
	} else if v.User == "" {
		v.User = "root"
	}
	if v.Label == "" {
		v.Label = v.Host
	}
	// 私钥/口令：显式给了新值就用新值；留空 = 保留（新建时为空也允许，允许先登记、后补凭据）。
	if k := strings.TrimSpace(req.SSHKey); k != "" && !vpsKeyIsMasked(k) {
		v.SSHKey = k
	}
	if pw := req.SSHPassword; pw != "" && !vpsKeyIsMasked(pw) {
		v.SSHPassword = pw
	}
	if sp := req.SocksPassword; sp != "" && !vpsKeyIsMasked(sp) {
		v.SocksPassword = sp
	}
	return v, nil
}

// ---- 回调地址优先用 VPS ----

// preferredVPSHost 取「回连地址该优先用的 VPS 主机」；没登记可用 VPS 时 ok=false。
func preferredVPSHost(pg *db.DB) (string, bool) {
	if pg == nil {
		return "", false
	}
	v, ok := pg.PreferredVPSHost()
	if !ok || v == nil || strings.TrimSpace(v.Host) == "" {
		return "", false
	}
	return strings.TrimSpace(v.Host), true
}

// seedVPSToolBinding 把 vps_exec 一次性绑给执行面（worker / 执行·内网 / 渗透测试）——
// 产品说明承诺的"登记后 worker/渗透测试/内网横向 自动可见"。flag 守卫，用户手动解绑不被覆盖。
func (s *Server) seedVPSToolBinding() {
	const flag = "vps_tool_bind_v1"
	if v, _, _ := s.m.pg.GetSetting(flag); v == "true" {
		return
	}
	for _, agentKey := range []string{"worker", "worker.intranet", "pentest"} {
		if err := s.m.pg.AddAgentToToolBinding(agentKey, []string{"vps_exec"}); err != nil {
			log.Printf("[vps] vps_exec 绑定 %s 失败: %v", agentKey, err)
			return // 出错不落 flag，下次启动重试
		}
	}
	_ = s.m.pg.SetSetting(flag, "true")
	log.Printf("[vps] vps_exec 已绑定：worker / worker.intranet / pentest")
}

// vpsLabel 显示名兜底（空名称时用 host）。放在 server 包里（不能给别的包的类型加方法）。
func vpsLabel(v *db.VPSHost) string {
	if v == nil {
		return ""
	}
	if strings.TrimSpace(v.Label) != "" {
		return v.Label
	}
	return v.Host
}

// vpsHostKeyCallback 实现 TOFU（首次信任）的主机密钥校验：
//   - 首次连接：把服务器公钥记进 <data>/vps_known_hosts，然后放行；
//   - 之后连接：必须与记录一致；不一致直接拒绝并提示，避免中间人冒充跳板机
//     拿到 root 口令与全部远端命令（原实现是 InsecureIgnoreHostKey）。
//
// 服务器重装/换机后指纹会变：确认无误后删掉 vps_known_hosts 里对应行重连即可。
func (s *Server) vpsHostKeyCallback() ssh.HostKeyCallback {
	path := filepath.Join(s.m.dir, "vps_known_hosts")
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		// x/crypto/ssh 传入的 hostname 通常带端口，但自定义 Dial 路径可能只有主机名；
		// knownhosts 的校验函数要求 host:port，缺端口会直接报
		// "SplitHostPort(...): missing port in address"。这里补齐默认 22。
		host := hostname
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(host, "22")
		}
		cb, err := knownhosts.New(path)
		if err == nil {
			switch e := cb(host, remote, key); {
			case e == nil:
				return nil
			case isUnknownHostKey(e):
				return appendKnownHost(path, host, key)
			case isHostKeyMismatch(e):
				return fmt.Errorf("VPS %s 的主机密钥与记录不一致：可能换机或遭中间人冒充。确认无误后删除 %s 中对应行再重试", host, path)
			default:
				return e
			}
		}
		if !os.IsNotExist(err) {
			return err
		}
		return appendKnownHost(path, host, key)
	}
}

func isUnknownHostKey(err error) bool {
	var ke *knownhosts.KeyError
	return errors.As(err, &ke) && len(ke.Want) == 0
}

func isHostKeyMismatch(err error) bool {
	var ke *knownhosts.KeyError
	return errors.As(err, &ke) && len(ke.Want) > 0
}

// appendKnownHost 追加一行 known_hosts（0600，不存在则创建）。
func appendKnownHost(path, hostname string, key ssh.PublicKey) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("记录 VPS 主机密钥失败: %w", err)
	}
	defer f.Close()
	_ = os.Chmod(path, 0o600)
	_, err = f.WriteString(knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key) + "\n")
	return err
}
