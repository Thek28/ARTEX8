package server

// 登录人机验证（Cap — https://github.com/tiagozip/cap）。
//
// 独立部署的 capd 负责签发工作量证明质询、核销解答并签发一次性 token；
// 本服务只在 POST /api/auth/login 时把前端交回的 token 拿到 capd 的
// /<siteKey>/siteverify 核一次，核过才继续校验用户名密码。
//
// 配置只走环境变量（见 docker-compose 的 ARTEX_CAP_*）：
//   - ARTEX_CAP_VERIFY_URL     服务端到 capd 的 siteverify 地址（内网）
//   - ARTEX_CAP_SECRET         capd 给该站点密钥的 secret（只留在服务端）
//   - ARTEX_CAP_SITE_KEY       site key（公开，返回给登录页）
//   - ARTEX_CAP_API_ENDPOINT   登录页访问的质询入口前缀，如 /cap/<siteKey>/
// 四个都配置了才启用；任一缺失则整套逻辑不参与登录，行为与旧版一致。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// captchaPublicConfig 是可以下发给登录页的公开配置（不含 secret）。
type captchaPublicConfig struct {
	Enabled     bool   `json:"enabled"`
	SiteKey     string `json:"site_key"`
	APIEndpoint string `json:"api_endpoint"`
}

func captchaEnv() (verifyURL, secret, siteKey, endpoint string) {
	return strings.TrimSpace(os.Getenv("ARTEX_CAP_VERIFY_URL")),
		strings.TrimSpace(os.Getenv("ARTEX_CAP_SECRET")),
		strings.TrimSpace(os.Getenv("ARTEX_CAP_SITE_KEY")),
		strings.TrimSpace(os.Getenv("ARTEX_CAP_API_ENDPOINT"))
}

// captchaConfig 返回当前生效的人机验证配置。环境未配齐时 Enabled=false。
func (s *Server) captchaConfig() captchaPublicConfig {
	verifyURL, secret, siteKey, endpoint := captchaEnv()
	enabled := verifyURL != "" && secret != "" && siteKey != "" && endpoint != ""
	return captchaPublicConfig{Enabled: enabled, SiteKey: siteKey, APIEndpoint: endpoint}
}

var captchaHTTPClient = &http.Client{Timeout: 8 * time.Second}

// verifyCaptchaToken 把 widget 交回的 token 发给 capd 的 siteverify。
// 返回值：
//   - ok=true                 校验通过（token 已在 capd 侧一次性消费）
//   - ok=false, err=nil       业务性拒绝：token 缺失/已用/过期/签名不匹配
//   - err!=nil                验证服务本身不可用（网络错误、5xx、返回无法解析）
func verifyCaptchaToken(ctx context.Context, token string) (ok bool, detail string, err error) {
	verifyURL, secret, _, _ := captchaEnv()
	if verifyURL == "" || secret == "" {
		return false, "", fmt.Errorf("captcha is not configured")
	}
	body, mErr := json.Marshal(map[string]string{"secret": secret, "response": token})
	if mErr != nil {
		return false, "", mErr
	}
	req, rErr := http.NewRequestWithContext(ctx, http.MethodPost, verifyURL, bytes.NewReader(body))
	if rErr != nil {
		return false, "", rErr
	}
	req.Header.Set("Content-Type", "application/json")
	resp, dErr := captchaHTTPClient.Do(req)
	if dErr != nil {
		return false, "", dErr
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	var out struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
	}
	parseErr := json.Unmarshal(raw, &out)

	if resp.StatusCode == http.StatusOK && parseErr == nil && out.Success {
		return true, "", nil
	}
	// 5xx 或响应体不是预期的 JSON：按验证服务故障处理（登录返回 503，不消费失败次数）。
	if resp.StatusCode >= 500 || parseErr != nil {
		return false, strings.TrimSpace(string(raw)), fmt.Errorf("captcha upstream status=%d err=%v", resp.StatusCode, parseErr)
	}
	// 其余 4xx：token 无效/已用/过期，或站点密钥与 secret 不匹配——都按校验未通过处理。
	detail = strings.TrimSpace(out.Error)
	if detail == "" {
		detail = strings.TrimSpace(string(raw))
	}
	return false, fmt.Sprintf("status=%d %s", resp.StatusCode, detail), nil
}
