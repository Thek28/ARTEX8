package intercept

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"
)

// SettingAutoAllow is the settings 键 for the one-click auto-allow switch
// (「一键放行」). Value is JSON: {"enabled":bool,"expires_at":unix}. A single
// key keeps the state atomic — two keys could disagree on partial writes.
const SettingAutoAllow = "guard_auto_allow"

// AutoAllowState is the resolved auto-allow status returned by the API.
type AutoAllowState struct {
	Enabled          bool  `json:"enabled"`
	ExpiresAt        int64 `json:"expires_at"`
	RemainingSeconds int64 `json:"remaining_seconds"`
	// Unlimited 为 true 表示这次放行没有到期时间（ExpiresAt=0），
	// 只能手动关闭。前端据此显示「无限制」而不是「剩余 0 分钟」。
	Unlimited bool `json:"unlimited,omitempty"`
}

// autoAllowSetting is the stored form of the setting.
type autoAllowSetting struct {
	Enabled   bool  `json:"enabled"`
	ExpiresAt int64 `json:"expires_at"`
}

// autoAllowMaxHours 自定义时长的上限(30 天)。再长就不该用「限时放行」表达，
// 而应该去关掉拦截本身 —— 让人明确知道自己在放开什么。
const autoAllowMaxHours = 720

// normalizeAutoAllowHours 归一化时长：0 = 无限制（不设到期）；其余夹到 1..720。
// 负数按无限制处理，避免前端传 -1 时算出一个已经过期的到期时间。
func normalizeAutoAllowHours(hours int) int {
	switch {
	case hours <= 0:
		return 0
	case hours > autoAllowMaxHours:
		return autoAllowMaxHours
	default:
		return hours
	}
}

// SetAutoAllow 开启/关闭一键放行。开启时有效期 hours 小时，0 = 无限制；
// 关闭时忽略 hours 并清空到期时间。
func (i *Interceptor) SetAutoAllow(enabled bool, hours int) error {
	s := autoAllowSetting{}
	if enabled {
		h := normalizeAutoAllowHours(hours)
		s.Enabled = true
		if h > 0 {
			s.ExpiresAt = time.Now().Add(time.Duration(h) * time.Hour).Unix()
		}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return i.db.SetSetting(SettingAutoAllow, string(raw))
}

// AutoAllowStatus 返回当前一键放行状态。每次调用都做惰性到期检查:已过期则
// 自动关闭(回写 settings 并记日志),等价于到期自动失效,无需后台定时器。
func (i *Interceptor) AutoAllowStatus() AutoAllowState {
	v, ok, err := i.db.GetSetting(SettingAutoAllow)
	if err != nil || !ok {
		return AutoAllowState{}
	}
	var s autoAllowSetting
	if err := json.Unmarshal([]byte(v), &s); err != nil || !s.Enabled {
		return AutoAllowState{}
	}
	// ExpiresAt == 0 表示无限制：永不自动到期，只能手动关。
	if s.ExpiresAt == 0 {
		return AutoAllowState{Enabled: true, ExpiresAt: 0, RemainingSeconds: 0, Unlimited: true}
	}
	remaining := s.ExpiresAt - time.Now().Unix()
	if remaining <= 0 {
		log.Printf("[intercept] 一键放行已到期,自动恢复人工审批")
		if err := i.SetAutoAllow(false, 0); err != nil {
			log.Printf("[intercept] 一键放行到期自动关闭失败: %v", err)
		}
		return AutoAllowState{}
	}
	return AutoAllowState{Enabled: true, ExpiresAt: s.ExpiresAt, RemainingSeconds: remaining}
}

// autoAllowApprove handles an "ask" decision while 一键放行 is active: record
// the approval into history with decision_source = "auto_allow" (审计完整,可
// 区分无人值守放行与人工/模型/规则裁决), then allow without creating a pending
// record. deny 规则不经过这里(guard 的 deny 分支直接拦截,不受本开关影响)。
func (i *Interceptor) autoAllowApprove(ctx context.Context, convID int64, dec Decision, toolName string, input []byte) {
	taskID, agentName := taskInfoFromCtx(ctx)
	audit := auditFor(ctx, dec, input, "allowed")
	reason := fmt.Sprintf("一键放行自动批准: %s", dec.Message)
	id, err := i.db.CreateDecidedInterceptWithSource(dec.RuleID, convID, taskID, agentName, toolName, input, "allowed", reason, "auto_allow", audit)
	if err == nil {
		i.bindResult(ctx, id, audit)
	}
}
