package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// makeAuthReq 造一个来自指定 IP 的认证请求。
func makeAuthReq(ip string, hdr map[string]string) *http.Request {
	r := httptest.NewRequest("POST", "/api/auth/login", nil)
	r.RemoteAddr = ip + ":54321"
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

// 连续 5 次 401 后，第 6 次应当被 429 挡住，并且带 Retry-After。
func TestRateLimitAuthBlocksAfterThreshold(t *testing.T) {
	s := &Server{}
	h := s.rateLimitAuth(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusUnauthorized, "用户名或密码错误")
	})
	const ip = "203.0.113.9"

	for i := 1; i <= 5; i++ {
		rr := httptest.NewRecorder()
		h(rr, makeAuthReq(ip, nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次应为 401，得到 %d", i, rr.Code)
		}
	}

	rr := httptest.NewRecorder()
	h(rr, makeAuthReq(ip, nil))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("第 6 次应为 429，得到 %d", rr.Code)
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Fatal("429 响应应带 Retry-After")
	}
}

// 认证成功后计数清零，不会因为之前失败过几次就被锁。
func TestRateLimitAuthResetsOnSuccess(t *testing.T) {
	s := &Server{}
	ok := false
	h := s.rateLimitAuth(func(w http.ResponseWriter, r *http.Request) {
		if ok {
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		writeErr(w, http.StatusUnauthorized, "bad")
	})
	const ip = "198.51.100.7"

	for i := 0; i < 4; i++ {
		rr := httptest.NewRecorder()
		h(rr, makeAuthReq(ip, nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("前置失败应为 401，得到 %d", rr.Code)
		}
	}

	ok = true
	rr := httptest.NewRecorder()
	h(rr, makeAuthReq(ip, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("成功应为 200，得到 %d", rr.Code)
	}

	// 清零后再失败 4 次仍不该被封（阈值是 5）。
	ok = false
	for i := 0; i < 4; i++ {
		rr := httptest.NewRecorder()
		h(rr, makeAuthReq(ip, nil))
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("清零后第 %d 次仍应为 401，得到 %d", i+1, rr.Code)
		}
	}
}

// 503（数据源不可用）不计入失败，否则一次数据库抖动就把正常用户锁死。
func TestRateLimitAuthIgnoresServerErrors(t *testing.T) {
	s := &Server{}
	h := s.rateLimitAuth(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusServiceUnavailable, errDataSourceUnavailable)
	})
	const ip = "192.0.2.44"

	for i := 0; i < 10; i++ {
		rr := httptest.NewRecorder()
		h(rr, makeAuthReq(ip, nil))
		if rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("第 %d 次应为 503，得到 %d", i+1, rr.Code)
		}
	}
	// 10 次 503 之后仍不该被封。
	if wait, blocked := s.authLimit.blocked(ip); blocked {
		t.Fatalf("503 不应触发封禁，却被封 %v", wait)
	}
}

// 不同来源 IP 的计数互相独立。
func TestRateLimitAuthPerIPIsolation(t *testing.T) {
	s := &Server{}
	h := s.rateLimitAuth(func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusUnauthorized, "bad")
	})
	for i := 0; i < 5; i++ {
		h(httptest.NewRecorder(), makeAuthReq("203.0.113.1", nil))
	}
	// A 已被封
	rr := httptest.NewRecorder()
	h(rr, makeAuthReq("203.0.113.1", nil))
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("A 应被封，得到 %d", rr.Code)
	}
	// B 不受影响
	rr = httptest.NewRecorder()
	h(rr, makeAuthReq("203.0.113.2", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("B 不应受影响，得到 %d", rr.Code)
	}
}

// X-Forwarded-For 只在对端是回环/内网（即我们自己的反代）时才采信，
// 否则公网客户端伪造该头就能把限流打散。
func TestClientIPForRateLimitTrustsXFFOnlyFromLocalProxy(t *testing.T) {
	// 公网直连 + 伪造 XFF → 用 RemoteAddr
	got := clientIPForRateLimit(makeAuthReq("203.0.113.50", map[string]string{
		"X-Forwarded-For": "1.2.3.4",
	}))
	if got != "203.0.113.50" {
		t.Fatalf("公网直连应忽略 XFF，得到 %q", got)
	}

	// 本机反代 → 采信 XFF 第一段
	got = clientIPForRateLimit(makeAuthReq("127.0.0.1", map[string]string{
		"X-Forwarded-For": "1.2.3.4, 10.0.0.1",
	}))
	if got != "1.2.3.4" {
		t.Fatalf("本机反代应采信 XFF 首段，得到 %q", got)
	}

	// 内网反代 → 同样采信
	got = clientIPForRateLimit(makeAuthReq("192.168.1.10", map[string]string{
		"X-Forwarded-For": "5.6.7.8",
	}))
	if got != "5.6.7.8" {
		t.Fatalf("内网反代应采信 XFF，得到 %q", got)
	}
}
