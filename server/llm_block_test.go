package server

import (
	"errors"
	"net/http"
	"testing"

	"github.com/Autumn-27/norma/llm"
)

// 401 / 402 / 429 应映射为任务阻塞原因；普通错误不应阻塞。
func TestBlockReasonFor(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"401", &llm.HTTPStatusError{Code: http.StatusUnauthorized, Body: `{"code":"INVALID_API_KEY"}`}, "auth"},
		{"429", &llm.HTTPStatusError{Code: http.StatusTooManyRequests, Body: "rate limit"}, "quota"},
		{"context", &llm.HTTPStatusError{Code: http.StatusBadRequest,
			Body: "Input tokens exceed the model context limit 1048568. Please shorten the input."}, "context"},
		{"普通400", &llm.HTTPStatusError{Code: http.StatusBadRequest, Body: "invalid temperature"}, ""},
		{"网络错误", errors.New("connection reset by peer"), ""},
	}
	for _, c := range cases {
		kind, msg := blockReasonFor(c.err)
		if kind != c.want {
			t.Fatalf("%s: kind=%q want=%q (msg=%q)", c.name, kind, c.want, msg)
		}
		if kind != "" && msg == "" {
			t.Fatalf("%s: 有类别就该有说明", c.name)
		}
	}
}

// 计数口径：同因连续两次才判定"整条链都不行"，第一次只提示不阻塞。
func TestLLMBlockTrackerCounts(t *testing.T) {
	b := newLLMBlockTracker()
	first, count := b.note("t1", "auth")
	if !first || count != 1 {
		t.Fatalf("首次应为 first=true count=1，得到 %v/%d", first, count)
	}
	first, count = b.note("t1", "auth")
	if first || count != 2 {
		t.Fatalf("第二次应为 first=false count=2，得到 %v/%d", first, count)
	}
	first, count = b.note("t1", "quota")
	if !first || count != 1 {
		t.Fatalf("换因应重新计数，得到 %v/%d", first, count)
	}
	b.clear("t1")
	if first, count = b.note("t1", "auth"); !first || count != 1 {
		t.Fatalf("clear 后应重置，得到 %v/%d", first, count)
	}
}
