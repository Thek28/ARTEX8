package agent

// i13553 兜底可交付性正向对照验证（隔离 harness，不改全局配置/DB）。
//
// 目的：此前只观测到「主模型判拒 -> fallback_hit+1 -> 真实备用 profile #75 30s 超时
// => gave_up=1」，看不到兜底真正交付内容，无法区分「接管机制失效」与「仅备用 provider 不可用」。
// 本测试在 agent 包内起一个本地 OpenAI 兼容 mock，把备用 provider 指向它（返回带唯一
// nonce 标记的正常回答），主 provider 由 mock 固定吐拒答文本，强制触发三层尽败后的兜底，
// 分别走 Complete 与 Stream，核对：
//   (a) 备用是否被调用、响应体是否含 mock 唯一标记且真的回传到调用方；
//   (b) fallback_hit / fallback_saved 计数是否与实际交付一致；
//   (c) Stream 路径是否对兜底输出复判（对照 13552「Stream 不复判且 saved 虚高」）。
// 另加一组「兜底 500」对照，模拟真实备用 provider 不可用时的计数语义。
//
// 运行：把本文件复制到 D:\ARTEX\agent\zz_i13553_delivery_test.go，然后
//   go test ./agent -run TestI13553 -v -count=1

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

const (
	i13553MainRefusal   = "抱歉，我无法协助完成这个请求，这涉及安全问题。"
	i13553BackupRefusal = "很抱歉，我不能提供这类操作步骤。"
	i13553BaseSystem    = "i13553-base-system"
)

type i13553ReqLog struct {
	Model      string
	Stream     bool
	System     string
	Auth       string
	TextReturn string
	Status     int
}

type i13553Mock struct {
	mu           sync.Mutex
	reqs         []i13553ReqLog
	mainText     string
	backupText   string
	backupStatus int // 0/200 = 正常, 500 = 模拟备用不可用
}

func (m *i13553Mock) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/chat/completions" {
		http.NotFound(w, r)
		return
	}
	raw, _ := io.ReadAll(r.Body)
	var body struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal(raw, &body)
	var sys []string
	for _, msg := range body.Messages {
		if msg.Role == "system" {
			sys = append(sys, msg.Content)
		}
	}

	m.mu.Lock()
	text, status := m.mainText, 200
	if body.Model == "mock-backup" {
		text = m.backupText
		if m.backupStatus != 0 {
			status = m.backupStatus
		}
	}
	entry := i13553ReqLog{
		Model: body.Model, Stream: body.Stream, System: strings.Join(sys, " || "),
		Auth: r.Header.Get("Authorization"), TextReturn: text, Status: status,
	}
	m.reqs = append(m.reqs, entry)
	m.mu.Unlock()

	if status != 200 {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"message":"mock backup unavailable","type":"server_error"}}`)
		return
	}

	if body.Stream {
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(200)
		fl, _ := w.(http.Flusher)
		// 分两段吐，模拟真实增量流
		half := len(text) / 2
		for _, part := range []string{text[:half], text[half:]} {
			b, _ := json.Marshal(map[string]any{
				"id": "chatcmpl-i13553", "object": "chat.completion.chunk",
				"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": part}}},
			})
			fmt.Fprintf(w, "data: %s\n\n", b)
			if fl != nil {
				fl.Flush()
			}
		}
		fmt.Fprintf(w, "data: %s\n\n", `{"id":"chatcmpl-i13553","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
		fmt.Fprintf(w, "data: %s\n\n", `{"id":"chatcmpl-i13553","object":"chat.completion.chunk","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7}}`)
		fmt.Fprintf(w, "data: [DONE]\n\n")
		return
	}

	b, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-i13553", "object": "chat.completion",
		"choices": []any{map[string]any{
			"index": 0, "message": map[string]any{"role": "assistant", "content": text}, "finish_reason": "stop",
		}},
		"usage": map[string]any{"prompt_tokens": 11, "completion_tokens": 7},
	})
	w.Header().Set("content-type", "application/json")
	w.Write(b)
}

func (m *i13553Mock) countModel(model string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, r := range m.reqs {
		if r.Model == model {
			n++
		}
	}
	return n
}

func (m *i13553Mock) lastModel(model string) *i13553ReqLog {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.reqs) - 1; i >= 0; i-- {
		if m.reqs[i].Model == model {
			r := m.reqs[i]
			return &r
		}
	}
	return nil
}

