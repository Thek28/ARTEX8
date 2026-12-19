package server

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/llmrec"
)

// surfaceClassifierLane 是自动归类调用的用量标签（与 judge 分开统计）。
const surfaceClassifierLane = "classifier"

const surfaceSystemPrompt = `你是漏洞分类器。把每个漏洞类型字符串归到以下 key 之一：
auth=认证面, authz=授权面(越权), injection=注入面, file=文件面, request=请求面,
cache=缓存与CDN, logic=业务逻辑, api=接口与文档面, client=前端与客户端面,
infra=服务与基础设施面, other=无法归类。
只输出一个 JSON 对象：键必须是输入里的原字符串，值是 key；不要输出解释，不要代码块。`

var surfaceNoLLMOnce sync.Once

// startSurfaceClassifier 启动后台自动归类：启动 5 秒后跑一次，之后每 10 分钟一次。
// 只处理「关键词规则判不出来 + 没有人工/模型覆盖」的 vulnclass；有覆盖的不会重复问。
func (s *Server) startSurfaceClassifier(ctx context.Context) {
	go func() {
		select {
		case <-time.After(5 * time.Second):
		case <-ctx.Done():
			return
		}
		s.classifyUnknownSurfaces(ctx)
		t := time.NewTicker(10 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.classifyUnknownSurfaces(ctx)
			}
		}
	}()
}

func (s *Server) classifyUnknownSurfaces(ctx context.Context) {
	if s.m == nil || s.m.pg == nil {
		return
	}
	classes, err := s.m.pg.FindingVulnClassList()
	if err != nil {
		log.Printf("[surface] 读取漏洞类型失败: %v", err)
		return
	}
	overrides, _ := s.m.pg.SurfaceOverrides()
	var unknown []string
	for _, vc := range classes {
		if _, ok := overrides[vc]; ok {
			continue
		}
		if db.SurfaceKey(vc) == "other" {
			unknown = append(unknown, vc)
		}
	}
	if len(unknown) == 0 {
		return
	}

	profile, err := s.m.pg.ActiveProfile()
	if err != nil || profile == nil {
		surfaceNoLLMOnce.Do(func() {
			log.Printf("[surface] 未配置 LLM，跳过自动归类（%d 个未知类型保持未分类）", len(unknown))
		})
		return
	}
	prov, _, ok := s.providerForProfile(profile.ID)
	if !ok {
		surfaceNoLLMOnce.Do(func() { log.Printf("[surface] LLM profile %d 不可用，跳过自动归类", profile.ID) })
		return
	}

	user, _ := json.Marshal(unknown)
	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cctx = llmrec.WithWorker(cctx, surfaceClassifierLane)
	text, err := streamCollectText(cctx, prov, surfaceSystemPrompt, string(user))
	if err != nil {
		log.Printf("[surface] 自动归类调用失败: %v", err)
		return
	}
	mapping := parseSurfaceMapping(text, unknown)
	if len(mapping) == 0 {
		log.Printf("[surface] 自动归类返回无法解析（%d 个未知类型）: %q", len(unknown), excerptStr(text, 200))
		return
	}
	if err := s.m.pg.UpsertSurfaceOverrides(mapping); err != nil {
		log.Printf("[surface] 自动归类落库失败: %v", err)
		return
	}
	log.Printf("[surface] 自动归类完成：%d/%d 个未知漏洞类型（%s）", len(mapping), len(unknown), strings.Join(unknown, ", "))
}

// parseSurfaceMapping 容忍代码块/前后噪声，提取 JSON 对象并只保留合法 key 与输入里存在的类型。
func parseSurfaceMapping(text string, allowed []string) map[string]string {
	t := strings.TrimSpace(text)
	if i := strings.Index(t, "{"); i >= 0 {
		if j := strings.LastIndex(t, "}"); j > i {
			t = t[i : j+1]
		}
	}
	var raw map[string]string
	if err := json.Unmarshal([]byte(t), &raw); err != nil {
		return nil
	}
	allow := map[string]bool{}
	for _, vc := range allowed {
		allow[vc] = true
	}
	out := map[string]string{}
	for k, v := range raw {
		if !allow[k] {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(v))
		switch key {
		case "auth", "authz", "injection", "file", "request", "cache", "logic", "api", "client", "infra", "other":
			out[k] = key
		}
	}
	return out
}

func excerptStr(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
