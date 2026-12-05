// session.go 对应 app/api/dashboard/session.py：面板持久登录会话端点
// （登录签发 HttpOnly Cookie / 退出清理 / 会话状态探测）。
package dashboard

import (
	"net/http"

	"lajdnsma-go/internal/auth"
)

// handleLogin 对应 POST /auth/login：校验管理密码并签发 HttpOnly 持久会话 Cookie。
func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) error {
	body, _, ok := readJSONObject(w, r)
	if !ok {
		return nil
	}
	password, present := body["password"]
	// Python: `if not password` —— 缺失、null、空字符串都算"没填"。
	if !present || !pyTruthy(password) {
		return httpError(http.StatusBadRequest, "请输入密码")
	}
	text, isString := password.(string)
	if !isString {
		return httpError(http.StatusUnprocessableEntity, "密码参数类型错误：应为字符串")
	}
	remember := true
	if raw, present := body["remember"]; present {
		flag, isBool := raw.(bool)
		if !isBool {
			return httpError(http.StatusUnprocessableEntity, "参数类型错误：remember 应为布尔值")
		}
		remember = flag
	}
	if !auth.VerifyWebPassword(text) {
		return httpError(http.StatusUnauthorized, "密码验证失败")
	}

	token, ttl, err := IssueSessionToken(remember)
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	setSessionCookie(w, r, token, ttl, remember)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"remember":   remember,
		"expires_in": ttl,
		// 仅作 Cookie 被第三方 iframe 拦截时的客户端回退凭据（限时签名令牌）。
		"session_token": token,
	})
	return nil
}

// handleLogout 对应 POST /auth/logout：注销面板会话，立即清除 Cookie。
func (h *Handler) handleLogout(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"status": "success"})
	return nil
}

// handleSession 对应 GET /auth/session：探测当前请求是否持有有效面板会话。
func (h *Handler) handleSession(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": hasValidDashboardSession(r, r.Header.Get("Authorization")),
	})
	return nil
}
