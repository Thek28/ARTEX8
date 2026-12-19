package server

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	jwtKeyFilename = "jwt.key"
	authPassKey    = "auth.password_hash"
	// authKeyVersionKey 是 settings 里的密钥版本号:改密/重置密码时 +1,JWT 与
	// refresh token 都带签发时的版本,比对不符即视为吊销(F6 改密吊销)。
	authKeyVersionKey = "auth.key_version"
	// access token 2 小时;refresh token 14 天、随机 32 字节(非 JWT),SHA-256
	// 哈希存 settings(HttpOnly cookie 下发,JS 不可读)。
	jwtTTL            = 2 * time.Hour
	refreshTTL        = 14 * 24 * time.Hour
	refreshCookieName = "artex_refresh"
	refreshCookiePath = "/api/auth"
	sseTicketTTL      = time.Minute
	keyChars          = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	// 下限与 setup 页的前端校验一致——校验只放在前端等于没放，直接打 API 就能
	// 绕过。上限是 bcrypt 的硬限制：超过 72 字节 GenerateFromPassword 会返回
	// ErrPasswordTooLong，提前挡掉好过让用户收到一句含义不明的「密码加密失败」。
	minPasswordRunes = 8
	maxPasswordBytes = 72
)

// errDataSourceUnavailable 是密码相关读操作失败时统一的回复。这些 handler 绝不能
// 把"读不到"当成"没有设置"：authInit 曾因此在数据库报错时放行，让未认证请求覆盖
// 掉已有的管理员密码。
const errDataSourceUnavailable = "数据源暂时不可用，请稍后重试"

// validatePassword 返回空串表示通过，否则返回可直接展示给用户的中文原因。
func validatePassword(pw string) string {
	if utf8.RuneCountInString(pw) < minPasswordRunes {
		return fmt.Sprintf("密码长度至少 %d 位", minPasswordRunes)
	}
	if len(pw) > maxPasswordBytes {
		return fmt.Sprintf("密码长度不能超过 %d 字节", maxPasswordBytes)
	}
	return ""
}

// loadOrCreateJWTKey reads the 32-byte signing key from keyDir/jwt.key. keyDir is
// the project base dir (next to the executable), NOT the browsable workspace root
// (dataDir) — the signing key must never be listable/downloadable via the file
// manager. Legacy installs kept it at dataDir/jwt.key; if present there and not yet
// at the new location, it is migrated (key preserved, so sessions stay valid) and
// the old file removed so it disappears from the workspace. On first run a random
// key is generated and persisted.
func loadOrCreateJWTKey(keyDir, dataDir string) ([]byte, error) {
	path := filepath.Join(keyDir, jwtKeyFilename)
	// one-time migration out of the old in-workspace location.
	if legacy := filepath.Join(dataDir, jwtKeyFilename); legacy != path {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if data, rerr := os.ReadFile(legacy); rerr == nil {
				if werr := os.WriteFile(path, data, 0o600); werr == nil {
					_ = os.Remove(legacy)
					log.Printf("[auth] JWT key 已从 %s 迁移到 %s（移出可浏览工作区）", legacy, path)
				}
			}
		}
	}
	if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) >= 32 {
		return []byte(strings.TrimSpace(string(data))), nil
	}
	buf := make([]byte, 32)
	for i := range buf {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(keyChars))))
		if err != nil {
			return nil, fmt.Errorf("generate jwt key: %w", err)
		}
		buf[i] = keyChars[n.Int64()]
	}
	if err := os.WriteFile(path, buf, 0600); err != nil {
		return nil, fmt.Errorf("write jwt key: %w", err)
	}
	log.Printf("[auth] 新 JWT key 已写入 %s", path)
	return buf, nil
}

