package agent

// 蜜罐行为探针(L2)工具 + 双信号判定(HONEYPOT-DETECTION-DESIGN.md 二·L2/处置策略)。
//
// 与 L1 的分工:
//   L1 在资产落库时自动跑(honeypot.go evaluateHoneypot),只看静态签名(banner/title/证书);
//   L2 是本工具,主动做少量低噪声行为探测(重复请求身份轮替、随机路径万能响应、
//   响应时钟、延迟抖动、SSH 协议异常),把"改过 banner 的蜜罐"和"商用/自研蜜罐"捞出来。
//
// 判定口径(honeydetect.State):只有双信号(静态≥0.60 且 行为≥0.50)或行为单独≥0.85、
// 静态单独≥0.95 才判 confirmed;单侧信号只判 suspected(降级交互,不封锁方向)。
// 误报是事故——把真实资产判成蜜罐等于平台自己放弃目标,所以宁松不严。

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	actool "github.com/Autumn-27/norma/tool"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/honeydetect"
)

// honeypotProbe 是 worker/planner 可调用的蜜罐行为探测工具。
func (t *ToolSet) honeypotProbe() actool.CoreTool {
	return readTool("honeypot_probe",
		"蜜罐行为探测(L2):对目标做少量低噪声探测(同一请求重复看身份轮替、随机路径看万能响应、响应时钟/延迟、SSH 协议异常、TLS 证书),结合静态签名给出 suspected/confirmed 判定并写入资产。"+
			"命中 confirmed 时按蜜罐纪律处置:该方向不再派意图、不投递/不爆破/不利用;suspected 只降级为被动只读观察。"+
			"拿不准时先探再打,别把时间浪费在假目标上,也别因为一个弱信号就放弃真实目标。",
		obj(map[string]any{
			"url":      str("目标 URL(含 scheme,如 http://10.0.0.5:8080)。与 host/port 二选一"),
			"host":     str("目标主机(配合 port 用)"),
			"port":     intp("端口;省略时按 url 推导,host 模式默认 80"),
			"asset_id": idp("可选:把结果写回该资产(来自 list_assets)。给了才落库,否则只回结果"),
			"deep":     map[string]any{"type": "boolean", "description": "可选:加大探测预算(重复 5 次/随机 12 条),默认 false"},
			"open_ports": map[string]any{
				"type": "array", "items": map[string]any{"type": "integer"},
				"description": "可选:该资产已知的开放端口(来自 list_assets),用于离线端口姿态评分(蜜罐常同时开 22/3306/6379/1433/5900)",
			},
			"skip_authenticity": map[string]any{"type": "boolean", "description": "可选:跳过 whois/CT/Wayback 生态查询(离线环境或不想打外网时用)"},
		}),
		func(ctx context.Context, in json.RawMessage) (actool.Result, error) {
			var a struct {
				URL       string `json:"url"`
				Host      string `json:"host"`
				Port      int    `json:"port"`
				AssetID   int64  `json:"asset_id"`
				Deep      bool   `json:"deep"`
				OpenPorts []int  `json:"open_ports"`
				SkipAuth  bool   `json:"skip_authenticity"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return actool.Errorf(err.Error()), nil
			}
			target, port, https, err := honeypotTarget(a.URL, a.Host, a.Port)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}

			cfg := honeydetect.ProbeConfig{Timeout: 6 * time.Second}
			if a.Deep {
				cfg.Repeats, cfg.RandomPaths, cfg.Timeout = 5, 12, 8*time.Second
			}

			var signals []honeydetect.Signal
			view := honeydetect.ServiceView{Port: port}

			// HTTP 行为探测 + 静态视图(标题/正文/Server 头)
			if !strings.HasPrefix(target, "ssh://") {
				if sigs, err := honeydetect.ProbeHTTP(ctx, target, cfg); err == nil {
					signals = append(signals, sigs...)
				}
				if v, err := honeydetect.FetchView(ctx, target, cfg); err == nil {
					view.Title, view.Body, view.ServerHeader = v.Title, v.Body, v.ServerHeader
					view.Banner = firstNonEmptyStr(view.Banner, v.ServerHeader)
				}
				if https {
					if v, err := honeydetect.ProbeTLS(ctx, hostPort(a.Host, target, port), cfg); err == nil {
						view.CertSubject, view.CertIssuer = v.CertSubject, v.CertIssuer
					}
				}
			}

			// SSH 协议探测(端口 22 或显式 ssh://)
			if port == 22 || strings.HasPrefix(target, "ssh://") {
				addr := firstNonEmptyStr(a.Host, hostFromURL(target))
				if sigs, err := honeydetect.ProbeSSH(ctx, hostPort(addr, target, 22), cfg); err == nil {
					signals = append(signals, sigs...)
				}
			}

			// 离线端口姿态(不需要任何请求)
			if len(a.OpenPorts) > 0 {
				signals = append(signals, honeydetect.ScorePortPosture(a.OpenPorts)...)
			}

			staticScore, evidence := honeydetect.Evaluate(view)
			behavScore := honeydetect.ScoreSignals(signals)
			state := honeydetect.State(staticScore, behavScore)
			all := append(append([]string{}, evidence...), honeydetect.SignalNames(signals)...)

			// 业务真实性(正向确证):只对域名生效,IP 目标直接跳过。
			var authScore float64
			var authEv []string
			domain := honeydetect.DomainFromURL(target)
			if domain != "" && !a.SkipAuth {
				ain := honeydetect.CollectAuthenticity(ctx, domain, 8*time.Second)
				authScore, authEv = honeydetect.ScoreAuthenticity(ain)
			}

			// 落库(只升不降) + 写 fact(planner 每轮可见)
			if a.AssetID > 0 && t.as != nil {
				if staticScore > 0 || behavScore > 0 {
					_ = t.as.SetHoneypotScore(a.AssetID, maxFloat(staticScore, behavScore), all)
				}
				if state != "" {
					_ = t.as.SetHoneypotState(a.AssetID, state)
				}
				if authScore > 0 {
					_ = t.as.SetAuthenticityScore(a.AssetID, authScore)
				}
			}
			if state != "" && t.ts != nil && t.taskID > 0 {
				payload := map[string]any{
					"summary": fmt.Sprintf("蜜罐探测 #%d: %s(静态 %.2f / 行为 %.2f)", a.AssetID, stateCN(state), staticScore, behavScore),
					"detail": "静态签名: " + strings.Join(evidence, "; ") +
						"｜行为信号: " + strings.Join(honeydetect.SignalNames(signals), "; ") +
						"｜处置: " + honeypotAdvice(state),
					"confidence":          FactConfidenceObserved,
					"honeypot_state":      state,
					"honeypot_score":      maxFloat(staticScore, behavScore),
					"honeypot_signatures": all,
				}
				_, _ = t.ts.AddNode(db.KindFact, payload, 5, "confirmed", t.worker, []int64{a.AssetID})
			}

			// 真实性极低(域名新、无证书史、无快照)本身就说明"没有历史"，
			// 即使蜜罐信号为零也按 suspected 对待——这是"正向确证"的兜底。
			if authScore > 0 && authScore < 0.3 && state == "" {
				state = "suspected"
				if a.AssetID > 0 && t.as != nil {
					_ = t.as.SetHoneypotState(a.AssetID, state)
				}
			}
			hasSignal := staticScore > 0 || behavScore > 0
			return jsonResult(map[string]any{
				"target":                target,
				"static_score":          round2(staticScore),
				"behavioral_score":      round2(behavScore),
				"authenticity":          round2(authScore),
				"authenticity_evidence": authEv,
				"authenticity_advice":   honeydetect.AuthenticityVerdict(authScore, hasSignal),
				"state":                 state,
				"state_cn":              stateCN(state),
				"static_signatures":     evidence,
				"behavior_signals":      honeydetect.SignalNames(signals),
				"advice":                honeypotAdvice(state),
				"note":                  "state 为空不等于非蜜罐(高交互/加固蜜罐对自动化免疫):无信号时同样不投放高价值 exploit、控制噪声。",
			})
		})
}

// honeypotTarget 归一出入参:URL 优先,其次 host/port。
func honeypotTarget(rawURL, host string, port int) (target string, portOut int, https bool, err error) {
	if strings.TrimSpace(rawURL) == "" {
		if strings.TrimSpace(host) == "" {
			return "", 0, false, fmt.Errorf("url 与 host 至少给一个")
		}
		if port == 0 {
			port = 80
		}
		https = port == 443 || port == 8443
		scheme := "http"
		if https {
			scheme = "https"
		}
		return fmt.Sprintf("%s://%s:%d", scheme, host, port), port, https, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", 0, false, fmt.Errorf("url 解析失败: %w", err)
	}
	if u.Scheme == "" {
		u.Scheme = "http"
	}
	https = strings.EqualFold(u.Scheme, "https")
	portOut = port
	if portOut == 0 {
		if p := u.Port(); p != "" {
			portOut, _ = strconv.Atoi(p)
		} else if https {
			portOut = 443
		} else {
			portOut = 80
		}
	}
	return u.String(), portOut, https, nil
}

func hostFromURL(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Hostname()
	}
	return ""
}

func hostPort(host, raw string, port int) string {
	h := firstNonEmptyStr(host, hostFromURL(raw))
	if h == "" {
		return raw
	}
	return fmt.Sprintf("%s:%d", h, port)
}

func stateCN(state string) string {
	switch state {
	case "confirmed":
		return "确认蜜罐"
	case "suspected":
		return "疑似蜜罐"
	}
	return "无信号"
}

func honeypotAdvice(state string) string {
	switch state {
	case "confirmed":
		return "停止在该方向派意图:不投递工具/载荷、不爆破、不利用;反制型(MySQL/客户端诱导)连客户端连接都不发起;已有意图以最低交互收尾"
	case "suspected":
		return "降级为被动只读观察:不投递、不爆破、不利用,但不要封锁方向(单信号可能误报)"
	}
	return "无信号不等于非蜜罐:照常推进但不投放高价值 exploit、控制请求噪声"
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }
