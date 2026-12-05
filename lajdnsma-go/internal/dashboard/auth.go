// auth.go 对应 app/api/dashboard/auth.py：面板端点的统一鉴权。
//
// 两种鉴权形态：
//   - GET 端点：Authorization: Bearer、?password= 或 HttpOnly 会话 Cookie；
//   - POST 端点：优先 JSON body 的 password 字段，省略时回退 Authorization
//     头或同源 HttpOnly 会话 Cookie（RequireBodyPassword）。
//
// 持久会话是无状态 HMAC-SHA256 签名令牌（绑定 WEB_PASSWORD + 过期时间），
// 无需服务端存储，服务重启仍有效，修改 WEB_PASSWORD 时自动失效。
package dashboard

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"lajdnsma-go/internal/auth"
	"lajdnsma-go/internal/config"
)

const (
	// DashboardSessionCookie 是面板会话 Cookie 名。
	DashboardSessionCookie = "hajimi_session"

	sessionTokenPrefix     = "hjs1"
	ephemeralSessionTTLSec = 12 * 3600
	// defaultSessionTTLDays 对应 Python 里 `or 30` 的默认值。
	defaultSessionTTLDays = 30
)

// sessionSigningKey 从当前 WebPassword 派生会话签名密钥（未配置时 fail-closed）。
func sessionSigningKey() ([]byte, bool) {
	secret := config.Get().WebPassword
	if secret == "" {
		return nil, false
	}
	sum := sha256.Sum256([]byte("hajimi-dashboard-session-v1:" + secret))
	return sum[:], true
}

// SessionTTLSeconds 返回会话有效期（秒）：不记住 12 小时，记住按天数。
func SessionTTLSeconds(remember bool) int {
	if !remember {
		return ephemeralSessionTTLSec
	}
	days := config.Get().DashboardSessionTTLDays
	// Python: max(1, int(DASHBOARD_SESSION_TTL_DAYS or 30)) —— 0 视为未配置。
	if days == 0 {
		days = defaultSessionTTLDays
	}
	if days < 1 {
		days = 1
	}
	return days * 86400
}

// IssueSessionToken 签发无状态面板会话令牌，返回 (token, ttl_seconds)。
func IssueSessionToken(remember bool) (string, int, error) {
	key, ok := sessionSigningKey()
	if !ok {
		return "", 0, httpError(http.StatusServiceUnavailable, "管理密码未配置")
	}
	ttl := SessionTTLSeconds(remember)
	expiresAt := time.Now().Unix() + int64(ttl)
	nonce := randomHex(16)
	payload := fmt.Sprintf("%s.%d.%s", sessionTokenPrefix, expiresAt, nonce)
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	return payload + "." + hex.EncodeToString(mac.Sum(nil)), ttl, nil
}

// VerifySessionToken 校验会话令牌（签名 + 过期时间，常量时间比对）。
func VerifySessionToken(token string) bool {
	if token == "" {
		return false
	}
	key, ok := sessionSigningKey()
	if !ok {
		return false
	}
	parts := strings.Split(token, ".")
	if len(parts) != 4 {
		return false
	}
	prefix, expiresRaw, nonce, signature := parts[0], parts[1], parts[2], parts[3]
	if prefix != sessionTokenPrefix || len(nonce) < 16 || len(signature) != 64 {
		return false
	}
	expiresAt, err := strconv.ParseInt(strings.TrimSpace(expiresRaw), 10, 64)
	if err != nil {
		return false
	}
	if expiresAt <= time.Now().Unix() {
		return false
	}
	payload := prefix + "." + expiresRaw + "." + nonce
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(payload))
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(signature), []byte(expected))
}

// VerifyDashboardCredential 接受管理密码或服务端签发的有效会话令牌。
func VerifyDashboardCredential(candidate string) bool {
	return auth.VerifyWebPassword(candidate) || VerifySessionToken(candidate)
}

// isSecureRequest 判断请求是否经由 HTTPS（含常见反向代理头）。
func isSecureRequest(r *http.Request) bool {
	if forwarded := r.Header.Get("x-forwarded-proto"); forwarded != "" {
		first := strings.ToLower(strings.TrimSpace(strings.SplitN(forwarded, ",", 2)[0]))
		if first == "https" {
			return true
		}
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.URL.Scheme, "https")
}

// verifySameOriginForCookiePost 对 Cookie 鉴权的写操作做基础同源校验，防御 CSRF。
func verifySameOriginForCookiePost(r *http.Request) bool {
	secFetchSite := strings.ToLower(strings.TrimSpace(r.Header.Get("sec-fetch-site")))
	if secFetchSite == "cross-site" {
		return false
	}
	origin := strings.TrimSpace(r.Header.Get("origin"))
	if origin != "" {
		if strings.EqualFold(origin, "null") {
			return false
		}
		parsed, err := url.Parse(origin)
		if err != nil {
			return false
		}
		originHost := strings.ToLower(parsed.Host)
		forwardedHost := strings.ToLower(strings.TrimSpace(strings.SplitN(r.Header.Get("x-forwarded-host"), ",", 2)[0]))
		expectedHost := forwardedHost
		if expectedHost == "" {
			expectedHost = strings.ToLower(strings.TrimSpace(r.Host))
		}
		if expectedHost == "" {
			expectedHost = strings.ToLower(r.URL.Host)
		}
		if expectedHost != "" && originHost != expectedHost {
			return false
		}
	}
	return true
}

// extractToken 从 Bearer 头或查询参数中提取面板口令。
func extractToken(authorization, password string) string {
	token := ""
	if authorization != "" {
		token = auth.ExtractBearerToken(authorization)
		if token == "" {
			token = authorization
		}
	}
	if token == "" && password != "" {
		token = password
	}
	return token
}

// extractRequestCredential 依次尝试 Bearer/查询参数与会话 Cookie。
func extractRequestCredential(r *http.Request, authorization, password string) string {
	token := extractToken(authorization, password)
	if token == "" && r != nil {
		if cookie, err := r.Cookie(DashboardSessionCookie); err == nil {
			token = cookie.Value
		}
	}
	return token
}

// hasValidDashboardSession 判断请求是否持有有效凭据。
func hasValidDashboardSession(r *http.Request, authorization string) bool {
	return VerifyDashboardCredential(extractRequestCredential(r, authorization, ""))
}

// requireDashboardToken 对应 require_dashboard_token（GET 端点鉴权）。
func (h *Handler) requireDashboardToken(r *http.Request) error {
	token := extractRequestCredential(r, r.Header.Get("Authorization"), r.URL.Query().Get("password"))
	if token == "" {
		return httpError(http.StatusUnauthorized, "Authentication required")
	}
	if !VerifyDashboardCredential(token) {
		return httpError(http.StatusUnauthorized, "Authentication failed")
	}
	return nil
}

// RequireBodyPassword 对应 require_body_password：校验 body.password，未传时
// 回退至 Authorization 头或同源会话 Cookie，通过后把 body 放进请求上下文。
//
// 供 router 复用的公开形态：dashboard 所有写接口都要求 body/query 里的
// password 字段。
func (h *Handler) RequireBodyPassword(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, raw, ok := readJSONObject(w, r)
		if !ok {
			return
		}
		password, present := body["password"]
		// Python: password is not None and password != "" —— null 与空字符串
		// 都视为"未提供"，其余类型（含 false/0）按字符串校验并报类型错误。
		needsPasswordCheck := false
		if present && password != nil {
			if text, isString := password.(string); !isString || text != "" {
				needsPasswordCheck = true
			}
		}
		if needsPasswordCheck {
			text, isString := password.(string)
			if !isString {
				writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": "密码参数类型错误：应为字符串"})
				return
			}
			if !VerifyDashboardCredential(text) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "密码错误"})
				return
			}
			next(w, r.WithContext(withBody(r, body, raw)))
			return
		}

		if authorization := r.Header.Get("Authorization"); authorization != "" {
			if !VerifyDashboardCredential(extractToken(authorization, "")) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "密码错误"})
				return
			}
			next(w, r.WithContext(withBody(r, body, raw)))
			return
		}

		if cookie, err := r.Cookie(DashboardSessionCookie); err == nil && cookie.Value != "" {
			if !VerifySessionToken(cookie.Value) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "会话已过期，请重新登录"})
				return
			}
			if !verifySameOriginForCookiePost(r) {
				writeJSON(w, http.StatusForbidden, map[string]any{"detail": "跨站请求已被拒绝"})
				return
			}
			next(w, r.WithContext(withBody(r, body, raw)))
			return
		}

		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "缺少密码参数"})
	}
}

// setSessionCookie 写入 HttpOnly 会话 Cookie（remember=false 时不带 Max-Age）。
func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, ttl int, remember bool) {
	cookie := &http.Cookie{
		Name:     DashboardSessionCookie,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	}
	if remember {
		cookie.MaxAge = ttl
	}
	http.SetCookie(w, cookie)
}

// clearSessionCookie 立即清除浏览器端会话 Cookie。
func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     DashboardSessionCookie,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   isSecureRequest(r),
	})
}

// randomHex 生成 n 字节的随机十六进制串（Python: secrets.token_hex(n)）。
func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 失败时退回时间派生的确定性值，保持令牌格式合法。
		return hex.EncodeToString([]byte(fmt.Sprintf("%016x%016x", time.Now().UnixNano(), n)))
	}
	return hex.EncodeToString(buf)
}