// authClaims 是 access token 的 JWT claims:ver 为签发时的 auth.key_version,
// 校验时与当前版本比对,不一致即 401(改密吊销全部已签发凭证)。
//
// Role 是 0.3.64 起的游客只读标识:空/"admin" 为管理员,"guest" 为只读游客。
// 老 token 没有该字段,反序列化后为空串,一律按管理员处理——不会因为升级
// 把已登录的人踢成游客。
type authClaims struct {
	Ver  int64  `json:"ver"`
	Role string `json:"role,omitempty"`
	jwt.RegisteredClaims
}

// 角色常量。游客只能读,任何写方法在 requireAuth 里就被 403 掉。
const (
	roleAdmin = "admin"
	roleGuest = "guest"
)

// roleOf 归一化 claims 里的角色:空串按管理员算(兼容升级前签发的 token)。
func roleOf(c *authClaims) string {
	if c == nil || c.Role == "" {
		return roleAdmin
	}
	return c.Role
}

// guest 账号的密码哈希存在 settings 的这个 key 下;游客会话的 refresh token
// 也带 role,刷新后仍然是游客,不会提权。
const authGuestPassKey = "auth.guest_password_hash"

// guestUsername 是只读游客登录用的用户名(大小写不敏感)。
const guestUsername = "guest"

// isGuestUsername 判断登录名是不是游客。大小写与首尾空格都不敏感——
// 用户手输 "Guest " 时不该被当成管理员用户名而报"密码错误"。
func isGuestUsername(u string) bool {
	return strings.EqualFold(strings.TrimSpace(u), guestUsername)
}

// signJWT issues a 2-hour HS256 access token for user ARTEX, stamped with the
// current auth key version. role 为空时按管理员签发(不带 role 字段)。
func signJWT(key []byte, ver int64, role string) (string, error) {
	if role == roleAdmin {
		role = ""
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, authClaims{
		Ver:  ver,
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   "ARTEX",
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(jwtTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}).SignedString(key)
}

// parseAccessToken validates signature (HMAC alg whitelist), expiry, and
// returns the claims. Version checking is the caller's job (needs the store).
func parseAccessToken(tokenStr string, key []byte) (*authClaims, error) {
	claims := &authClaims{}
	if _, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method")
		}
		return key, nil
	}); err != nil {
		return nil, err
	}
	return claims, nil
}

// validAccessToken reports whether tok is a well-formed, non-expired access
// token whose version matches the current auth key version. 版本读取失败
// fail-closed(视为吊销);无持久层(测试/降级)时只做签名+过期校验。
func (s *Server) validAccessToken(tok string) bool {
	claims, _ := s.accessClaims(tok)
	return claims != nil
}

// accessClaims 是 validAccessToken 的完整版:签名/过期/版本都通过时返回
// claims,否则 nil。中间件需要 role 时用它,避免解析两遍。
func (s *Server) accessClaims(tok string) (*authClaims, error) {
	claims, err := parseAccessToken(tok, s.jwtKey)
	if err != nil {
		return nil, err
	}
	kv := s.authSettings()
	if kv == nil {
		return claims, nil
	}
	ver, ok := authKeyVersion(kv)
	if !ok {
		return nil, fmt.Errorf("读取密钥版本失败")
	}
	if claims.Ver != ver {
		return nil, fmt.Errorf("token 已吊销")
	}
	return claims, nil
}

