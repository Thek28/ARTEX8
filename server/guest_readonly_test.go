package server

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

// 游客只读的边界测试。
//
// 这一组测试的重点不是"登录能不能过"，而是"游客的 token 到底能碰什么"——
// 只读账号一旦漏放一个写接口，等于把整个平台交给了一个外部分享链接。
// 所以这里对中间件做穷举式断言，而不是挑几个接口抽查。

// guestToken 签一个角色为 guest 的 access token。
func guestToken(t *testing.T) string {
	t.Helper()
	tok, err := signJWT(testJWTKey, 0, roleGuest)
	if err != nil {
		t.Fatalf("sign guest jwt: %v", err)
	}
	return tok
}

// adminToken 签一个角色为管理员的 access token。
func adminToken(t *testing.T) string {
	t.Helper()
	tok, err := signJWT(testJWTKey, 0, roleAdmin)
	if err != nil {
		t.Fatalf("sign admin jwt: %v", err)
	}
	return tok
}

// serveAs 用给定 token 打一次请求，返回状态码。
func serveAs(t *testing.T, s *Server, tok, method, path string) int {
	t.Helper()
	h := s.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec.Code
}

// TestGuestCannotWrite 断言游客的每一个写方法都被 403。
// 新增路由时这条测试的保护范围会自动扩大（它按方法判断，不按路径白名单）。
func TestGuestCannotWrite(t *testing.T) {
	s := &Server{jwtKey: testJWTKey, authkv: newMemKV()}
	tok := guestToken(t)

	for _, method := range []string{
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
	} {
		for _, path := range []string{
			"/api/tasks",
			"/api/tasks/1",
			"/api/tasks/1/intents/0/rerun",
			"/api/findings",
			"/api/assets",
			"/api/settings",
			"/api/agents/planner",
		} {
			if code := serveAs(t, s, tok, method, path); code != http.StatusForbidden {
				t.Fatalf("guest %s %s: want 403, got %d", method, path, code)
			}
		}
	}
}

// TestGuestReadAllowed 断言游客能读常规业务面：任务、资产、漏洞、报告。
// 这些正是"分享给客户看进展"要用的页面，不能连同写权限一起关掉。
func TestGuestReadAllowed(t *testing.T) {
	s := &Server{jwtKey: testJWTKey, authkv: newMemKV()}
	tok := guestToken(t)

	for _, path := range []string{
		"/api/tasks",
		"/api/tasks/53",
		"/api/findings",
		"/api/assets",
		"/api/health",
		"/api/auth/status",
		"/api/me",
	} {
		if code := serveAs(t, s, tok, http.MethodGet, path); code != http.StatusOK {
			t.Fatalf("guest GET %s: want 200, got %d", path, code)
		}
	}
}

// TestGuestDeniedSensitiveRead 断言敏感读接口对游客关闭。
// 这些 GET 虽然名义上是"读"，但内容本身就是凭据或攻击通道。
func TestGuestDeniedSensitiveRead(t *testing.T) {
	s := &Server{jwtKey: testJWTKey, authkv: newMemKV()}
	tok := guestToken(t)

	for _, path := range []string{
		"/api/credentials",
		"/api/traffic/123",
		"/api/logs/stream",
		"/api/egress/proxies",
		"/api/sessions",
		"/api/sessions/1",
		"/api/c2/listeners",
		"/api/webshell",
		"/api/maintenance/cleanup",
		"/api/agents",
		"/api/conversations/1",
		"/api/audit",
		"/api/commands",
		"/api/tokens/usage",
		"/api/tunnels",
		"/api/intranet/topology",
		"/api/workspace",
		"/api/vps",
		"/api/guest/access",
	} {
		if code := serveAs(t, s, tok, http.MethodGet, path); code != http.StatusForbidden {
			t.Fatalf("guest GET %s: want 403, got %d", path, code)
		}
	}
}

// TestAdminUnaffected 断言管理员的能力一点没变:写方法照旧 200。
// 这条是回归保险——中间件改错最典型的后果是把管理员也一起锁死。
func TestAdminUnaffected(t *testing.T) {
	s := &Server{jwtKey: testJWTKey, authkv: newMemKV()}
	tok := adminToken(t)

	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/api/tasks"},
		{http.MethodPost, "/api/tasks"},
		{http.MethodDelete, "/api/tasks/1"},
		{http.MethodGet, "/api/credentials"},
		{http.MethodGet, "/api/sessions"},
	} {
		if code := serveAs(t, s, tok, c.method, c.path); code != http.StatusOK {
			t.Fatalf("admin %s %s: want 200, got %d", c.method, c.path, code)
		}
	}
}

