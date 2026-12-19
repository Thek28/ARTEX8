package server

// kb_share.go — 知识库分享 token。
//
// 为什么需要它：知识源同步原来要求对方填「你的登录 JWT」才能拉 /api/kb/export。
// 但那等于把自己整个账号交出去 —— 对方拿这个 token 能建任务、改配置、看所有资产。
// 为了分享 650 条 POC 付出这个代价明显不对。
//
// 这里的分享 token 是专门造的一条窄通道：
//   · 只能 GET /api/kb/export（其它路径一律 401）
//   · 有独立有效期，可随时撤销
//   · 存的是哈希，明文只在生成那一刻返回一次（跟 API key 一个路数）
//
// 一次生成、长期可用，对方配成「知识源」后点同步就能增量更新，
// 不需要每次找你要 zip。

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	// settingKBShareTokens 存分享 token 清单（JSON 数组）。
	settingKBShareTokens = "kb_share_tokens"

	// kbShareTokenPrefix 让用户一眼认出这是知识库分享用的 token。
	kbShareTokenPrefix = "kbshare_"

	// kbShareTokenBytes 是随机部分的字节数（32 字节 → 43 字符 base64url）。
	kbShareTokenBytes = 32
)

// kbShareToken 是一条分享凭据。明文不落库，只存 sha256。
type kbShareToken struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Hash      string `json:"hash"` // sha256(明文) 的 hex
	CreatedAt string `json:"created_at"`
	// ExpiresAt 为空表示永不过期。建议设一个，减少长期暴露面。
	ExpiresAt string `json:"expires_at,omitempty"`
	// LastUsedAt 记录最近一次被用来导出，便于判断要不要撤销。
	LastUsedAt string `json:"last_used_at,omitempty"`
	Revoked    bool   `json:"revoked,omitempty"`
}

func (s *Server) loadKBShareTokens() []kbShareToken {
	raw, _, _ := s.m.pg.GetSetting(settingKBShareTokens)
	if strings.TrimSpace(raw) == "" {
		return []kbShareToken{}
	}
	var out []kbShareToken
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return []kbShareToken{}
	}
	return out
}

func (s *Server) saveKBShareTokens(list []kbShareToken) error {
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	return s.m.pg.SetSetting(settingKBShareTokens, string(b))
}

func hashKBShareToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(sum[:])
}

// kbShareTokenList GET /api/kb/share-tokens —— 列出（不含明文，也不含哈希）。
func (s *Server) kbShareTokenList(w http.ResponseWriter, r *http.Request) {
	list := s.loadKBShareTokens()
	out := make([]map[string]any, 0, len(list))
	for _, t := range list {
		out = append(out, map[string]any{
			"id":           t.ID,
			"name":         t.Name,
			"created_at":   t.CreatedAt,
			"expires_at":   t.ExpiresAt,
			"last_used_at": t.LastUsedAt,
			"revoked":      t.Revoked,
		})
	}
	writeJSON(w, 200, map[string]any{"tokens": out})
}

