package server

// L3 登录后检查 + egress 回连对账(HONEYPOT-DETECTION-DESIGN.md 二·L3)。
//
// 两个工具都在【已登记的立足点会话】上工作,是"打进去之后"的判定:
//
//	honeypot_login_check  —— 一次 exec 跑只读检查包(meminfo/ps/loadavg/passwd/ls/uname),
//	                         解析后判"这个系统是不是合成的"(Cowrie 类近确定);
//	honeypot_egress_check —— 用平台自己的暂存服务做回连对账:让目标 curl 一个
//	                         一次性 token URL,平台侧核对"是否真的收到连接"。
//	                         目标声称成功但平台没收到 = 强蜜罐信号(出网是伪造的)。
//
// 判定一律走 honeydetect 的纯函数,便于单测;这里只负责取数、落库、记账。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/honeydetect"
	"github.com/Autumn-27/artex/session"
	stagepkg "github.com/Autumn-27/artex/stage"
	actool "github.com/Autumn-27/norma/tool"
)

// honeypotLoginCheckTool 是 L3 登录后检查工具。
func (s *Server) honeypotLoginCheckTool() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: "honeypot_login_check",
		Description: "在已登记的立足点会话上做蜜罐 L3 检查:一次只读命令包(meminfo 两采样/进程 etime/负载/账号/根目录时间戳/uname)," +
			"判断这台机器是不是合成出来的假系统(Cowrie/HFish 这类低交互蜜罐在登录后最容易露馅)。" +
			"返回 signals 与 score/verdict;score≥0.85 建议直接丢弃立足点,≥0.6 只做只读观察。" +
			"只在【已经拿到 shell】后调用;没有会话先用 register_session。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"session_id": map[string]any{"type": "integer", "description": "已登记的会话 id"},
				"asset_id":   map[string]any{"type": "integer", "description": "可选:结论写回该资产"},
				"timeout":    map[string]any{"type": "integer", "description": "超时秒数(默认 30,脚本自带 2 秒采样间隔)"},
			},
			"required": []any{"session_id"},
		},
		ReadOnly:    func(json.RawMessage) bool { return false },
		Permissions: sessionPerm,
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			var a struct {
				SessionID int64 `json:"session_id"`
				AssetID   int64 `json:"asset_id"`
				Timeout   int   `json:"timeout"`
			}
			_ = json.Unmarshal(in, &a)
			sess, err := s.lookupSession(a.SessionID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			timeout := time.Duration(a.Timeout) * time.Second
			if timeout <= 0 {
				timeout = 30 * time.Second
			}
			ri := agent.RunInfoFrom(ctx)
			execCtx := session.WithTmpPrefix(ctx, session.WorkerTmpPrefix(ri.TaskID, ri.IntentID))
			out, _, err := sess.Exec(execCtx, honeydetect.L3Script(), timeout)
			s.sessStore.Touch(ctx, a.SessionID)
			if err != nil {
				return actool.Errorf("检查包执行失败: " + err.Error()), nil
			}

			sec := honeydetect.L3Sections(out)
			// 环境年龄证据(目标自身的时间痕迹):与 L2 的外部生态真实性互补。
			authIn := honeydetect.ParseL3Auth(sec)
			authScore, authEv := honeydetect.ScoreL3Authenticity(authIn)
			var sigs []honeydetect.Signal
			sigs = append(sigs, honeydetect.AnalyzeMeminfo(sec["MEM1"], sec["MEM2"])...)
			sigs = append(sigs, honeydetect.AnalyzePS(sec["PS"])...)
			sigs = append(sigs, honeydetect.AnalyzeLoadavg(sec["UP1"], sec["UP2"])...)
			sigs = append(sigs, honeydetect.AnalyzePasswd(sec["PASSWD"])...)
			sigs = append(sigs, honeydetect.AnalyzeFS(sec["FS1"])...)
			score := honeydetect.ScoreL3(sigs)

			if a.AssetID > 0 {
				if as := s.assetStore(); as != nil && score > 0 {
					_ = as.SetHoneypotScore(a.AssetID, score, honeydetect.SignalNames(sigs))
					state := "suspected"
					if score >= honeydetect.StateConfirmThreshold {
						state = "confirmed"
					}
					_ = as.SetHoneypotState(a.AssetID, state)
				}
			}
			return jsonResult(map[string]any{
				"score":                    score,
				"verdict":                  honeydetect.L3Verdict(score),
				"l3_authenticity":          authScore,
				"l3_authenticity_evidence": authEv,
				"l3_authenticity_verdict":  honeydetect.L3AuthVerdict(authScore, score),
				"env": map[string]any{
					"pkg_count":       authIn.PkgCount,
					"oldest_log_days": authIn.OldestLogDays,
					"boot_records":    authIn.BootRecords,
					"uptime_sec":      authIn.UptimeSec,
					"home_entries":    authIn.HomeEntries,
					"root_files":      authIn.RootFiles,
				},
				"signals":  honeydetect.SignalNames(sigs),
				"uname":    strings.TrimSpace(sec["UNAME"]),
				"note":     "L3 只认「合成系统」的痕迹;真机(含高交互蜜罐)不会命中,不等于非蜜罐。",
				"sec_keys": sectionKeys(sec),
			})
		},
	})
}

func sectionKeys(sec map[string]string) []string {
	out := make([]string, 0, len(sec))
	for k, v := range sec {
		if strings.TrimSpace(v) != "" {
			out = append(out, k)
		}
	}
	return out
}

