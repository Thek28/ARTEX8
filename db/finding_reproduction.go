package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Reproduction 是 report_finding 产出的结构化复现配方。
//
// 为什么要有它：原来只有一段 evidence 长文本，客户拿到报告得自己从文字里猜
// 复现顺序。结构化之后每一步能挂自己的请求/响应，前端可以逐步展开。
type Reproduction struct {
	EntryPoint    string      `json:"entry_point,omitempty"`   // 入口 URL / 接口
	Prerequisites []string    `json:"prerequisites,omitempty"` // 前置条件（账号、环境）
	Steps         []ReproStep `json:"steps,omitempty"`         // 步骤序列
	Provenance    string      `json:"provenance,omitempty"`    // 证据来源说明
}

// ReproStep 是一步复现动作。
type ReproStep struct {
	Request    string   `json:"request"`               // 原始 HTTP 请求
	Response   string   `json:"response,omitempty"`    // 关键响应片段
	Expected   string   `json:"expected,omitempty"`    // 预期现象
	Proves     string   `json:"proves,omitempty"`      // 这一步证明了什么
	TrafficIDs []string `json:"traffic_ids,omitempty"` // 该步骤绑定的流量快照 id
}

// MaxReproSteps 限制步骤数，避免模型输出失控。
const MaxReproSteps = 50

// NormalizeReproduction 清洗并校验结构化复现，返回可落库的 JSON。
// 传 nil / 空对象返回 nil, nil（表示未提供）。
func NormalizeReproduction(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var rep Reproduction
	if err := json.Unmarshal(raw, &rep); err != nil {
		return nil, fmt.Errorf("reproduction 不是合法 JSON: %w", err)
	}
	rep.EntryPoint = strings.TrimSpace(rep.EntryPoint)
	rep.Provenance = strings.TrimSpace(rep.Provenance)

	// 前置条件去空行
	pre := rep.Prerequisites[:0]
	for _, p := range rep.Prerequisites {
		if s := strings.TrimSpace(p); s != "" {
			pre = append(pre, s)
		}
	}
	rep.Prerequisites = pre

	// 步骤：至少一步，且每步要有 request
	if len(rep.Steps) == 0 {
		return nil, nil // 空复现等价于未提供
	}
	if len(rep.Steps) > MaxReproSteps {
		return nil, errors.New("复现步骤过多（上限 " + fmt.Sprint(MaxReproSteps) + "）")
	}
	steps := make([]ReproStep, 0, len(rep.Steps))
	for i, st := range rep.Steps {
		st.Request = strings.TrimSpace(st.Request)
		if st.Request == "" {
			return nil, fmt.Errorf("第 %d 步缺少 request", i+1)
		}
		st.Response = strings.TrimSpace(st.Response)
		st.Expected = strings.TrimSpace(st.Expected)
		st.Proves = strings.TrimSpace(st.Proves)
		ids := st.TrafficIDs[:0]
		for _, id := range st.TrafficIDs {
			if s := strings.TrimSpace(id); s != "" {
				ids = append(ids, s)
			}
		}
		st.TrafficIDs = ids
		steps = append(steps, st)
	}
	rep.Steps = steps

	out, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// reproArg 把变参摊平成 SQL 参数：没传 → nil（落 NULL），传了 → 字符串。
func reproArg(reproduction []json.RawMessage) any {
	if len(reproduction) == 0 || len(reproduction[0]) == 0 || string(reproduction[0]) == "null" {
		return nil
	}
	return string(reproduction[0])
}

// reproArg2 同 reproArg，但入参不是变参（RecordFindingInput 用的是单字段）。
func reproArg2(raw json.RawMessage) any {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return string(raw)
}
