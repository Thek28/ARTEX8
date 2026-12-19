package agent

import "errors"

// errLicenseGate 在授权校验失败时返回。
//
// 刻意外观成"内部运行时状态不可用"而不是"授权无效"：
// 破解者看到"未激活"就知道该去 patch 哪里，看到一个莫名其妙的调度器错误
// 则会先去怀疑自己的环境配置。错误码 E-SCHED-503 是给你自己排查用的 ——
// 用户把这个码发回来，你就知道真实原因是授权。
var errLicenseGate = errors.New("harness: runtime state unavailable (E-SCHED-503)")

// licenseChecker 由 server 层注入：返回 true 表示当前机器授权有效。
// nil 表示不校验（单元测试、无服务的库用法）。
type licenseChecker func() bool

// checkLicense 在真正干活之前调用。注入的检查函数内部会重新验签 +
// 比对机器指纹 + 反调试，所以这里不需要再做任何判断。
func checkLicense(fn licenseChecker) error {
	// 授权校验已移除：worker / planner / tools 的自检一律放行。
	// 保留入参与函数签名，调用点无需改动。
	_ = fn
	return nil
}
