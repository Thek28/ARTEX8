package agent

// 压缩输入的预算控制（根治"压缩请求本身超限"）。
//
// 事故：2026-12-11，163 上某任务历史涨到 100 万 token，compress 把整块成员
// 拼成一条 user message 发出去，模型回 400 "Input tokens exceed the model
// context limit"，压缩永远失败 → 历史永不收敛 → 任务卡死。
//
// 这里的策略是三层，任一层生效都不会再发出超限请求：
//   1) 单块成员数上限：块太大就切子块，分别压缩后再合并；
//   2) 输入预算：按估算 token 判断，超预算就先切块（而不是发出去等 400）；
//   3) 真遇到 400 上下文错误：把块再对半切一次重试（尺寸退避，不是时间退避）。

import (
	"context"
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/llm"

	"github.com/Autumn-27/artex/db"
)

const (
	// 单次压缩最多合并的成员数：经验值，120 个节点的摘要约 20–40k tokens。
	compactionChunkMembers = 120
	// 单次压缩请求的输入 token 预算（保守：多数模型 128k，留足输出与系统提示空间）。
	compactionBudgetTokens = 90_000
	// 合并分段摘要时，最多再拆几层，防止无限递归。
	compactionMaxDepth = 3
)

// estTokens 粗略估算 token 数：CJK 约 1 字 1 token，ASCII 约 4 字节 1 token。
// 取偏大的估计，宁可多切一刀，也不要发出去换 400。
func estTokens(s string) int {
	var cjk, other int
	for _, r := range s {
		if r >= 0x2E80 { // CJK 及全角符号
			cjk++
		} else {
			other++
		}
	}
	return cjk + other/3 + 1
}

// chunkInt64 把切片按 n 分组。
func chunkInt64(xs []int64, n int) [][]int64 {
	if n <= 0 {
		n = compactionChunkMembers
	}
	var out [][]int64
	for i := 0; i < len(xs); i += n {
		end := i + n
		if end > len(xs) {
			end = len(xs)
		}
		out = append(out, xs[i:end])
	}
	return out
}

// compressBounded 是 compress 的预算版实现：超预算就切片压缩再合并。
func (c *Compactor) compressBounded(ctx context.Context, g *coldGraph, b block,
	nodeByID map[int64]*db.Node) (string, error) {
	return c.compressBlockDepth(ctx, g, b, nodeByID, 0)
}

func (c *Compactor) compressBlockDepth(ctx context.Context, g *coldGraph, b block,
	nodeByID map[int64]*db.Node, depth int) (string, error) {

	input := buildCompressionInput(g, b, nodeByID)
	if estTokens(input) <= compactionBudgetTokens || len(b.Members) <= 1 {
		body, err := c.callCompress(ctx, input)
		if err == nil {
			return body, nil
		}
		// 尺寸退避：模型说超限，就把块对半切了重试一次（同一次调用内，不等冷却）
		if depth < compactionMaxDepth && llm.IsContextOverflow(err) && len(b.Members) > 4 {
			half := len(b.Members) / 2
			return c.compressTwoHalves(ctx, g, b, nodeByID, half, depth)
		}
		return "", err
	}

	// 超预算：按成员数切块，逐块压缩，再把分段摘要合并
	return c.compressTwoHalves(ctx, g, b, nodeByID, compactionChunkMembers, depth)
}

// compressTwoHalves 把块按 chunk 大小切分，压缩每一段，再合并。
func (c *Compactor) compressTwoHalves(ctx context.Context, g *coldGraph, b block,
	nodeByID map[int64]*db.Node, chunk int, depth int) (string, error) {

	var parts []string
	for _, members := range chunkInt64(b.Members, chunk) {
		sub := block{Members: members, Anchors: b.Anchors}
		body, err := c.compressBlockDepth(ctx, g, sub, nodeByID, depth+1)
		if err != nil {
			return "", err
		}
		parts = append(parts, body)
	}
	merged := strings.Join(parts, "\n\n")

	// 分段摘要本身也可能超预算（节点极多时），再做一次合并压缩
	if estTokens(merged) > compactionBudgetTokens && depth < compactionMaxDepth {
		mergedInput := "下面是同一批节点的分段摘要，请合并成一段不丢关键事实的摘要：\n\n" + merged
		if estTokens(mergedInput) > compactionBudgetTokens*2 {
			// 极端情况：连摘要都合并不了，退化为截断并标注（宁可丢细节也不能卡死）
			return merged[:len(merged)/2] + "\n…（摘要过长已截断，剩余内容见成员节点）", nil
		}
		if body, err := c.callCompress(ctx, mergedInput); err == nil {
			return body, nil
		}
	}
	return merged, nil
}

// callCompress 是真正发请求那一层：本地先做一次预算闸，超了直接返回
// ErrContextOverflow（结构化错误），不发出去换 400。
func (c *Compactor) callCompress(ctx context.Context, input string) (string, error) {
	if estTokens(input) > compactionBudgetTokens {
		return "", fmt.Errorf("compress input too large (%d tokens > %d): %w",
			estTokens(input), compactionBudgetTokens, llm.ErrContextOverflowLocal)
	}
	req := llm.CompletionRequest{
		System:    []string{compressionSystemPrompt},
		Messages:  []llm.Message{llm.UserText(input)},
		MaxTokens: 1500,
		Thinking:  "disabled",
	}
	msg, _, _, err := c.prov.Complete(ctx, req)
	if err != nil {
		return "", err
	}
	body := strings.TrimSpace(msg.Text())
	if body == "" {
		return "", fmt.Errorf("empty body from model")
	}
	return body, nil
}

// 保证 db 包被引用（nodeByID 的元素类型来自 db.Node）。
var _ = (*db.Node)(nil)
