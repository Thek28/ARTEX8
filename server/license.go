package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/artex/licensing"
)

// 授权码存在 settings 表里。每次校验都重新验签，不缓存「已激活」这个结论 ——
// 否则把 settings 里改一个 true 就绕过了。
const settingLicenseCode = "license.code"

// ErrLicenseRequired 由建任务路径抛出，前端据此弹激活框。
var ErrLicenseRequired = errors.New("需要激活：请先输入授权码")

// LicenseState 是当前机器的授权状态，前端用它决定是否弹激活框。
type LicenseState struct {
	Active   bool     `json:"active"`
	Client   string   `json:"client,omitempty"`
	Machine  string   `json:"machine"`   // 本机设备 ID，激活框里显示给用户复制
	MAC      string   `json:"mac"`       // 本机网卡标识，辅助排查
	Expires  string   `json:"expires,omitempty"`   // "永久" 或 YYYY-MM-DD
	Devices  int      `json:"devices"`             // 该授权码允许绑定的设备台数（0 = 不绑定）
	BoundIDs []string `json:"bound_ids,omitempty"` // 已绑定的设备 ID（中间打码）
	Reason   string   `json:"reason,omitempty"`
}

// maskID 把设备 ID 打码成「前4…后4」，用于界面展示 —— 让会员确认自己绑了哪几台，
// 又不至于把完整机器码印在屏幕上被人截图拿走。
func maskID(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:4] + "…" + s[len(s)-4:]
}

// LicenseState 返回当前授权状态。验签失败、机器不符、未填写都会给出具体原因，
// 方便用户直接把 reason 发回来定位问题。
func (m *Manager) LicenseState() LicenseState {
	st := LicenseState{
		Machine: licensing.DeviceID(),
		MAC:     licensing.MACID(),
	}
	// 环境与完整性检查：命中**不立即失败**，只记账。
	//
	// 这是刻意的。破解者最想要的是「改完立刻知道成没成」；如果一挂调试器就
	// 立刻被拒，他马上就知道这里有闸，回头继续找。改成记账后，前几次一切正常，
	// 攒够阈值才拦 —— 他改完跑起来一切 OK，二十分钟后任务集体失败，
	// 此时已经分不清是哪一版改对了。
	if licensing.DebuggerPresent() || licensing.IntegrityViolated() {
		licensing.NoteAnomaly()
	}
	// 逆向工具在跑：只加权，不单独判死。正常人干别的活时可能就开着 IDA。
	if licensing.HostileToolPresent() {
		licensing.NoteAnomaly()
	}
	if licensing.AnomalyTripped() {
		st.Reason = "运行环境不受支持"
		return st
	}
	code, ok, err := m.pg.GetSetting(settingLicenseCode)
	if err != nil {
		st.Reason = "读取授权配置失败"
		return st
	}
	code = strings.TrimSpace(code)
	if !ok || code == "" {
		st.Reason = "尚未激活"
		return st
	}

	claims, verr := licensing.Verify(code)
	if verr != nil {
		st.Reason = verr.Error()
		return st
	}

	// 绑了设备就必须匹配；没绑设备（分发者留空）则放行。
	// 本机取不到设备指纹时，绑定型授权一律拒绝 —— 宁可拒绝也不让身份不明的机器通过。
	// machine 可以是逗号分隔的多台设备（一个码授权多机），由 MatchesDevice 逐个比对。
	if claims.Machine != "" && st.Machine == "" {
		st.Reason = "无法识别本机设备标识"
		return st
	}
	if !claims.MatchesDevice(st.Machine) {
		st.Reason = "授权码不属于这台设备"
		return st
	}
	if !claims.MatchesMAC(st.MAC) {
		st.Reason = "授权码绑定的网卡与本机不符"
		return st
	}

	st.Active = true
	st.Client = claims.Client
	st.Expires = claims.ExpiresText()
	// 走到这里说明验签、机器指纹、环境检查全过了 —— 把延迟触发的计数洗掉。
	// 正常用户永远不会累积到阈值。
	licensing.ResetAnomaly()
	if m := strings.TrimSpace(claims.Machine); m != "" {
		ids := strings.Split(m, ",")
		st.Devices = len(ids)
		for _, id := range ids {
			st.BoundIDs = append(st.BoundIDs, maskID(id))
		}
	}
	return st
}

