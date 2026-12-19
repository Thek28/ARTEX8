package server

// 登录爆破防护(HARDENING E-1)。
//
// 背景:2026-12-09 有客户机面板被登入后写入 SSH 后门。复盘时最刺眼的一条是
// "/api/auth/login → 200" —— 说明口令被猜到/撞中,而服务端没有任何失败计数与
// 锁定。这个文件补上最小但有效的防线:
//
//   · 同一来源 IP 在窗口期内失败 N 次 → 锁定一段时间,期间直接 429;
//   · 成功一次即清零(正常用户打错两次不该被长期惩罚);
//   · 只按 IP 计数,不按用户名 —— 避免攻击者用随机用户名把真实用户锁死;
//   · 所有锁定/解锁写日志,便于事后对账。

import (
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	loginFailWindow   = 15 * time.Minute // 统计窗口
	loginFailMax      = 5                // 窗口内允许的失败次数
	loginLockDuration = 15 * time.Minute // 触发后的锁定时长
	loginMaxTrackedIP = 4096             // 防止内存被海量 IP 撑爆
)

type loginAttempts struct {
	fails []time.Time
	lock  time.Time
}

// loginLimiter 是进程内的登录失败计数器。
type loginLimiter struct {
	mu   sync.Mutex
	byIP map[string]*loginAttempts
	now  func() time.Time // 测试可替换
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{byIP: map[string]*loginAttempts{}, now: time.Now}
}

// allow 报告该 IP 现在能否尝试登录;不能时返回还需等待多久。
func (l *loginLimiter) allow(ip string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.byIP[ip]
	if a == nil {
		return true, 0
	}
	now := l.now()
	if now.Before(a.lock) {
		return false, a.lock.Sub(now)
	}
	return true, 0
}

// fail 记录一次失败;达到阈值则锁定,并返回本次是否触发锁定。
func (l *loginLimiter) fail(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	a := l.byIP[ip]
	if a == nil {
		if len(l.byIP) >= loginMaxTrackedIP {
			l.sweepLocked(now)
		}
		a = &loginAttempts{}
		l.byIP[ip] = a
	}
	// 只保留窗口内的失败
	cut := now.Add(-loginFailWindow)
	kept := a.fails[:0]
	for _, t := range a.fails {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	a.fails = append(kept, now)
	if len(a.fails) >= loginFailMax {
		a.lock = now.Add(loginLockDuration)
		a.fails = nil
		return true
	}
	return false
}

// reset 在登录成功后清零该 IP 的计数。
func (l *loginLimiter) reset(ip string) {
	l.mu.Lock()
	delete(l.byIP, ip)
	l.mu.Unlock()
}

// sweepLocked 清掉已过期且没有失败记录的条目(仅在表满时调用)。
func (l *loginLimiter) sweepLocked(now time.Time) {
	for ip, a := range l.byIP {
		if now.After(a.lock) && len(a.fails) == 0 {
			delete(l.byIP, ip)
		}
	}
}

// clientIP 取请求来源(与 gate 的 remoteIP 口径一致:优先 X-Forwarded-For 首段)。
func clientIP(r *http.Request) string {
	if f := r.Header.Get("X-Forwarded-For"); f != "" {
		if i := len(f); i > 0 {
			for j := 0; j < len(f); j++ {
				if f[j] == ',' {
					return trimSpace(f[:j])
				}
			}
			return trimSpace(f)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func trimSpace(s string) string {
	for len(s) > 0 && (s[0] == ' ' || s[0] == '\t') {
		s = s[1:]
	}
	for len(s) > 0 && (s[len(s)-1] == ' ' || s[len(s)-1] == '\t') {
		s = s[:len(s)-1]
	}
	return s
}

// guardLogin 是 authLogin 的前置闸:被锁时直接写 429 并返回 false。
func (s *Server) guardLogin(w http.ResponseWriter, r *http.Request) (string, bool) {
	ip := clientIP(r)
	if s.loginLimiter == nil {
		return ip, true
	}
	ok, wait := s.loginLimiter.allow(ip)
	if ok {
		return ip, true
	}
	secs := int(wait.Seconds())
	if secs < 1 {
		secs = 1
	}
	log.Printf("[auth] 登录被限速: ip=%s 剩余 %ds", ip, secs)
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeErr(w, http.StatusTooManyRequests, "登录失败次数过多，请稍后再试")
	return ip, false
}

// noteLoginFail 记录一次失败(供 authLogin 各失败分支调用)。
func (s *Server) noteLoginFail(ip string, reason string) {
	if s.loginLimiter == nil {
		return
	}
	if locked := s.loginLimiter.fail(ip); locked {
		log.Printf("[auth] 触发登录锁定: ip=%s 原因=%s 锁 %v", ip, reason, loginLockDuration)
	}
}

// noteLoginOK 登录成功后清零。
func (s *Server) noteLoginOK(ip string) {
	if s.loginLimiter != nil {
		s.loginLimiter.reset(ip)
	}
}
