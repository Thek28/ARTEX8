package llm

import (
	"errors"
	"net/http"
	"testing"
)

func TestStatusErrorClassification(t *testing.T) {
	auth := &HTTPStatusError{Prefix: "openai", Code: http.StatusUnauthorized, Body: `{"code":"INVALID_API_KEY"}`}
	if !IsAuthError(auth) {
		t.Fatal("401 应判为鉴权失败")
	}
	if IsContextOverflow(auth) || IsQuotaError(auth) {
		t.Fatal("401 不应被判为额度或上下文错误")
	}
	if !IsPermanent(auth) {
		t.Fatal("401 应判为不可重试")
	}

	quota := &HTTPStatusError{Prefix: "openai", Code: http.StatusTooManyRequests, Body: "rate limit"}
	if !IsQuotaError(quota) {
		t.Fatal("429 应判为额度/限流")
	}

	ctxErr := &HTTPStatusError{Prefix: "openai", Code: http.StatusBadRequest,
		Body: `{"error":{"message":"Input tokens exceed the model context limit 1048568. Please shorten the input."}}`}
	if !IsContextOverflow(ctxErr) {
		t.Fatal("上下文超限应被识别")
	}
	if !IsPermanent(ctxErr) {
		t.Fatal("上下文超限应判为不可重试")
	}

	other := &HTTPStatusError{Prefix: "openai", Code: http.StatusBadRequest, Body: "invalid parameter: temperature"}
	if IsContextOverflow(other) {
		t.Fatal("普通 400 不应误判为上下文超限")
	}
}

func TestIsContextOverflowOnWrapped(t *testing.T) {
	inner := &HTTPStatusError{Code: http.StatusBadRequest, Body: "prompt is too long: 1050000 tokens > 1048576 maximum"}
	wrapped := errors.New("planner: " + inner.Error())
	if !IsContextOverflow(inner) {
		t.Fatal("直接错误应识别")
	}
	// 字符串包装的错误也应识别（兼容老调用点只做 %v 包装的情况）
	if !IsContextOverflow(wrapped) {
		t.Fatal("字符串包装后也应识别")
	}
}

func TestParseRetryAfter(t *testing.T) {
	if ParseRetryAfter("").IsZero() == false {
		t.Fatal("空值应为零值")
	}
	if ParseRetryAfter("5").IsZero() {
		t.Fatal("秒数应解析成功")
	}
	if ParseRetryAfter("not-a-date").IsZero() == false {
		t.Fatal("非法值应为零值")
	}
}
