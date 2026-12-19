package agent

// 绕行(honeypot_neighbors):确认一个蜜罐之后，别把预算浪费在它身上——
// 从它身上抽线索去找【真正的目标】：证书 SAN、证书透明度日志、页面引用、
// 重定向目标、同 /24 邻居。全部被动/只读，且明确限速。
//
// 与 honeypot_probe 的分工:
//   honeypot_probe    判"这个目标是不是蜜罐"（打之前/打进去之前）
//   honeypot_neighbors 判"蜜罐旁边哪个才是真目标"（判完之后往哪打）

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/honeydetect"
)

// honeypotNeighbors 返回蜜罐邻域候选(真实目标线索)。
func (t *ToolSet) honeypotNeighbors() actool.CoreTool {
	return readTool("honeypot_neighbors",
		"蜜罐邻域推断(绕行):已确认/疑似蜜罐的资产上,抽真实目标的线索——证书 SAN、CT 日志同主体域名、页面引用的外部资源、重定向目标、同 /24 邻居。"+
			"返回按线索强度排序的候选清单(域名/IP + 依据)。用法:确认某资产是蜜罐后,不要继续打它,而是用这里给出的候选去派意图。"+
			"全部被动/只读;同段邻居只做单包存活探测并限速,别把蜜罐网段扫成告警。",
		obj(map[string]any{
			"asset_id": idp("蜜罐资产 id(来自 list_assets / graph_overview 的 honeypot_assets)"),
			"url":      str("可选:直接给 URL(与 asset_id 二选一)"),
			"limit":    intp("候选数量上限(默认 12)"),
			"probe_subnet": map[string]any{
				"type":        "boolean",
				"description": "可选:是否探测同 /24 邻居存活(默认 false;开了也只做 TCP 连接测试、限速)",
			},
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				AssetID     int64  `json:"asset_id"`
				URL         string `json:"url"`
				Limit       int    `json:"limit"`
				ProbeSubnet bool   `json:"probe_subnet"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			if a.Limit <= 0 {
				a.Limit = 12
			}

			target := strings.TrimSpace(a.URL)
			var ipHint, domainHint string
			if a.AssetID > 0 && t.as != nil {
				if row, err := t.as.NeighborSeed(a.AssetID); err == nil {
					if target == "" && row.URL != "" {
						target = row.URL
					}
					ipHint, domainHint = row.IP, row.Domain
				}
			}
			if target == "" && ipHint == "" && domainHint == "" {
				return actool.Errorf("需要 asset_id 或 url"), nil
			}

			cfg := honeydetect.ProbeConfig{Timeout: 6 * time.Second}
			var leads []honeydetect.Lead

			// 1) 页面引用(从蜜罐页面里抓外部域名)
			if target != "" {
				if v, err := honeydetect.FetchView(ctx, target, cfg); err == nil {
					leads = append(leads, honeydetect.LeadsFromPage(target, v.Body)...)
				}
			}

			// 2) 证书 SAN(蜜罐常复用业务证书)
			host := domainHint
			if host == "" && target != "" {
				host = honeydetect.DomainFromURL(target)
			}
			port := 443
			if target != "" && strings.HasPrefix(strings.ToLower(target), "http://") {
				port = 80
			}
			if port == 443 {
				addr := host
				if addr != "" && !strings.Contains(addr, ":") {
					addr = fmt.Sprintf("%s:%d", addr, 443)
				}
				if v, err := honeydetect.ProbeTLS(ctx, addr, cfg); err == nil && v.CertSubject != "" {
					leads = append(leads, honeydetect.LeadsFromCertSAN(certNames(v.CertSubject, v.Banner), host)...)
				}
			}

			// 3) CT 日志同主体域名
			if host != "" {
				if names, err := honeydetect.CTNames(ctx, host, 8*time.Second, 40); err == nil {
					leads = append(leads, honeydetect.LeadsFromCT(names, host)...)
				}
			}

			// 4) 同 /24 邻居(可选,限速)
			var subnet []string
			if a.ProbeSubnet && ipHint != "" {
				for _, cand := range honeydetect.SubnetCandidates(ipHint, 8) {
					if aliveWithin(ctx, cand, 2*time.Second) {
						subnet = append(subnet, cand)
						leads = append(leads, honeydetect.Lead{
							Value: cand, Kind: "ip", Source: "subnet", Weight: 0.45,
							Note: "与蜜罐同 /24 且端口可连,可能是真实业务主机",
						})
					}
					time.Sleep(300 * time.Millisecond) // 限速:别把蜜罐网段扫成告警
				}
			}

			ranked := honeydetect.RankLeads(leads, a.Limit)
			out := make([]map[string]any, 0, len(ranked))
			for _, l := range ranked {
				out = append(out, map[string]any{
					"value": l.Value, "kind": l.Kind, "source": l.Source,
					"weight": round2(l.Weight), "why": l.Note,
				})
			}

			// 孤立蜜罐:五条线索全空 = 这方向没有真目标可打,直接判死。
			// 判定口径(与 planner 纪律一致):
			//   · 必须是 confirmed/suspected 蜜罐才会走到这里;
			//   · 候选为 0 说明它没有业务邻居(假域名/假证书/独享 IP/页面无外链);
			//   · 这种目标继续投入只会被记录,所以建议放弃该方向。
			isolated := len(out) == 0
			if isolated && t.ts != nil && t.taskID > 0 {
				payload := map[string]any{
					"summary": fmt.Sprintf("孤立蜜罐(资产 #%d):五类线索全为空,无真实目标可绕行", a.AssetID),
					"detail": "证书 SAN / CT 日志 / 页面引用 / 重定向 / 同段全部无候选 —— 该目标没有业务邻居," +
						"典型演练环境(假域名+假证书+独享 IP+页面无外链)。处置:放弃该方向,不投递、不爆破、不再探测;" +
						"若本任务剩余可行方向为 0,直接收口并在结论里写明「目标为孤立蜜罐」。",
					"confidence":           FactConfidenceObserved,
					"honeypot_isolated":    true,
					"honeypot_neighbor_of": a.AssetID,
				}
				_, _ = t.ts.AddNode(db.KindFact, payload, 6, "confirmed", t.worker, []int64{a.AssetID})
			}

			// 线索进图:planner 下一轮就能拿去派意图。
			if t.ts != nil && t.taskID > 0 && len(out) > 0 {
				summary := fmt.Sprintf("蜜罐邻域线索(资产 #%d):%d 条候选,最强 %s(%s)",
					a.AssetID, len(out), ranked[0].Value, ranked[0].Source)
				payload := map[string]any{
					"summary":              summary,
					"detail":               "绕行依据:" + buildLeadsDetail(ranked) + "。处置:停止对蜜罐的投入,把候选当新的侦察入口(只读优先)。",
					"confidence":           FactConfidenceInferred,
					"honeypot_neighbor_of": a.AssetID,
					"leads":                out,
				}
				_, _ = t.ts.AddNode(db.KindFact, payload, 5, "confirmed", t.worker, []int64{a.AssetID})
			}

			advice := "把候选当新的侦察入口(先只读):域名走 DNS/证书/页面确认,IP 走单包指纹。" +
				"确认是真业务再升阶梯投入;不要回头再打蜜罐(它只会记录你)。"
			if isolated {
				advice = "孤立蜜罐:五类线索全空,没有可绕行的真实目标。放弃该方向——cancel 相关的 open 意图," +
					"写一条结论事实,然后转向其它资产;如果 list_untested_assets 已经为空,本任务到此收口,结论里写明「目标为孤立蜜罐」。"
			}
			return jsonResult(map[string]any{
				"source_asset": a.AssetID,
				"candidates":   out,
				"isolated":     isolated,
				"subnet_alive": subnet,
				"advice":       advice,
				"note":         "线索强度:证书 SAN 0.7 > 重定向 0.6 > 页面引用 0.55 > CT 日志 0.5 > 同段存活 0.45。",
			})
		})
}

// certNames 从证书 subject 解析出 SAN 列表(Go 的 tls 已解析出 DNSNames,这里兜底解析 CN)。
func certNames(subject, dnsNames string) []string {
	var out []string
	for _, part := range strings.Split(subject, ",") {
		p := strings.TrimSpace(part)
		if strings.HasPrefix(p, "CN=") {
			out = append(out, strings.TrimPrefix(p, "CN="))
		}
	}
	for _, d := range strings.Split(dnsNames, ",") {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, d)
		}
	}
	return out
}

// aliveWithin 只做 TCP 连接测试(不发应用层数据),带超时。
func aliveWithin(ctx context.Context, host string, timeout time.Duration) bool {
	for _, port := range []string{"443", "80", "22"} {
		d := net.Dialer{Timeout: timeout}
		c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(host, port))
		if err == nil {
			c.Close()
			return true
		}
	}
	return false
}

func buildLeadsDetail(leads []honeydetect.Lead) string {
	parts := make([]string, 0, len(leads))
	for i, l := range leads {
		if i >= 6 {
			break
		}
		parts = append(parts, fmt.Sprintf("%s(%s,%.2f)", l.Value, l.Source, l.Weight))
	}
	sort.SliceStable(parts, func(i, j int) bool { return false })
	return strings.Join(parts, "、")
}