// kbShareTokenCreate POST /api/kb/share-tokens —— 生成一个（明文只返回这一次）。
func (s *Server) kbShareTokenCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		// TTLMinutes 优先。分享 token 是临时凭据 —— 给对方同步一次就够，
		// 没有理由默认活 30 天。默认 1 小时。
		TTLMinutes int `json:"ttl_minutes"`
		// TTLDays 保留兼容旧调用；TTLMinutes 给了就忽略它。
		TTLDays int `json:"ttl_days"`
	}
	_ = decode(r, &req)

	ttl := time.Duration(0)
	switch {
	case req.TTLMinutes > 0:
		ttl = time.Duration(req.TTLMinutes) * time.Minute
	case req.TTLMinutes < 0:
		// 显式传负数 = 永不过期（-1）
		ttl = 0
	case req.TTLDays > 0:
		ttl = time.Duration(req.TTLDays) * 24 * time.Hour
	default:
		// 两个都没传：默认 1 小时
		ttl = time.Hour
	}

	buf := make([]byte, kbShareTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		writeErr(w, 500, "生成随机数失败: "+err.Error())
		return
	}
	plain := kbShareTokenPrefix + base64.RawURLEncoding.EncodeToString(buf)

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "分享给 " + time.Now().Format("01-02 15:04")
	}
	now := time.Now()
	t := kbShareToken{
		ID:        "kbst-" + now.Format("20060102150405"),
		Name:      name,
		Hash:      hashKBShareToken(plain),
		CreatedAt: now.Format(time.RFC3339),
	}
	if ttl > 0 {
		t.ExpiresAt = now.Add(ttl).Format(time.RFC3339)
	} // ttl == 0 表示永不过期

	list := s.loadKBShareTokens()
	list = append(list, t)
	if err := s.saveKBShareTokens(list); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	// 明文只在这里出现一次
	writeJSON(w, 200, map[string]any{
		"ok":         true,
		"id":         t.ID,
		"name":       t.Name,
		"token":      plain,
		"created_at": t.CreatedAt,
		"expires_at": t.ExpiresAt,
		"export_url": "/api/kb/export?download=0&content=1",
		"hint":       "把这条 token 给对方，让他在「知识源」里填本机地址 + 这个 token",
	})
}

// kbShareTokenRevoke POST /api/kb/share-tokens/{id}/revoke —— 撤销。
func (s *Server) kbShareTokenRevoke(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	list := s.loadKBShareTokens()
	found := false
	for i := range list {
		if list[i].ID == id {
			list[i].Revoked = true
			found = true
			break
		}
	}
	if !found {
		writeErr(w, 404, "找不到这条 token")
		return
	}
	if err := s.saveKBShareTokens(list); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// kbShareTokenDelete DELETE /api/kb/share-tokens/{id} —— 彻底删掉。
func (s *Server) kbShareTokenDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	list := s.loadKBShareTokens()
	next := make([]kbShareToken, 0, len(list))
	found := false
	for _, t := range list {
		if t.ID == id {
			found = true
			continue
		}
		next = append(next, t)
	}
	if !found {
		writeErr(w, 404, "找不到这条 token")
		return
	}
	if err := s.saveKBShareTokens(next); err != nil {
		writeErr(w, 500, "保存失败: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// matchKBShareToken 判断一个 Bearer 值是不是有效的分享 token。
// 命中时顺手记 last_used_at（一天只写一次，避免每次导出都写 settings）。
func (s *Server) matchKBShareToken(plain string) bool {
	if !strings.HasPrefix(plain, kbShareTokenPrefix) {
		return false
	}
	sum := hashKBShareToken(plain)
	list := s.loadKBShareTokens()
	now := time.Now()
	hit := -1
	for i := range list {
		t := &list[i]
		if t.Revoked {
			continue
		}
		if t.ExpiresAt != "" {
			if exp, err := time.Parse(time.RFC3339, t.ExpiresAt); err == nil && now.After(exp) {
				continue
			}
		}
		if subtle.ConstantTimeCompare([]byte(t.Hash), []byte(sum)) == 1 {
			hit = i
			break
		}
	}
	if hit < 0 {
		return false
	}
	// last_used_at 一天只更新一次
	if lu := list[hit].LastUsedAt; lu == "" || !sameDay(lu, now) {
		list[hit].LastUsedAt = now.Format(time.RFC3339)
		_ = s.saveKBShareTokens(list)
	}
	return true
}

func sameDay(rfc3339 string, now time.Time) bool {
	t, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		return false
	}
	y1, m1, d1 := t.Date()
	y2, m2, d2 := now.Date()
	return y1 == y2 && m1 == m2 && d1 == d2
}

// kbShareTokensSortedForDebug 只在测试里用，保证输出稳定顺序。
func kbShareTokensSortedForDebug(list []kbShareToken) []kbShareToken {
	out := append([]kbShareToken{}, list...)
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
