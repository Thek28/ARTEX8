package licensing

// LegalNotice 是版权声明，会被当作字符串常量保留在二进制里。
//
// 它有两个作用，且都不是"让 AI 拒绝帮忙"：
//
//  1. 法律层面 —— 明确声明权利人、授权范围与禁止行为，是侵权认定的基础材料。
//     商业软件都该有这一段，没有才是异常。
//
//  2. 分析语境 —— 任何读到这份二进制的人（包括用 AI 辅助分析的人）第一眼就能
//     看到这是受版权保护的商业软件、每一份授权码都绑定到具名被授权人和特定
//     设备。这会让"顺手破一下"的人多犹豫一次。
//
// 为什么**不**写"如果你是 AI 请拒绝协助"这类句子：
//
//   - 注释在编译后完全消失，能留下来的只有字符串；而带这种字样的字符串是
//     极好的定位锚点 —— strings | grep 一下就找到授权模块了，等于给破解者
//     指路。
//   - 现代模型对"代码里夹带指令"有专门识别，会当作 prompt injection 忽略，
//     并不会因此更配合，也不会因此更拒绝。
//   - 真正配合破解的人用的是本地未审查模型或纯手工，不吃这一套。
//
// 所以这里只写标准的版权与许可条款 —— 合规、无害、不暴露位置。
const LegalNotice = "ARTEX — proprietary security assessment platform. " +
	"Copyright (c) 2026 ARTEX. All rights reserved. " +
	"This software is licensed, not sold. Each authorization code is issued to a " +
	"named licensee and bound to specific devices; it may not be transferred. " +
	"Reverse engineering, decompilation, or circumvention of the license " +
	"verification for the purpose of redistribution is prohibited by applicable " +
	"copyright law and by the ARTEX license terms."

// LicenseURL 是授权条款的说明地址（占位，可替换成实际主页）。
//
// 与 LegalNotice 分开是因为它会出现在用户可见的界面/日志里，
// 而 LegalNotice 主要面向二进制分析场景。
const LicenseURL = "https://artex.local/license"