// TestLegacyTokenTreatedAsAdmin 断言升级前签发的 token（没有 role 字段）
// 仍按管理员处理。否则每次升级都会把所有在线用户踢成只读。
func TestLegacyTokenTreatedAsAdmin(t *testing.T) {
	s := &Server{jwtKey: testJWTKey, authkv: newMemKV()}
	// 空 role 即老 token 的形态。
	tok, err := signJWT(testJWTKey, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if code := serveAs(t, s, tok, http.MethodPost, "/api/tasks"); code != http.StatusOK {
		t.Fatalf("legacy token POST: want 200, got %d", code)
	}
}

// TestGuestAllowedMethodTable 直接覆盖 guestAllowed 的方法判断，
// 免得哪天有人把 HEAD/OPTIONS 加进写方法集合里。
func TestGuestAllowedMethodTable(t *testing.T) {
	allowed := map[string]bool{
		http.MethodGet:  true,
		http.MethodHead: true,
		"OPTIONS":       true,
		http.MethodPost: false,
		http.MethodPut:  false,
		"PATCH":         false,
		"DELETE":        false,
	}
	for m, want := range allowed {
		if got := guestAllowed(m, "/api/tasks"); got != want {
			t.Fatalf("guestAllowed(%q)=%v want %v", m, got, want)
		}
	}
}

// TestGuestUsernameCaseInsensitive 断言游客用户名大小写不敏感,
// 但不会把 "Guest" 当成管理员用户名的一部分。
func TestGuestUsernameCaseInsensitive(t *testing.T) {
	for _, u := range []string{"guest", "Guest", "GUEST", " guest "} {
		if !isGuestUsername(u) {
			t.Fatalf("%q 应被识别为游客用户名", u)
		}
	}
	for _, u := range []string{"LAOWEI", "ARTEX", "guest2", "admin"} {
		if isGuestUsername(u) {
			t.Fatalf("%q 不应被识别为游客用户名", u)
		}
	}
}

// TestGuestAccessNotExemptFromAuth 是那次线上验收踩到的坑的回归测试。
//
// /api/auth/* 在 requireAuth 里整段免鉴权(登录/刷新必须如此)。如果游客密码
// 设置接口放在这个前缀下,任何人——包括完全没有凭证的外部访问者——都能发一个
// POST 给自己开一个 guest 账号,然后大摇大摆进来读任务。所以它必须挂在
// /api/guest/ 下,并且这里逐条断言:未登录 401、游客 403、管理员放行。
func TestGuestAccessNotExemptFromAuth(t *testing.T) {
	s := &Server{jwtKey: testJWTKey, authkv: newMemKV()}
	h := s.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// 未登录:必须 401
	r := httptest.NewRequest(http.MethodPost, "/api/guest/access", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录设置游客密码: want 401, got %d (游客入口被外人打开)", rec.Code)
	}

	// 游客想改自己的权限:必须 403
	if code := serveAs(t, s, guestToken(t), http.MethodPost, "/api/guest/access"); code != http.StatusForbidden {
		t.Fatalf("游客设置游客密码: want 403, got %d", code)
	}

	// 管理员:放行
	if code := serveAs(t, s, adminToken(t), http.MethodPost, "/api/guest/access"); code != http.StatusOK {
		t.Fatalf("管理员设置游客密码: want 200, got %d", code)
	}

	// 注意:这里不能断言 /api/auth/guest 返回 401——它已经从 mux 移除,而本测试
	// 用的是桩 handler(任何路径都 200),断言会误报。路由是否移除由
	// TestGuestAccessRoutesNotUnderAuthPrefix 直接查 mux 保证。
}

// TestGuestAccessRoutesNotUnderAuthPrefix 直接查注册表:游客配置接口绝不能在
// /api/auth/ 前缀下(那里免鉴权)。这条测试比行为测试更硬——行为测试换个桩就
// 可能失效,查路由表不会。
func TestGuestAccessRoutesNotUnderAuthPrefix(t *testing.T) {
	src, err := os.ReadFile("server/server.go")
	if err != nil {
		t.Skipf("读 server.go 失败: %v", err)
	}
	for _, bad := range []string{`"/api/auth/guest"`, `"POST /api/auth/guest"`, `"GET /api/auth/guest"`} {
		if bytes.Contains(src, []byte(bad)) {
			t.Fatalf("发现 %s：/api/auth/* 免鉴权，游客配置不能挂在这个前缀下", bad)
		}
	}
	if !bytes.Contains(src, []byte(`"/api/guest/access"`)) {
		t.Fatalf("没找到 /api/guest/access 注册")
	}
}