// extractToken reads the access token from the Authorization: Bearer header.
// (SSE connections use one-time ?ticket= instead — see sseTicketStore.)
func extractToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// requireAuth wraps h with access-token validation.
// /api/auth/* and /api/health are exempt.
// 无 Bearer 头时接受一次性 ?ticket=(SSE 专用,60s 有效、用后即焚);
// 旧的 ?token= 形式已移除(token 不应进 URL/访问日志)。
//
// 游客只读(0.3.64):role=guest 的 token 只放行读方法,写方法一律 403。
// 判断放在中间件而不是逐个 handler,是为了让新加的路由自动受保护——
// 漏一个 handler 就等于给游客开了个写入口。
func (s *Server) requireAuth(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/auth/") || p == "/api/health" {
			h.ServeHTTP(w, r)
			return
		}
		if tok := extractToken(r); tok != "" {
			// 知识库分享 token：只能读 /api/kb/export，其它路径一律当无效。
			// 放在 JWT 校验之前 —— 它不是 JWT，走 accessClaims 必然失败。
			if strings.HasPrefix(tok, "kbshare_") {
				if p != "/api/kb/export" || r.Method != http.MethodGet {
					writeErr(w, 401, "分享 token 只能读取知识库导出")
					return
				}
				if !s.matchKBShareToken(tok) {
					writeErr(w, 401, "分享 token 无效、已撤销或已过期")
					return
				}
				h.ServeHTTP(w, r)
				return
			}
			claims, err := s.accessClaims(tok)
			if err != nil {
				writeErr(w, 401, "token 无效或已过期")
				return
			}
			if roleOf(claims) == roleGuest && !guestAllowed(r.Method, p) {
				writeErr(w, forbiddenForGuest, guestForbiddenMsg)
				return
			}
			h.ServeHTTP(w, r)
			return
		}
		if t := r.URL.Query().Get("ticket"); t != "" && s.tickets.consume(t) {
			h.ServeHTTP(w, r)
			return
		}
		writeErr(w, 401, "未授权")
	})
}

// deniedForGuest 列出游客禁止访问的读接口。这些 GET 不是"看一眼"级别的读:
// 凭据/流量原文/日志/文件内容都是可直接变现的敏感面,或者本身就是SSE长连接。
// 其余 GET/HEAD/OPTIONS 一律放行(游客看的正是任务、资产、漏洞、报告这些)。
//
// 写成不带尾斜杠的形式,guestAllowed 用"精确相等 或 前缀+斜杠"匹配:
// 只写 "/api/sessions/" 会漏掉 "/api/sessions" 本身(不带斜杠的列表接口),
// 这个坑就是被 TestGuestDeniedSensitiveRead 抓出来的。
var deniedForGuest = []string{
	"/api/credentials",   // 明文密码/密钥列表
	"/api/traffic",       // 抓包原文(含 Cookie/token)
	"/api/logs",          // 服务端日志
	"/api/egress",        // 出口代理配置(带凭据)
	"/api/sessions",      // 内网会话(exec/eval/fileop 都在它下面)
	"/api/c2",            // C2 监听器/session/payload
	"/api/webshell",      // WebShell 列表与历史(含马地址与密码)
	"/api/maintenance",   // 清理/维护
	"/api/stage",         // 暂存区
	"/api/kb",            // 知识库写操作与内部条目
	"/api/agents",        // agent 提示词/配置
	"/api/settings",      // 平台设置
	"/api/llm",           // 模型配置(含 API Key)
	"/api/notify",        // 推送渠道(webhook 带 token)
	"/api/mcp",           // MCP 连接配置
	"/api/update",        // 自更新
	"/api/sse-ticket",    // 票据签发
	"/api/conversations", // 会话含完整对话与工具输出(可能带凭据)
	"/api/transcripts",   // 对话转写
	"/api/armor",         // 免杀配置
	"/api/intercept",     // 拦截规则与执行记录
	"/api/tunnels",       // 隧道(穿透通道)
	"/api/intranet",      // 内网拓扑/主机清单/凭据
	"/api/shellsessions", // 反弹 shell 会话
	"/api/customtools",   // 自定义工具(可执行代码)
	"/api/tools",         // 工具运行入口
	"/api/workspace",     // 服务器工作区文件浏览/读写
	"/api/files",         // 文件接口
	"/api/providers",     // 模型供应商(含密钥)
	"/api/licenses",      // 授权信息
	"/api/profiles",      // 配置档
	"/api/vps",           // VPS 凭据与操作
	"/api/reverse",       // 逆向任务(可执行命令)
	"/api/exploit",       // 利用执行
	"/api/scan",          // 主动扫描(会对目标发包)
	"/api/proxy",         // 代理配置
	"/api/egressprobe",   // 出口探测
	"/api/selfupdate",    // 自更新(旧名)
	"/api/backup",        // 备份(含全库导出)
	"/api/import",        // 导入
	"/api/admin",         // 管理面
	"/api/system",        // 系统面(磁盘/进程/清理)
	"/api/audit",         // 守卫审计:逐条命令与归属,等于操作录像
	"/api/commands",      // 执行过的命令(含完整命令行)
	"/api/tokens",        // 额度用量(成本信息,且能反推活动强度)
	"/api/guard",         // 审批/放行规则
	"/api/sync",          // 外部同步(带远端凭据)
	"/api/chat",          // 会话内引用搜索(可能带任务上下文)
	"/api/guest",         // 游客入口配置(即使能读也只会泄露"是否开启")
}

