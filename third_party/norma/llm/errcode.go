package llm

// HTTP 状态错误的结构化表示。
//
// 为什么需要：此前所有非 200 响应都被压成一句 fmt.Errorf("...status 401: {...}")，
// 上层只能靠字符串匹配来猜"是鉴权失败还是网络抖动"，于是出现了
// "key 失效 → planner 每轮重试、日志刷整晚、界面还显示在规划" 的情况。
//
// 这里把状态码变成可判定的类型，调用方用 errors.As / IsXxx 判断，不再猜字符串。

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// HTTPStatusError 是一次 LLM HTTP 调用的失败结果（保留原始响应体，日志仍可读）。
type HTTPStatusError struct {
	Prefix  string
	Code    int
	Body    string
	RetryAt time.Time
}

func (e *HTTPStatusError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("%s: status %d: %s", e.Prefix, e.Code, strings.TrimSpace(e.Body))
}

// StatusError 从错误链里取 HTTPStatusError。
func StatusError(err error) (*HTTPStatusError, bool) {
	var se *HTTPStatusError
	if errors.As(err, &se) {
		return se, true
	}
	return nil, false
}

// IsAuthError 鉴权类失败：换 key 或换渠道才能恢复，重试无意义。
func IsAuthError(err error) bool {
	if se, ok := StatusError(err); ok {
		return se.Code == http.StatusUnauthorized || se.Code == http.StatusForbidden
	}
	return false
}

// IsQuotaError 额度/限流类失败：可以切档，或等额度恢复。
func IsQuotaError(err error) bool {
	if se, ok := StatusError(err); ok {
		switch se.Code {
		case http.StatusPaymentRequired, http.StatusTooManyRequests:
			return true
		}
	}
	return false
}

// IsContextOverflow 上下文超限：请求体本身太大，重试同一个请求永远不会成功。
func IsContextOverflow(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrContextOverflowLocal) {
		return true
	}
	if se, ok := StatusError(err); ok {
		if se.Code != http.StatusBadRequest && se.Code != http.StatusRequestEntityTooLarge {
			return false
		}
		return looksLikeContextOverflow(se.Body)
	}
	return looksLikeContextOverflow(err.Error())
}

// IsPermanent 不可重试的失败（鉴权 / 上下文超限）。
func IsPermanent(err error) bool {
	return IsAuthError(err) || IsContextOverflow(err)
}

func looksLikeContextOverflow(s string) bool {
	s = strings.ToLower(s)
	for _, k := range []string{
		"context limit", "context length", "context_length", "maximum context",
		"exceed", "too long", "too many tokens", "input tokens exceed",
		"reduce the length", "prompt is too long", "token limit",
	} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

// ErrContextOverflowLocal 是本地预算闸抛出的"请求过大"错误：在发请求之前
// 就判定会超限，避免真的打出去换一个 400。
var ErrContextOverflowLocal = errors.New("llm context overflow (local budget)")

// ParseRetryAfter 解析 Retry-After 头（秒或 HTTP 日期），解析不出就返回零值。
func ParseRetryAfter(v string) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Now().Add(time.Duration(n) * time.Second)
	}
	if t, err := http.ParseTime(v); err == nil {
		return t
	}
	return time.Time{}
}
