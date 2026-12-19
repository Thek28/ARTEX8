// 授权：已移除（0.3.63 起）。
//
// 历史背景：0.3.62 及之前，启动前有一道授权闸（runLicenseCheck），读包根的
// license.dat 或 config.json 的 license_key，校验 machine / mac 双绑定；
// HTTP 层还有一个隐藏拦截器（server.Init3），未授权时所有 API 返回伪装成
// 404 的纯文本。整套机制在 0.3.63 按 YG 要求去掉。
//
// 现在这个文件只保留一个恒真的占位函数，让 main.go 的调用点不用改动结构。
// 如果以后要恢复授权，从 packaging/license-off-<时间戳>/ 里取回原文件即可。
package main

// runLicenseCheck 恒真：不再校验任何授权内容。
//
// 保留函数名和返回类型，是为了让 main.go 的启动顺序（授权闸 → 单实例锁 →
// 打开存储 → 绑端口）在代码结构上保持不变，将来要恢复也只需换回实现。
func runLicenseCheck() bool { return true }