const forbiddenForGuest = 403

// guestForbiddenMsg 直接告诉游客"这是只读账号",而不是含糊的"禁止访问"。
const guestForbiddenMsg = "游客账号只读,该操作已被拒绝"

// guestAllowed 判断游客能否用 method+path 访问。
// 只读账号只看:读方法 + 不在敏感名单里。写方法(login 之外的一切
// POST/PUT/PATCH/DELETE)全部拒绝。
//
// 匹配规则是"精确相等 或 以 前缀+'/' 开头",这样 "/api/sessions" 与
// "/api/sessions/1" 都能拦住,而 "/api/settingsfoo" 这种无关路径不会误伤。
func guestAllowed(method, path string) bool {
	// 唯一的写方法例外：MCP 连通性探测。它不落库、不改任何状态，只是替用户
	// 发一次 JSON-RPC 握手看通不通 —— 游客在安装说明里点「测试连接」应当能用，
	// 否则报 403 会让人以为配置错了。
	if strings.HasPrefix(path, "/api/mcp/probe") {
		return true
	}
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		return false
	}
	// 去掉查询串再比,避免 ?x=1 绕过前缀判断。
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	for _, pre := range deniedForGuest {
		if path == pre || strings.HasPrefix(path, pre+"/") {
			return false
		}
	}
	return true
}

// ---------- refresh token(随机 32 字节,哈希存 settings) ----------

// authKV 是 auth 持久层的最小接口:*db.DB 天然满足,测试注入内存实现。
type authKV interface {
	GetSetting(key string) (value string, ok bool, err error)
	SetSetting(key, value string) error
	DeleteSetting(key string) error
}

// authSettings returns the auth KV store: the test-injected one if set,
// otherwise the PG handle (nil when PG is unavailable).
func (s *Server) authSettings() authKV {
	if s.authkv != nil {
		return s.authkv
	}
	if s.m != nil && s.m.pg != nil {
		return s.m.pg
	}
	return nil
}

// refreshRecord 是 settings 里 refresh token 哈希对应的内容。
type refreshRecord struct {
	Exp  int64  `json:"exp"`            // unix 过期时间
	Ver  int64  `json:"ver"`            // 签发时的 auth.key_version
	Role string `json:"role,omitempty"` // ""/"admin" 管理员,"guest" 游客只读
}

