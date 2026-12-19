package agent

// 批 6 L1(设计文档 HONEYPOT-DETECTION-DESIGN.md 二·L1 + 「处置策略」表):
// 蜜罐静态签名识别层在 agent 侧的挂点与 planner 处置纪律。
// - evaluateHoneypot:service 资产落库后跑 honeydetect 签名评估,score>0 时
//   回写资产 honeypot_score/evidence(db.SetHoneypotScore,取更高分+证据去重),
//   并写一条 fact 进探索图锚定该资产(planner 每轮态势可见)。全部 best-effort,
//   失败不影响资产登记主流程。
// - plannerHoneypotRules:处置纪律,与批 5 红线同风格的代码固定尾(不可被 DB
//   正文覆盖),plannerSystem 统一追加。

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/honeydetect"
)

// plannerHoneypotRules 是 planner 的蜜罐处置纪律(设计文档「处置策略」表):
// 双信号才封锁,单信号只降级,疑似蜜罐上不投递/不爆破/不利用。
const plannerHoneypotRules = `

**蜜罐处置纪律(不可编辑)**:
1. 态势里的 honeypot_assets 带 state 字段:
   - state=confirmed(双信号:静态签名 + 行为特征,或已知默认值产品的确定签名):**停止在该方向派意图**,不投递工具/载荷、不爆破、不利用;涉及反制型(MySQL 读客户端文件、客户端诱导)时连客户端连接都不发起;已在该方向跑的意图让它以最低交互收尾;
     **但不要就这么走开**:立刻调 honeypot_neighbors(asset_id) 抽真实目标线索——证书 SAN、CT 日志同主体域名、页面引用的外部资源、重定向目标、同 /24 邻居。拿到候选后**派意图去打这些候选**(先只读确认,再升阶梯),这才是"绕开蜜罐打真目标";回到蜜罐身上继续探只会被它记录。
     若 honeypot_neighbors 返回 isolated=true(五类线索全空,典型演练环境:假域名+假证书+独享 IP+页面无外链):**该方向判死,放弃**——cancel 相关 open 意图,写一条结论事实说明"发现孤立蜜罐",然后转向其它资产。
     如果 list_untested_assets 已经没有可用资产(全部方向都是孤立蜜罐),**调 abandon_dead_end(reason)** 直接判死收口:
     它会作废所有 open 意图、写结论事实、结束任务(Reason 标记为 dead_end)。
     不要为了跑满预算去打蜜罐,也不要把这种收口当成 goal_met(目标并没有达成,是目标本身就是假的)。
   - state=suspected(单信号):**降级交互**——只被动/只读观察,不投递、不爆破、不利用;单信号不得封锁方向(可能误报,放弃真实目标的代价比打蜜罐更大)。
2. 怀疑某资产是蜜罐但还没探过时,用 honeypot_probe(url 或 host+port + asset_id) 主动探一把再决定;它会给 static_score/behavioral_score/state 与处置建议。探测很轻(默认十余个包),但不要对同一目标反复探。
3. 全阴性【不等于】非蜜罐(高交互/加固蜜罐对自动化识别免疫):对无信号目标同样不投放高价值 exploit、控制请求噪声。
   - honeypot_probe 还会给 **authenticity(业务真实性)** 分:域名年龄/证书透明度史/历史快照/搜索收录。
     蜜罐能克隆系统但克隆不了历史,所以低真实性(authenticity<0.3)即使没有蜜罐信号也按 suspected 对待;
     真实性≥0.6 才允许进入"阶梯投入"的下一级(侦察→无害验证→低价值打点→高价值 exploit)。
4. 阶梯投入纪律:任何方向都必须逐级升,不允许跳级;每升一级要求"真实性证据 or 已确认漏洞"之一。
5. 拿到立足点之后先验这台机器:honeypot_login_check(session_id) 跑一次只读检查包(内存两采样/进程表/负载/账号/根目录时间戳)。
   score≥0.85 直接丢弃立足点、封锁该方向;≥0.6 只做只读观察,不投递工具/凭据。
   出网可疑时用 honeypot_egress_check(session_id):目标声称成功但平台没收到回连 = 执行结果是伪造的。
6. 行为信号要读 detail:identity_rotation(同一请求返回不同身份)、uniform_response(所有路径同一页面)、frozen_clock(响应时钟不推进)、constant_latency(零抖动)、ssh_twisted_error / ssh_silent_accept 都是自动化痕迹,确认后按 confirmed 处置。`

// honeypotConfidence 把评分映射到处置档:≥0.9 high、≥0.6 medium(其余不记录)。
func honeypotConfidence(score float64) string {
	if score >= 0.9 {
		return "high"
	}
	return "medium"
}

// evaluateHoneypot 是 service 资产落库后的 L1 签名评分挂点(insert_assets 与
// httpx 回写同路径)。best-effort:任何失败都只影响蜜罐标记,不影响资产登记。
func (t *ToolSet) evaluateHoneypot(assetID int64, v honeydetect.ServiceView) {
	if assetID <= 0 {
		return
	}
	score, evidence := honeydetect.Evaluate(v)
	if score <= 0 {
		return
	}
	if t.as != nil {
		_ = t.as.SetHoneypotScore(assetID, score, evidence)
		// 静态分单独就能定性的只有"已知默认值产品的确定签名"(≥0.95)，
		// 其余一律按单信号降级(suspected)，等 L2 行为探测补第二信号。
		_ = t.as.SetHoneypotState(assetID, honeydetect.State(score, 0))
	}
	if t.ts == nil || t.taskID <= 0 {
		return
	}
	conf := honeypotConfidence(score)
	state := honeydetect.State(score, 0)
	payload := map[string]any{
		"summary": fmt.Sprintf("蜜罐静态信号 #%d:score=%.2f(%s/%s)", assetID, score, conf, state),
		"detail":  "命中签名: " + strings.Join(evidence, "; ") + "。处置:单信号只降级交互(被动/只读),不投递/不爆破/不利用;双信号命中才封锁方向。",
		// 签名匹配是对 banner/title/证书的直接观察 → observed;
		// honeypot_confidence 另记处置档(high/medium,评分映射)。
		"confidence":          FactConfidenceObserved,
		"honeypot_score":      score,
		"honeypot_state":      state,
		"honeypot_confidence": conf,
		"honeypot_signatures": evidence,
	}
	_, _ = t.ts.AddNode(db.KindFact, payload, 5, "confirmed", t.worker, []int64{assetID})
}

// urlPort 从 URL 取端口(缺省按 scheme),取不到返回 0。
func urlPort(raw string) int {
	u, err := url.Parse(raw)
	if err != nil {
		return 0
	}
	if p := u.Port(); p != "" {
		var n int
		if _, err := fmt.Sscanf(p, "%d", &n); err == nil {
			return n
		}
		return 0
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return 80
	case "https":
		return 443
	}
	return 0
}
