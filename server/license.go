package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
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
	// 授权校验已移除：任何机器一律视为已激活。
	// 不再验签、不再比对机器码/网卡、也不再做反调试与完整性检测。
	// 返回字段与原来一致，前端无需改动。
	return LicenseState{
		Active:  true,
		Machine: licensing.DeviceID(),
		MAC:     licensing.MACID(),
		Expires: "永久",
	}
}

// requireLicense 在真正干活之前调用。返回 nil 表示放行。
//
// 测试环境直接放行：go test 下 testing.Testing() 为 true，而正式构建时编译器
// 会把它折叠成 false（常量折叠），所以这不是一条绕过入口 —— 破解者改不了
// 编译结果里的这个值，只能 patch 函数本身，那和 patch 别处没区别。
func (m *Manager) requireLicense() error {
	// 授权校验已移除：建任务、执行、规划一律放行。
	return nil
}

// ---------- HTTP ----------

func (s *Server) licenseStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, s.m.LicenseState())
}

// licenseActivate 接收用户输入的授权码，校验通过后落到 settings。
func (s *Server) licenseActivate(w http.ResponseWriter, r *http.Request) {
	// 授权校验已移除：无论提交什么内容（包括空值）都直接返回已激活，
	// 前端不会再弹激活框，旧页面点“激活”也不会报错。
	var req struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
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
	// 授权校验已移除：所有调用点（HTTP 中间件、worker、planner）一律放行。
	return true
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