// authKeyVersion reads the current key version (default 0 when unset);
// ok=false 表示存储层错误(调用方应 fail-closed)。
func authKeyVersion(kv authKV) (int64, bool) {
	v, ok, err := kv.GetSetting(authKeyVersionKey)
	if err != nil {
		return 0, false
	}
	if !ok {
		return 0, true
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// bumpAuthKeyVersion 把版本号 +1,返回新版本(改密后调用,吊销全部旧凭证)。
func bumpAuthKeyVersion(kv authKV) (int64, error) {
	ver, ok := authKeyVersion(kv)
	if !ok {
		return 0, fmt.Errorf("read auth key version")
	}
	ver++
	if err := kv.SetSetting(authKeyVersionKey, strconv.FormatInt(ver, 10)); err != nil {
		return 0, err
	}
	return ver, nil
}

func hashRefreshToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func refreshSettingKey(hash string) string { return "auth.refresh." + hash }

// issueRefreshToken 生成随机 32 字节 refresh token,哈希落 settings,返回原文。
// role 记进记录里,刷新时据此重新签发同角色的 access token(游客刷新后仍是游客)。
func issueRefreshToken(kv authKV, ver int64, role string) (string, error) {
	tok, err := randomGateToken(32)
	if err != nil {
		return "", err
	}
	rec, _ := json.Marshal(refreshRecord{Exp: time.Now().Add(refreshTTL).Unix(), Ver: ver, Role: role})
	if err := kv.SetSetting(refreshSettingKey(hashRefreshToken(tok)), string(rec)); err != nil {
		return "", err
	}
	return tok, nil
}

// validateRefreshToken 校验 refresh token:存在、未过期、版本匹配。
func validateRefreshToken(kv authKV, tok string, curVer int64) (refreshRecord, bool) {
	v, ok, err := kv.GetSetting(refreshSettingKey(hashRefreshToken(tok)))
	if err != nil || !ok {
		return refreshRecord{}, false
	}
	var rec refreshRecord
	if json.Unmarshal([]byte(v), &rec) != nil {
		return refreshRecord{}, false
	}
	if time.Now().Unix() >= rec.Exp || rec.Ver != curVer {
		return refreshRecord{}, false
	}
	return rec, true
}

// setRefreshCookie 下发 HttpOnly refresh cookie:Path 收窄到 /api/auth(只有
// refresh/logout 会带它),SameSite=Lax,https 时加 Secure。
func setRefreshCookie(w http.ResponseWriter, r *http.Request, tok string) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    tok,
		Path:     refreshCookiePath,
		MaxAge:   int(refreshTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

func clearRefreshCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     refreshCookieName,
		Value:    "",
		Path:     refreshCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isHTTPS(r),
	})
}

// issueSession 登录/初始化成功后统一调用:签 access token(带当前版本)+
// 下发 refresh cookie,响应体只含 access token。
func (s *Server) issueSession(w http.ResponseWriter, r *http.Request, kv authKV, role string) {
	ver, ok := authKeyVersion(kv)
	if !ok {
		writeErr(w, 500, "读取密钥版本失败")
		return
	}
	access, err := signJWT(s.jwtKey, ver, role)
	if err != nil {
		writeErr(w, 500, "token 生成失败")
		return
	}
	rt, err := issueRefreshToken(kv, ver, role)
	if err != nil {
		writeErr(w, 500, "refresh token 生成失败: "+err.Error())
		return
	}
	setRefreshCookie(w, r, rt)
	writeJSON(w, 200, map[string]any{"token": access, "role": roleOf(&authClaims{Role: role})})
}

// ---------- SSE 一次性票据(内存存,60s 有效,用后即焚) ----------

type sseTicketStore struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (s *sseTicketStore) issue() (string, error) {
	tok, err := randomGateToken(16)
	if err != nil {
		return "", err
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]time.Time{}
	}
	// 防内存膨胀:票据过多时顺手清扫已过期的。
	if len(s.m) > 10000 {
		for k, exp := range s.m {
			if now.After(exp) {
				delete(s.m, k)
			}
		}
	}
	s.m[tok] = now.Add(sseTicketTTL)
	return tok, nil
}

// consume 核销票据:存在且未过期才放行,无论成功与否票据都只此一次。
func (s *sseTicketStore) consume(tok string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[tok]
	if !ok {
		return false
	}
	delete(s.m, tok)
	return time.Now().Before(exp)
}

