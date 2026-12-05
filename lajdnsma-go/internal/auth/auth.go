// Package auth 对应 app/utils/auth.py。
package auth

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"lajdnsma-go/internal/config"
)

// PasswordMatches 常量时间比较；任一为空则不匹配。
func PasswordMatches(candidate, expected string) bool {
	if candidate == "" || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

// ExtractBearerToken 解析 "Bearer xxx"。
func ExtractBearerToken(authorization string) string {
	parts := strings.SplitN(authorization, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(strings.TrimSpace(parts[0]), "bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// APIKeyFromRequest 按优先级取客户端提供的密钥：x-api-key > x-goog-api-key > ?key > Bearer。
func APIKeyFromRequest(r *http.Request) string {
	if v := r.Header.Get("x-api-key"); v != "" {
		return v
	}
	if v := r.Header.Get("x-goog-api-key"); v != "" {
		return v
	}
	if v := r.URL.Query().Get("key"); v != "" {
		return v
	}
	if v := ExtractBearerToken(r.Header.Get("Authorization")); v != "" {
		return v
	}
	return ""
}

// VerifyPassword 校验请求凭据。PUBLIC_MODE 在 Python 侧（app/utils/auth.py
// custom_verify_password）并不豁免鉴权，只影响请求合并与保活策略，
// 因此这里同样始终比较密码。
func VerifyPassword(r *http.Request) bool {
	s := config.Get()
	return PasswordMatches(APIKeyFromRequest(r), s.Password)
}

// VerifyWebPassword 校验面板密码。
func VerifyWebPassword(candidate string) bool {
	return config.Get().WebPasswordMatches(candidate)
}
