package server

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestLoginLimiterLocksAfterFailures(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	l.now = func() time.Time { return now }

	for i := 0; i < loginFailMax-1; i++ {
		if locked := l.fail("1.2.3.4"); locked {
			t.Fatalf("第 %d 次失败不该锁定", i+1)
		}
		if ok, _ := l.allow("1.2.3.4"); !ok {
			t.Fatalf("第 %d 次失败后仍应放行", i+1)
		}
	}
	if locked := l.fail("1.2.3.4"); !locked {
		t.Fatalf("第 %d 次失败应触发锁定", loginFailMax)
	}
	ok, wait := l.allow("1.2.3.4")
	if ok || wait <= 0 {
		t.Fatalf("锁定后应拒绝, ok=%v wait=%v", ok, wait)
	}
	// 其它 IP 不受影响
	if ok, _ := l.allow("5.6.7.8"); !ok {
		t.Fatal("不同 IP 不应共用计数器")
	}
	// 锁定到期后恢复
	now = now.Add(loginLockDuration + time.Second)
	if ok, _ := l.allow("1.2.3.4"); !ok {
		t.Fatal("锁定到期后应放行")
	}
}

func TestLoginLimiterResetsOnSuccess(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < loginFailMax-1; i++ {
		l.fail("9.9.9.9")
	}
	l.reset("9.9.9.9")
	for i := 0; i < loginFailMax-1; i++ {
		if locked := l.fail("9.9.9.9"); locked {
			t.Fatal("成功登录应清零失败计数")
		}
	}
}

func TestLoginLimiterWindowExpiry(t *testing.T) {
	l := newLoginLimiter()
	now := time.Now()
	l.now = func() time.Time { return now }
	for i := 0; i < loginFailMax-1; i++ {
		l.fail("7.7.7.7")
	}
	// 窗口过去后，之前的失败不再计入
	now = now.Add(loginFailWindow + time.Minute)
	if locked := l.fail("7.7.7.7"); locked {
		t.Fatal("窗口外的失败不该累计")
	}
}

func TestClientIPPrefersForwardedFor(t *testing.T) {
	r := httptest.NewRequest("POST", "/api/auth/login", nil)
	r.RemoteAddr = "10.0.0.1:5555"
	if ip := clientIP(r); ip != "10.0.0.1" {
		t.Fatalf("应取 RemoteAddr: %s", ip)
	}
	r.Header.Set("X-Forwarded-For", "203.0.113.9, 10.0.0.1")
	if ip := clientIP(r); ip != "203.0.113.9" {
		t.Fatalf("应取 XFF 首段: %s", ip)
	}
}
