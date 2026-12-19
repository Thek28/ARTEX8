package intercept

import (
	"context"
	"fmt"
	"time"
)

// 审批判定的重试与重试间隔上限。
//
// 为什么需要重试：LLM 判定会因为超时、空响应、限流、偶发的格式错乱而失败。
// 不重试的话，一次抖动就直接落到 FailAction（默认转人工），本该自动放行的
// 调用被无谓地打断 —— 高频工具调用下这个噪音很明显。
const (
	MaxJudgeRetryCount          = 20
	MaxJudgeRetryIntervalMS     = 3600_000
	defaultJudgeRetryIntervalMS = 1000
)

// ValidateRetry 在保存判定配置前拒绝越界值。
func (c JudgeConfig) ValidateRetry() error {
	if c.RetryCount < 0 || c.RetryCount > MaxJudgeRetryCount {
		return fmt.Errorf("重试次数必须在 0 到 %d 之间", MaxJudgeRetryCount)
	}
	if c.RetryIntervalMS < 0 || c.RetryIntervalMS > MaxJudgeRetryIntervalMS {
		return fmt.Errorf("重试间隔必须在 0 到 %d 毫秒之间", MaxJudgeRetryIntervalMS)
	}
	return nil
}

// reviewWithRetry 带着重试跑一次判定。
//
// 语义（与上游一致）：
//   - 每次尝试的输入完全相同（input 在重试之间不重建，避免上下文漂移）；
//   - 只有 allow/ask/deny 三种合法判决才算成功，其它输出（空、乱码、未知动作）
//     当作失败继续重试；
//   - 上层 ctx 取消（任务被停 / 用户拒绝）会同时打断请求和重试等待；
//   - 每次尝试各自带 cfg.TimeoutSeconds 的超时，避免一次卡死吃掉全部重试次数。
//
// 返回最后一次的 Decision 与 error —— 用尽重试后由调用方按 FailAction 处理。
func reviewWithRetry(ctx context.Context, cfg JudgeConfig, rv Reviewer, input ReviewInput) (out Decision, err error) {
	for attempt := 0; attempt <= cfg.RetryCount; attempt++ {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		// 第一次不等待，后续按 RetryIntervalMS 退避
		if attempt > 0 && cfg.RetryIntervalMS > 0 {
			timer := time.NewTimer(time.Duration(cfg.RetryIntervalMS) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return out, ctx.Err()
			case <-timer.C:
			}
		}
		if ctx.Err() != nil {
			return out, ctx.Err()
		}

		attemptCtx := ctx
		cancel := func() {}
		if cfg.TimeoutSeconds > 0 {
			attemptCtx, cancel = context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
		}

		out, err = rv(attemptCtx, cfg.ProfileID, cfg.Prompt, input)
		if attemptCtx.Err() != nil {
			err = attemptCtx.Err()
		}
		cancel()

		if err == nil {
			switch out.Action {
			case "allow", "ask", "deny":
				return out, nil
			default:
				// 模型返回了无法识别的动作 —— 当失败处理，继续下一次
				err = fmt.Errorf("模型输出无法解析: %q", out.Action)
			}
		}
	}
	return out, err
}