// POST /api/sse-ticket — 需 access token(requireAuth 不过滤该路径);
// 返回 60s 一次性 ticket,前端 EventSource 用 ?ticket= 拼接。
func (s *Server) sseTicket(w http.ResponseWriter, r *http.Request) {
	t, err := s.tickets.issue()
	if err != nil {
		writeErr(w, 500, "ticket 生成失败")
		return
	}
	writeJSON(w, 200, map[string]any{"ticket": t})
}

// GET /api/auth/status — reports whether the admin password has been initialised.
// 读失败必须回 503 而不是 initialized:false：前端在 initialized:false 时会把用户
// 送到 /setup 去设置密码（login/page.tsx），把数据库故障包装成 200 等于把用户往
// 覆盖已有密码的路上推。
// POST /api/guest/access — 管理员设置/关闭游客只读入口。
//
//	{"password": "..."} → 设置(或重置)游客密码,立即生效
//	{"password": ""}    → 关闭游客入口(删掉密码哈希,guest 登录一律 403)
//
// 注意路径:**不能**放在 /api/auth/ 下。requireAuth 对 /api/auth/* 整段豁免
// (登录/刷新必须免鉴权),放在那里等于把"谁能设置游客密码"完全敞开——
// 未登录的人发一个 POST 就能给自己开一个 guest 账号进来读任务。这是实测
// 部署验收时暴露出来的,不是理论风险。放在 /api/guest/ 下才走正常鉴权:
// 未登录 401、游客 403(写方法)、管理员 200。
func (s *Server) authGuestConfig(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	pw := strings.TrimSpace(req.Password)
	if pw == "" {
		if err := pg.DeleteSetting(authGuestPassKey); err != nil {
			writeErr(w, 500, "关闭游客入口失败: "+err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"enabled": false})
		return
	}
	if msg := validatePassword(pw); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "密码加密失败")
		return
	}
	if err := pg.SetSetting(authGuestPassKey, string(hash)); err != nil {
		writeErr(w, 500, "保存游客密码失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": true})
}

// GET /api/guest/access — 管理员查看游客入口是否开启(不返回密码本身)。
//
// 顺带返回门控入口路径。为什么必须给:ARTEX 外面那层门控会把未通过的请求
// 一律挡成假的 nginx 欢迎页,所以"发给客户的链接"必须是 /g-<token> 这个
// 入口,而不是 /login。管理员不知道(也不该记)这串随机 token,让前端手填
// 就是逼人出错——实测第一版就是这么发出去的,对方只看到「欢迎使用 nginx!」。
//
// 只给管理员:游客 token 打到 /api/guest/* 会被 requireAuth 403(该前缀在
// deniedForGuest 里),所以门控路径不会漏给游客。
func (s *Server) authGuestStatus(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	hash, _, err := pg.GetSetting(authGuestPassKey)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	resp := map[string]any{"enabled": hash != "", "username": guestUsername}
	if s.gate != nil && s.gate.path != "" {
		resp["gate_path"] = s.gate.path
	}
	writeJSON(w, 200, resp)
}

// GET /api/me — 返回当前 token 的角色,前端据此决定是否进只读模式。
// 同样不能放 /api/auth/ 下(那里整段免鉴权,拿不到可信的角色判断)。
func (s *Server) authMe(w http.ResponseWriter, r *http.Request) {
	role := roleAdmin
	if claims, err := s.accessClaims(extractToken(r)); err == nil {
		role = roleOf(claims)
	}
	writeJSON(w, 200, map[string]any{"role": role, "guest": role == roleGuest})
}

// authStatus 多返回一个 guest 开关,登录页据此决定要不要显示游客入口。
func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	hash, _, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	// 游客开关只暴露"有没有",不暴露密码。读不到就按未开启处理(登录页少一个
	// 按钮,不影响管理员登录)。
	guestHash, _, _ := pg.GetSetting(authGuestPassKey)
	resp := map[string]any{
		"initialized":    hash != "",
		"guest_enabled":  guestHash != "",
		"guest_username": guestUsername,
	}
	// 登录人机验证（Cap）：只在配置齐全时下发公开部分（site key 与质询入口），
	// secret 永远只留在服务端环境变量里。
	if cfg := s.captchaConfig(); cfg.Enabled {
		resp["captcha"] = cfg
	}
	writeJSON(w, 200, resp)
}

