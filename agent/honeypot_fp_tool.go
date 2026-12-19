package agent

// 蜜罐指纹工具(L1.5)：SSH 算法表 + host key 复用 + TCP/IP 栈指纹。
//
// 与已有两层的关系：
//   honeypot_probe (L2)  行为探针：要发几十个请求，成本高
//   honeypot_fingerprint 本工具：一次 TCP 握手 + 一个 SYN，成本最低、最难伪造
//
// 用法建议：拿到新资产、准备投入较多预算之前先跑一次；命中就按蜜罐纪律处置。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"time"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/Autumn-27/artex/honeydetect"
)

// honeypotFingerprint 是 L1.5 协议/栈指纹工具。
func (t *ToolSet) honeypotFingerprint() actool.CoreTool {
	return readTool("honeypot_fingerprint",
		"蜜罐协议指纹(L1.5):对目标做一次 SSH 握手(不认证)取算法表与 host key 指纹,再发一个 SYN 取 TCP/IP 栈指纹,"+
			"三者合起来判断是不是精心伪装过的蜜罐(改 banner 骗不过这一层)。成本极低(1 个 TCP + 1 个 SYN),建议对新资产先跑一次。"+
			"命中 confirmed → 该方向不投递/不爆破/不利用;suspected → 只做被动只读观察。",
		obj(map[string]any{
			"host":       str("目标主机 IP/域名"),
			"port":       intp("SSH 端口,默认 22"),
			"asset_id":   idp("可选:把结果写回该资产(来自 list_assets)"),
			"skip_stack": map[string]any{"type": "boolean", "description": "可选:跳过 TCP/IP 栈指纹(非 Linux 平台或不想发原始包时)"},
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				Host      string `json:"host"`
				Port      int    `json:"port"`
				AssetID   int64  `json:"asset_id"`
				SkipStack bool   `json:"skip_stack"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Result{}, fmt.Errorf("参数错误: %w", err)
			}
			if a.Host == "" {
				return actool.Result{}, fmt.Errorf("host 必填")
			}
			port := a.Port
			if port <= 0 {
				port = 22
			}
			addr := net.JoinHostPort(a.Host, strconv.Itoa(port))

			out := map[string]any{"target": addr}
			var score float64
			var evidence []string

			// ---- SSH 算法表 + host key ----
			fp, fpErr := honeydetect.ProbeSSHFingerprint(addr, 6*time.Second)
			if fpErr != nil && (fp == nil || fp.Banner == "") {
				out["ssh_error"] = fpErr.Error()
			} else {
				s, ev := honeydetect.ScoreSSH(fp)
				score += s
				evidence = append(evidence, ev...)
				out["ssh"] = fp

				// host key 跨主机复用：蜜罐池最硬的破绽
				if fp != nil && fp.HostKeySHA256 != "" && t.as != nil {
					if count, hosts, err := t.as.RecordHostKey(fp.HostKeySHA256, a.Host, port, fp.HostKeyType); err == nil {
						rs, rev := honeydetect.ScoreHostKeyReuse(honeydetect.HostKeyReuse{
							Fingerprint: fp.HostKeySHA256, HostCount: count, Hosts: hosts,
						})
						score += rs
						if rev != "" {
							evidence = append(evidence, rev)
						}
						out["hostkey_reuse"] = map[string]any{"host_count": count, "hosts": hosts}
					}
				}
			}

			// ---- TCP/IP 栈指纹 ----
			if !a.SkipStack {
				if st, err := honeydetect.ProbeStack(addr, 5*time.Second); err != nil {
					out["stack_error"] = err.Error()
				} else {
					s, ev := honeydetect.ScoreStack(st)
					score += s
					evidence = append(evidence, ev...)
					out["stack"] = st
				}
			}

			if score > 1 {
				score = 1
			}
			state := honeydetect.State(score, 0)
			out["honeypot_score"] = score
			out["honeypot_state"] = state
			out["evidence"] = evidence

			// 写回资产（给了 asset_id 才落库）
			if a.AssetID > 0 && t.as != nil && score > 0 {
				_ = t.as.SetHoneypotScore(a.AssetID, score, evidence)
				_ = t.as.SetHoneypotState(a.AssetID, state)
			}

			return jsonResult(out)
		})
}