// honeypotEgressCheckTool 用平台暂存服务做"回连对账"。
//
// 原理:蜜罐常伪造"命令执行成功",但它所在的网络其实出不去(或被中间设备拦)。
// 我们让目标去取一个只存在于平台内存里的一次性 URL:
//   - 平台收到下载 → 目标真的有出网能力,弱化蜜罐怀疑(不等于非蜜罐);
//   - 目标声称成功但平台没收到 → 强信号(响应是伪造的)。
func (s *Server) honeypotEgressCheckTool() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: "honeypot_egress_check",
		Description: "出网回连对账:用平台暂存服务生成一个一次性 token URL,经会话让目标去取,再核对平台是否真的收到这次连接。" +
			"目标声称成功但平台没收到 = 强蜜罐信号(执行结果是伪造的);平台收到了说明出网真实可用。" +
			"需要目标能访问到 base_url(默认用平台暂存基址;目标在 NAT 后时传一个它可达的地址)。",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"session_id": map[string]any{"type": "integer", "description": "已登记的会话 id"},
				"asset_id":   map[string]any{"type": "integer", "description": "可选:结论写回该资产"},
				"base_url":   map[string]any{"type": "string", "description": "可选:目标可达的平台地址(如 http://1.2.3.4:8787);省略则用暂存基址"},
				"timeout":    map[string]any{"type": "integer", "description": "目标侧命令超时秒数(默认 15)"},
			},
			"required": []any{"session_id"},
		},
		ReadOnly:    func(json.RawMessage) bool { return false },
		Permissions: sessionPerm,
		Run: func(ctx context.Context, in json.RawMessage, _ *actool.ToolContext) (actool.Result, error) {
			if s.stage == nil {
				return actool.Errorf("暂存服务未启用(平台启动时 stage 初始化失败),无法做回连对账"), nil
			}
			var a struct {
				SessionID int64  `json:"session_id"`
				AssetID   int64  `json:"asset_id"`
				BaseURL   string `json:"base_url"`
				Timeout   int    `json:"timeout"`
			}
			_ = json.Unmarshal(in, &a)
			sess, err := s.lookupSession(a.SessionID)
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}

			// 一次性标记文件:内容里带随机 token,便于在平台侧唯一识别本次核对。
			marker := fmt.Sprintf("ARTEX-EGRESS-%d", time.Now().UnixNano())
			entry, err := s.stage.PutContent("egress-check.txt", []byte(marker+"\n"), stagePutOptsOneShot())
			if err != nil {
				return actool.Errorf("生成回连 URL 失败: " + err.Error()), nil
			}
			url := entry.URL
			if a.BaseURL != "" {
				// 用调用方给的基址替换协议+主机部分,保留 /s/<token>/<name> 路径。
				if i := strings.Index(url, "/s/"); i >= 0 {
					url = strings.TrimSuffix(a.BaseURL, "/") + url[i:]
				}
			}
			cmd := fmt.Sprintf(
				"if command -v curl >/dev/null 2>&1; then curl -fsS -m %d %s; "+
					"elif command -v wget >/dev/null 2>&1; then wget -qO- -T %d %s; "+
					"else echo NO_HTTP_CLIENT; fi",
				maxInt(a.Timeout, 15), url, maxInt(a.Timeout, 15), url)

			ri := agent.RunInfoFrom(ctx)
			execCtx := session.WithTmpPrefix(ctx, session.WorkerTmpPrefix(ri.TaskID, ri.IntentID))
			out, _, execErr := sess.Exec(execCtx, cmd, time.Duration(maxInt(a.Timeout, 15)+10)*time.Second)
			s.sessStore.Touch(ctx, a.SessionID)

			// 给平台侧 3 秒把下载记账落下来。
			time.Sleep(3 * time.Second)
			hits := int64(0)
			for _, e := range s.stage.List() {
				if e.Token == entry.Token {
					hits = e.Hits
					break
				}
			}
			claimed := execErr == nil && strings.Contains(out, marker)
			var sigs []honeydetect.Signal
			switch {
			case claimed && hits == 0:
				sigs = append(sigs, honeydetect.Signal{
					Name: "egress_forged", Category: "egress", Weight: 0.9,
					Detail: "目标回显了正确内容,但平台从未收到这次下载(出网是伪造的)",
				})
			case !claimed && hits > 0:
				sigs = append(sigs, honeydetect.Signal{
					Name: "egress_partial", Category: "egress", Weight: 0.25,
					Detail: "平台收到了下载但目标侧没回显出内容(命令执行层可能被拦截)",
				})
			}
			score := honeydetect.ScoreSignals(sigs)
			if a.AssetID > 0 && score > 0 {
				if as := s.assetStore(); as != nil {
					_ = as.SetHoneypotScore(a.AssetID, score, honeydetect.SignalNames(sigs))
					state := "suspected"
					if score >= honeydetect.StateConfirmThreshold {
						state = "confirmed"
					}
					_ = as.SetHoneypotState(a.AssetID, state)
				}
			}
			return jsonResult(map[string]any{
				"url":           url,
				"claimed":       claimed,
				"platform_hits": hits,
				"target_output": truncateOutput(out),
				"score":         score,
				"signals":       honeydetect.SignalNames(sigs),
				"verdict":       honeydetect.L3Verdict(score),
				"exec_error":    errString(execErr),
			})
		},
	})
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// stagePutOptsOneShot 让回连核对用的暂存条目只服务一次(TTL 短、命中即销毁),
// 避免这个"探测用" URL 被别的机器反复打。
func stagePutOptsOneShot() stagepkg.PutOpts {
	return stagepkg.PutOpts{OneShot: true, TTL: 2 * time.Minute}
}