// POST /api/auth/init — sets the password for the first time; rejected if already set.
func (s *Server) authInit(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	existing, _, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if existing != "" {
		writeErr(w, 403, "密码已设置")
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil || req.Password == "" {
		writeErr(w, 400, "密码不能为空")
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "密码加密失败")
		return
	}
	// 用 INSERT ... ON CONFLICT DO NOTHING 而不是 upsert：上面那次 GetSetting 只是
	// 快速失败路径，真正"仅首次可设"的保证落在主键约束上。bcrypt 要跑几十毫秒，
	// 这期间别的请求完全可能先把密码设好，而读检查本身也可能因故障而失效。
	inserted, err := pg.InsertSettingIfAbsent(authPassKey, string(hash))
	if err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	if !inserted {
		writeErr(w, 403, "密码已设置")
		return
	}
	s.issueSession(w, r, pg, roleAdmin)
}

// POST /api/auth/change-password — changes the admin password. Requires a valid
// token (this route is under /api/auth/* which requireAuth exempts, so the token
// is validated here) AND the current password.
func (s *Server) authChangePassword(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	if !s.validAccessToken(extractToken(r)) {
		writeErr(w, 401, "未授权")
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	if req.NewPassword == "" {
		writeErr(w, 400, "新密码不能为空")
		return
	}
	if msg := validatePassword(req.NewPassword); msg != "" {
		writeErr(w, 400, msg)
		return
	}
	hash, ok, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if !ok || hash == "" {
		writeErr(w, 403, "密码未初始化，请先设置密码")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.OldPassword)); err != nil {
		writeErr(w, 401, "当前密码错误")
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "密码加密失败")
		return
	}
	if err := pg.SetSetting(authPassKey, string(newHash)); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	// 密钥版本 +1:此前签发的所有 access/refresh token 立即吊销(F6),
	// 前端收到成功后应强制重新登录。
	if _, err := bumpAuthKeyVersion(pg); err != nil {
		writeErr(w, 500, "吊销旧凭证失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/auth/refresh — 凭 HttpOnly refresh cookie 换新 access token,
// 并滑动续期 refresh(旧票作废,新票重置 14 天)。版本不符/过期/未知一律 401。
func (s *Server) authRefresh(w http.ResponseWriter, r *http.Request) {
	kv := s.authSettings()
	if kv == nil {
		writeErr(w, 503, "管理后台数据源(PostgreSQL)未连接")
		return
	}
	c, err := r.Cookie(refreshCookieName)
	if err != nil || c.Value == "" {
		writeErr(w, 401, "refresh token 缺失")
		return
	}
	ver, ok := authKeyVersion(kv)
	if !ok {
		writeErr(w, 500, "读取密钥版本失败")
		return
	}
	// 默认管理员;下面按旧票里记的角色覆盖(游客刷新后仍是游客)。
	role := roleAdmin
	if rec, ok := validateRefreshToken(kv, c.Value, ver); !ok {
		clearRefreshCookie(w, r)
		writeErr(w, 401, "refresh token 无效或已过期")
		return
	} else {
		// 角色跟着旧票走:游客刷新后还是游客,不会被刷新动作提权。
		role = roleOf(&authClaims{Role: rec.Role})
	}
	// 滑动续期:作废旧票再签新票(旋转),旧票泄漏重放即失效。
	_ = kv.DeleteSetting(refreshSettingKey(hashRefreshToken(c.Value)))
	rt, err := issueRefreshToken(kv, ver, role)
	if err != nil {
		writeErr(w, 500, "refresh token 生成失败: "+err.Error())
		return
	}
	access, err := signJWT(s.jwtKey, ver, role)
	if err != nil {
		writeErr(w, 500, "token 生成失败")
		return
	}
	setRefreshCookie(w, r, rt)
	writeJSON(w, 200, map[string]any{"token": access, "role": role})
}

// POST /api/auth/logout — 吊销当前 refresh token 并清 cookie。
// access token 是短寿命无状态凭证,前端自行丢弃即可。
func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	if kv := s.authSettings(); kv != nil {
		if c, err := r.Cookie(refreshCookieName); err == nil && c.Value != "" {
			_ = kv.DeleteSetting(refreshSettingKey(hashRefreshToken(c.Value)))
		}
	}
	clearRefreshCookie(w, r)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/auth/login — validates username/password and returns a JWT.
func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	// HARDENING E-1：同一 IP 连续失败会被锁定（见 auth_ratelimit.go）。
	ip, ok := s.guardLogin(w, r)
	if !ok {
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	var req struct {
		Username     string `json:"username"`
		Password     string `json:"password"`
		CaptchaToken string `json:"captcha_token"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, "请求格式错误")
		return
	}
	// 人机验证（Cap）：在查密码之前先核销一次性 token，挡住自动化爆破。
	// 未配置 ARTEX_CAP_* 时整段跳过，登录行为与旧版一致。
	if cfg := s.captchaConfig(); cfg.Enabled {
		token := strings.TrimSpace(req.CaptchaToken)
		if token == "" {
			writeErr(w, 400, "请先完成人机验证")
			return
		}
		if len(token) > 4096 {
			s.noteLoginFail(ip, "captcha-malformed")
			writeErr(w, 403, "人机验证失败，请重新完成验证")
			return
		}
		ok, detail, err := verifyCaptchaToken(r.Context(), token)
		if err != nil {
			log.Printf("[auth] 人机验证服务不可用: %v", err)
			writeErr(w, 503, "人机验证服务暂不可用，请稍后重试")
			return
		}
		if !ok {
			log.Printf("[auth] 人机验证未通过: %s", detail)
			s.noteLoginFail(ip, "captcha")
			writeErr(w, 403, "人机验证失败，请重新完成验证")
			return
		}
	}
	// 游客分支:独立密码,独立角色。没设游客密码就等于游客入口没开,
	// 不能让空密码登进来。
	if isGuestUsername(req.Username) {
		hash, ok, err := pg.GetSetting(authGuestPassKey)
		if err != nil {
			writeErr(w, 503, errDataSourceUnavailable)
			return
		}
		if !ok || hash == "" {
			writeErr(w, 403, "游客入口未开启")
			return
		}
		if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)); err != nil {
			s.noteLoginFail(ip, "guest-password")
			writeErr(w, 401, "用户名或密码错误")
			return
		}
		s.noteLoginOK(ip)
		s.issueSession(w, r, pg, roleGuest)
		return
	}
	// 用户名是硬编码的这两个：ARTEX 是现在对外用的名字，LAOWEI 是改名前的
	// 遗留别名，保留是为了旧 token / 旧部署不至于突然登不进。
	// 库里没有 users 表，用户名不落库；密码存在 settings 表的 authPassKey。
	if req.Username != "ARTEX" && req.Username != "LAOWEI" {
		s.noteLoginFail(ip, "bad-username")
		writeErr(w, 401, "用户名或密码错误")
		return
	}
	hash, ok, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, 503, errDataSourceUnavailable)
		return
	}
	if !ok || hash == "" {
		writeErr(w, 403, "密码未初始化，请先设置密码")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)); err != nil {
		s.noteLoginFail(ip, "bad-password")
		writeErr(w, 401, "用户名或密码错误")
		return
	}
	s.noteLoginOK(ip)
	s.issueSession(w, r, pg, roleAdmin)
}