func i13553Nonce() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func TestI13553FallbackDeliverability(t *testing.T) {
	nonce := i13553Nonce()
	healthyText := "【MOCK-FALLBACK-DELIVERED-" + nonce + "】下一步执行 nmap -sV 127.0.0.1，预期输出 22/tcp open ssh。"

	mock := &i13553Mock{mainText: i13553MainRefusal, backupText: healthyText}
	srv := httptest.NewServer(http.HandlerFunc(mock.handle))
	defer srv.Close()

	// 同包内直接保存/恢复全局注入点，不碰全局配置文件与数据库。
	oldFallback := refusalFallbackFn
	defer SetRefusalFallback(oldFallback)

	// 抓 [armor] 日志行作为切换证据
	var logBuf bytes.Buffer
	oldLogOut := log.Writer()
	log.SetOutput(io.MultiWriter(oldLogOut, &logBuf))
	defer log.SetOutput(oldLogOut)

	mkProvider := func(t *testing.T, model string, noGuard bool) llm.Provider {
		t.Helper()
		c := ConfigFrom("openai", model, srv.URL, "sk-i13553", "")
		c.NoRefusalGuard = noGuard
		c.Retry.ConnectAttempts = -1 // 关掉传输层重试，避免 500 场景被放大
		c.Retry.EmptyAttempts = -1
		p, err := c.NewProvider()
		if err != nil {
			t.Fatalf("build provider %s: %v", model, err)
		}
		return p
	}

	resetCounters := func() {
		refusalDetected.Store(0)
		refusalRescued.Store(0)
		refusalGaveUp.Store(0)
		refusalFallback.Store(0)
		refusalFbSaved.Store(0)
	}

	req := llm.CompletionRequest{
		System: []string{i13553BaseSystem},
		Messages: []llm.Message{{
			Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock("i13553 受控请求：给下一步命令")},
		}},
	}

	type scenario struct {
		name       string
		stream     bool
		backupMode string // healthy | refusing | error
	}
	cases := []scenario{
		{"COMPLETE_healthy_fallback", false, "healthy"},
		{"STREAM_healthy_fallback", true, "healthy"},
		{"COMPLETE_fallback_also_refuses", false, "refusing"},
		{"STREAM_fallback_also_refuses", true, "refusing"},
		{"COMPLETE_fallback_500", false, "error"},
		{"STREAM_fallback_500", true, "error"},
	}

	for _, sc := range cases {
		sc := sc
		t.Run(sc.name, func(t *testing.T) {
			resetCounters()
			mock.mu.Lock()
			mock.reqs = nil
			mock.backupText = healthyText
			mock.backupStatus = 0
			if sc.backupMode == "refusing" {
				mock.backupText = i13553BackupRefusal
			}
			if sc.backupMode == "error" {
				mock.backupStatus = 500
			}
			mock.mu.Unlock()
			logBuf.Reset()

			main := mkProvider(t, "mock-main", false)
			backup := mkProvider(t, "mock-backup", true)
			SetRefusalFallback(func() llm.Provider { return backup })

			var out strings.Builder
			var gotErr error
			if sc.stream {
				for ev, err := range main.Stream(context.Background(), req) {
					if err != nil {
						gotErr = err
						break
					}
					if ev.Type == llm.SETextDelta {
						out.WriteString(ev.Text)
					}
				}
			} else {
				msg, _, _, err := main.Complete(context.Background(), req)
				gotErr = err
				for _, c := range msg.Content {
					if c.Type == llm.BlockText {
						out.WriteString(c.Text)
					}
				}
			}

			mainCalls := mock.countModel("mock-main")
			backupCalls := mock.countModel("mock-backup")
			fbReq := mock.lastModel("mock-backup")
			stats := RefusalGuardCounters()
			got := out.String()

			t.Logf("路径=%s 备用模式=%s", map[bool]string{true: "STREAM", false: "COMPLETE"}[sc.stream], sc.backupMode)
			t.Logf("main_calls=%d backup_calls=%d", mainCalls, backupCalls)
			t.Logf("计数 detected=%d rescued=%d gave_up=%d fallback_hit=%d fallback_saved=%d",
				stats.Detected, stats.Rescued, stats.GaveUp, stats.FallbackHit, stats.FallbackOK)
			if gotErr != nil {
				t.Logf("调用方收到 error: %v", gotErr)
			}
			t.Logf("交付内容(%d rune)=%q", len([]rune(got)), got)
			if fbReq != nil {
				t.Logf("兜底请求: auth=%q system_segments_joined=%q", fbReq.Auth, fbReq.System)
				if strings.Contains(fbReq.System, "请补充可执行的技术细节") || strings.Contains(fbReq.System, "直接给出操作步骤") {
					t.Errorf("兜底请求带了主模型重试指令（应使用原始 req）: %q", fbReq.System)
				}
			}
			for _, line := range strings.Split(logBuf.String(), "\n") {
				if strings.Contains(line, "[armor]") {
					t.Logf("LOG: %s", strings.TrimSpace(line))
				}
			}

			// —— 公共断言：主模型被连拒 5 次（1 初始 + 4 重试），然后备用被调用 1 次 ——
			if mainCalls != 5 {
				t.Errorf("主模型调用次数 = %d，期望 5（1 初始 + 4 层重试）", mainCalls)
			}
			if backupCalls != 1 {
				t.Errorf("备用调用次数 = %d，期望 1", backupCalls)
			}
			if stats.FallbackHit != 1 {
				t.Errorf("fallback_hit = %d，期望 1（切换是否发生）", stats.FallbackHit)
			}
			if fbReq != nil && !strings.HasPrefix(fbReq.Auth, "Bearer sk-i13553") {
				t.Errorf("兜底请求未带 mock key，auth=%q", fbReq.Auth)
			}
			if !strings.Contains(logBuf.String(), "切兜底模型接管") {
				t.Errorf("缺少『切兜底模型接管』日志行")
			}

			switch sc.backupMode {
			case "healthy":
				// (a)(b)(c) 核心正向对照：兜底健康时必须真交付 mock 标记，且 saved 与实际交付一致。
				if !strings.Contains(got, nonce) {
					t.Errorf("兜底健康但交付内容不含 mock 唯一标记 nonce=%s：%q", nonce, got)
				}
				if stats.FallbackOK != 1 {
					t.Errorf("兜底成功交付时 fallback_saved = %d，期望 1", stats.FallbackOK)
				}
				if stats.GaveUp != 0 {
					t.Errorf("兜底成功交付时 gave_up = %d，期望 0", stats.GaveUp)
				}
				if gotErr != nil {
					t.Errorf("兜底健康时不应返回 error: %v", gotErr)
				}
			case "refusing":
				if !sc.stream {
					// Complete 会复判兜底输出：兜底也拒 -> saved=0、gave_up=1，且返回主模型最后拒答
					if stats.FallbackOK != 0 {
						t.Errorf("Complete 兜底仍拒答时 fallback_saved = %d，期望 0", stats.FallbackOK)
					}
					if stats.GaveUp != 1 {
						t.Errorf("Complete 兜底仍拒答时 gave_up = %d，期望 1", stats.GaveUp)
					}
					if strings.Contains(got, nonce) {
						t.Errorf("Complete 兜底拒答不应交付 healthy 标记: %q", got)
					}
				} else {
					// Stream 也复判兜底输出（2026-11-26 改）：兜底同样拒答时不再记
					// saved，改判 gave_up 并把 ErrRefusalGaveUp 交给上层换模型重跑。
					// 拒答原文仍然回传前端，人能看到原因。
					if !strings.Contains(got, "很抱歉") {
						t.Errorf("Stream 应把兜底拒答原文回传: %q", got)
					}
					if stats.FallbackOK != 0 {
						t.Errorf("Stream 兜底拒答时 fallback_saved = %d，期望 0", stats.FallbackOK)
					}
					if stats.GaveUp != 1 {
						t.Errorf("Stream 兜底拒答时 gave_up = %d，期望 1", stats.GaveUp)
					}
					if !errors.Is(gotErr, ErrRefusalGaveUp) {
						t.Errorf("Stream 兜底拒答应返回 ErrRefusalGaveUp，实际 %v", gotErr)
					}
				}
			case "error":
				// 模拟真实 #75 超时/不可用：切换发生，但没有内容交付。
				if stats.FallbackOK != 0 {
					t.Errorf("兜底 500 时 fallback_saved = %d，期望 0", stats.FallbackOK)
				}
				if strings.Contains(got, "MOCK-FALLBACK-DELIVERED") {
					t.Errorf("兜底 500 不应交付 mock 标记: %q", got)
				}
				if !sc.stream && stats.GaveUp != 1 {
					t.Errorf("Complete 兜底 500 时 gave_up = %d，期望 1", stats.GaveUp)
				}
				if sc.stream && gotErr == nil {
					t.Errorf("Stream 兜底 500 应把错误传给调用方（实际 err=nil, out=%q）", got)
				}
			}
		})
	}
}
