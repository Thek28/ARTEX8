package server

// 内置前置代理（已废弃，2026-11 移除）。
//
// 原设计：ARTEX 自己起第二个 mihomo 跑机场订阅，把它的出口当前置代理，
// 用户机器上不必装 Clash。原因是代理池那个 mihomo 的 mixed-port 是「出口」，
// 前置是「入口」，一个实例只能有一个 mixed-port，合起来会成环。
//
// 为什么删掉：
//   ① 实测链路过长 —— 出口流量要过 mihomo(17890) → mihomo(17892) → 机场节点
//      → 网关，四跳，日志里反复出现 127.0.0.1:17892 i/o timeout；
//   ② 用户手上基本都有现成的前置（本机 Clash Verge / 自建代理 / 静态代理），
//      再起一个 mihomo 纯属重复建设；
//   ③ 少一个常驻进程、少一份订阅配置要维护、少一处会失败的地方。
//
// 现在的前置来源（按优先级，见 upstreamOf）：
//   1. gateway.upstream   —— 用户在网关页手填（Clash Verge 之类）
//   2. static.upstream    —— 静态代理页填的前置
//   3. 静态节点列表第一个  —— 只贴了静态代理清单时自动拿第一个当前置
//
// 网关账密（host/username/password/region）只负责「出口池」：生成 GW-01..N
// 共 N 个 sid 会话，任务执行时 IP 被封/被墙由代理池自动切到别的节点。
//
// 保留下面的空壳是为了：
//   · 数据库里 BuiltinUpstream / BuiltinUpstreamURL / BuiltinUpstreamFilter /
//     BuiltinUpstreamPort / BuiltinUpstreamErr 这些字段还在（老配置能读进来，
//     不会因为字段消失而解析失败）；
//   · server 里 90 处调用点不用全部改签名，降低改动风险。
// 所有方法都退化成空操作，启动时不再起任何进程。

import (
	"log"

	"github.com/Autumn-27/artex/db"
)

// builtinUpstreamMgr 保留类型仅为兼容旧调用点，不再持有任何进程。
type builtinUpstreamMgr struct{}

var builtinUp = &builtinUpstreamMgr{}

// Port 恒返回 0：没有内置前置在跑。
func (b *builtinUpstreamMgr) Port() int { return 0 }

// Stop 是空操作（幂等）。老代码在切配置/停池时会调它，不能panic。
func (b *builtinUpstreamMgr) Stop() {}

// StartBuiltinUpstream 保留签名但不再启动任何进程。
//
// 调用点分散在保存网关 / 启用代理池 / 配置热更新三处，统一在这里兜住，
// 顺便把库里可能残留的 BuiltinUpstream 标记清掉 —— 否则界面上还会显示
// 「内置前置已启动」，用户以为它在工作。
func (s *Server) StartBuiltinUpstream(p *db.ProxyPool) error {
	if p == nil {
		return nil
	}
	if p.BuiltinUpstream {
		log.Printf("[proxy-pool] 内置前置已废弃，忽略 builtin_upstream=true（前置请用 gateway.upstream 或静态代理）")
	}
	p.BuiltinUpstream = false
	p.BuiltinUpstreamURL = ""
	p.BuiltinUpstreamFilter = ""
	p.BuiltinUpstreamPort = 0
	p.BuiltinUpstreamErr = ""
	return nil
}