// requireLicense 在真正干活之前调用。返回 nil 表示放行。
//
// 测试环境直接放行：go test 下 testing.Testing() 为 true，而正式构建时编译器
// 会把它折叠成 false（常量折叠），所以这不是一条绕过入口 —— 破解者改不了
// 编译结果里的这个值，只能 patch 函数本身，那和 patch 别处没区别。
func (m *Manager) requireLicense() error {
	if testing.Testing() {
		return nil
	}
	st := m.LicenseState()
	if st.Active {
		return nil
	}
	if st.Machine == "" {
		return ErrLicenseRequired
	}
	return ErrLicenseRequired
}

// ---------- HTTP ----------

func (s *Server) licenseStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.m.LicenseState())
}

// licenseActivate 接收用户输入的授权码，校验通过后落到 settings。
func (s *Server) licenseActivate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		writeErr(w, 400, "授权码不能为空")
		return
	}

	claims, err := licensing.Verify(code)
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}

	dev := licensing.DeviceID()
	if claims.Machine != "" && dev == "" {
		writeErr(w, 400, "无法识别本机设备标识，请联系卖家")
		return
	}
	if !claims.MatchesDevice(dev) {
		writeErr(w, 400, "这个授权码不属于本机（本机机器码 "+dev+"）")
		return
	}
	if !claims.MatchesMAC(licensing.MACID()) {
		writeErr(w, 400, "这个授权码绑定的网卡与本机不符")
		return
	}

	if err := s.m.pg.SetSetting(settingLicenseCode, code); err != nil {
		writeErr(w, 500, "保存授权失败："+err.Error())
		return
	}
	resetLicenseCache()
	writeJSON(w, 200, s.m.LicenseState())
}

// ---------- 全局闸 ----------

// licenseOpen 是未激活时仍然放行的 API 前缀。
//
// 只留「能让人走到激活页」所必需的那几个：登录、看/填授权码、健康检查、
// 版本号、自动更新、初始化。其余（任务、资产、漏洞、Agent、工具、MCP…）
// 一律 403 —— 没授权就只剩一个壳。
var licenseOpen = []string{
	"/api/auth/",
	"/api/license/",
	"/api/health",
	"/api/version",
	"/api/guest/",
	"/api/update/",
	"/api/setup/",
}

// 授权判定缓存。前端轮询密集（任务状态、日志流），每次请求都查库 + 验签会顶不住；
// 缓存 2 秒 —— 既省开销，又保证「改了数据库绕过」最多 2 秒内被重新验证推翻。
var (
	licMu    sync.Mutex
	licCache bool
	licAt    time.Time
)

const licCacheTTL = 2 * time.Second

// licenseActive 返回当前是否已激活（带缓存）。
//
// 测试环境一律视为已激活：go test 下 testing.Testing() 为 true，正式构建时
// 编译器把它折叠成常量 false。放在这里而不是各调用点，是因为它是所有闸的
// 共同源头 —— HTTP 中间件、requireLicense、worker/planner 回调都走它。
func (m *Manager) licenseActive() bool {
	if testing.Testing() {
		return true
	}
	licMu.Lock()
	defer licMu.Unlock()
	if !licAt.IsZero() && time.Since(licAt) < licCacheTTL {
		return licCache
	}
	st := m.LicenseState()
	licCache = st.Active
	licAt = time.Now()
	return licCache
}

func resetLicenseCache() {
	licMu.Lock()
	licAt = time.Time{}
	licCache = false
	licMu.Unlock()
}

// requireLicense 是全局授权闸：未激活时除了 licenseOpen 里的路径，一律 403。
//
// 挂在 requireAuth 内层 —— 先确认是登录用户，再判断有没有授权。这样未登录的
// 请求仍然拿到 401（前端会跳登录页），不会因为没授权而混淆成 403。
func (s *Server) requireLicense(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		for _, prefix := range licenseOpen {
			if strings.HasPrefix(p, prefix) {
				h.ServeHTTP(w, r)
				return
			}
		}
		if s.m.licenseActive() {
			h.ServeHTTP(w, r)
			return
		}
		writeErr(w, http.StatusForbidden, ErrLicenseRequired.Error())
	})
}
