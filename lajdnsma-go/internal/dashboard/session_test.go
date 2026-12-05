// session_test.go 覆盖 auth.py/session.py 的签名令牌、Cookie 属性与登录端点。
package dashboard

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"lajdnsma-go/internal/config"
)

func TestSessionTTLSeconds(t *testing.T) {
	tests := []struct {
		name     string
		days     int
		remember bool
		want     int
	}{
		{name: "不记住我固定 12 小时", days: 30, remember: false, want: 12 * 3600},
		{name: "默认 30 天", days: 30, remember: true, want: 30 * 86400},
		{name: "自定义 7 天", days: 7, remember: true, want: 7 * 86400},
		{name: "0 天回退到 30 天", days: 0, remember: true, want: 30 * 86400},
		{name: "负数按 1 天处理", days: -3, remember: true, want: 86400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testSettings(t, func(s *config.Settings) { s.DashboardSessionTTLDays = tc.days })
			if got := SessionTTLSeconds(tc.remember); got != tc.want {
				t.Fatalf("SessionTTLSeconds(%v) = %d, want %d", tc.remember, got, tc.want)
			}
		})
	}
}

func TestIssueAndVerifySessionToken(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.WebPassword = "s3cret"
		s.DashboardSessionTTLDays = 30
	})

	token, ttl, err := IssueSessionToken(true)
	if err != nil {
		t.Fatalf("IssueSessionToken: %v", err)
	}
	if ttl != 30*86400 {
		t.Fatalf("ttl = %d", ttl)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 4 || parts[0] != sessionTokenPrefix {
		t.Fatalf("token 结构异常: %q", token)
	}
	if !VerifySessionToken(token) {
		t.Fatal("新签发的 token 应通过校验")
	}
	if !VerifyDashboardCredential(token) {
		t.Fatal("VerifyDashboardCredential 应接受会话 token")
	}
	if !VerifyDashboardCredential("s3cret") {
		t.Fatal("VerifyDashboardCredential 应接受管理密码")
	}

	// 篡改签名。
	if VerifySessionToken(token[:len(token)-1] + "0") {
		t.Fatal("篡改签名后不应通过")
	}
	// 结构错误。
	for _, bad := range []string{"", "hjs1", "hjs1.1.2", "hjs2.1.abcdefghijklmnop.abc", token + ".x"} {
		if VerifySessionToken(bad) {
			t.Fatalf("非法 token %q 不应通过", bad)
		}
	}
}

func TestVerifySessionTokenExpired(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "s3cret" })
	key, ok := sessionSigningKey()
	if !ok {
		t.Fatal("签名密钥应可用")
	}
	past := time.Now().Add(-time.Minute).Unix()
	nonce := "0123456789abcdef0123456789abcdef"
	payload := sessionTokenPrefix + "." + itoa(past) + "." + nonce
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(payload))
	token := payload + "." + hex.EncodeToString(mac.Sum(nil))

	if VerifySessionToken(token) {
		t.Fatal("过期 token 不应通过")
	}
}

func TestIssueSessionTokenWithoutPassword(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "" })
	_, _, err := IssueSessionToken(true)
	if err == nil {
		t.Fatal("未配置管理密码时应报错")
	}
	var apiErr *apiError
	if !asAPIError(err, &apiErr) || apiErr.status != http.StatusServiceUnavailable {
		t.Fatalf("err = %v, want 503", err)
	}
	if apiErr.detail != "管理密码未配置" {
		t.Fatalf("detail = %v", apiErr.detail)
	}
}

func TestLoginSetsCookie(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.WebPassword = "s3cret"
		s.DashboardSessionTTLDays = 30
	})
	h := newTestHandler()

	tests := []struct {
		name        string
		body        map[string]any
		wantStatus  int
		wantDetail  string
		wantMaxAge  bool
		wantRemain  bool
		wantHeaders bool
	}{
		{
			name:        "登录成功并记住我",
			body:        map[string]any{"password": "s3cret", "remember": true},
			wantStatus:  http.StatusOK,
			wantMaxAge:  true,
			wantRemain:  true,
			wantHeaders: true,
		},
		{
			name:       "登录成功但不记住我",
			body:       map[string]any{"password": "s3cret", "remember": false},
			wantStatus: http.StatusOK,
			wantRemain: false,
		},
		{
			name:       "密码错误",
			body:       map[string]any{"password": "nope"},
			wantStatus: http.StatusUnauthorized,
			wantDetail: "密码验证失败",
		},
		{
			name:       "缺少密码",
			body:       map[string]any{},
			wantStatus: http.StatusBadRequest,
			wantDetail: "请输入密码",
		},
		{
			name:       "remember 类型错误",
			body:       map[string]any{"password": "s3cret", "remember": "yes"},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：remember 应为布尔值",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if err := h.handleLogin(rec, reqWithJSONBody(t, tc.body)); err != nil {
				writeAPIFailure(rec, err)
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantDetail != "" {
				if got := detailOf(t, rec); got != tc.wantDetail {
					t.Fatalf("detail = %q, want %q", got, tc.wantDetail)
				}
				return
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q", got)
			}
			cookies := rec.Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("cookies = %d, want 1", len(cookies))
			}
			cookie := cookies[0]
			if cookie.Name != DashboardSessionCookie {
				t.Fatalf("cookie 名 = %q", cookie.Name)
			}
			if !cookie.HttpOnly {
				t.Fatal("cookie 必须 HttpOnly")
			}
			if cookie.SameSite != http.SameSiteLaxMode {
				t.Fatalf("SameSite = %v", cookie.SameSite)
			}
			if cookie.Path != "/" {
				t.Fatalf("Path = %q", cookie.Path)
			}
			if tc.wantMaxAge {
				if cookie.MaxAge <= 0 {
					t.Fatalf("Max-Age = %d, want > 0", cookie.MaxAge)
				}
			} else if cookie.MaxAge != 0 {
				t.Fatalf("不记住我时 Max-Age 应为 0，实际 %d", cookie.MaxAge)
			}
			payload := decodeJSON(t, rec)
			if payload["status"] != "success" {
				t.Fatalf("status 字段 = %v", payload["status"])
			}
			if payload["remember"] != tc.wantRemain {
				t.Fatalf("remember = %v", payload["remember"])
			}
			if !VerifySessionToken(payload["session_token"].(string)) {
				t.Fatal("返回的 session_token 应可校验")
			}
		})
	}
}

func TestLoginSecureCookieBehindProxy(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "s3cret" })
	h := newTestHandler()

	req := reqWithJSONBody(t, map[string]any{"password": "s3cret"})
	req.Header.Set("X-Forwarded-Proto", "https, http")
	rec := httptest.NewRecorder()
	if err := h.handleLogin(rec, req); err != nil {
		writeAPIFailure(rec, err)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("HTTPS 代理后应设置 Secure: %+v", cookies)
	}
}

func TestLogoutClearsCookie(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "s3cret" })
	h := newTestHandler()

	req := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	rec := httptest.NewRecorder()
	if err := h.handleLogout(rec, req); err != nil {
		writeAPIFailure(rec, err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies = %d", len(cookies))
	}
	if cookies[0].Name != DashboardSessionCookie || cookies[0].MaxAge >= 0 {
		t.Fatalf("登出应清空 cookie: %+v", cookies[0])
	}
	payload := decodeJSON(t, rec)
	if payload["status"] != "success" {
		t.Fatalf("payload = %v", payload)
	}
}

func TestSessionProbe(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.WebPassword = "s3cret"
		s.DashboardSessionTTLDays = 30
	})
	h := newTestHandler()
	token, _, err := IssueSessionToken(true)
	if err != nil {
		t.Fatalf("IssueSessionToken: %v", err)
	}

	cases := []struct {
		name   string
		cookie string
		want   bool
	}{
		{name: "有效 Cookie", cookie: token, want: true},
		{name: "无 Cookie", cookie: "", want: false},
		{name: "无效 Cookie", cookie: "hjs1.1.x.y", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: DashboardSessionCookie, Value: tc.cookie})
			}
			rec := httptest.NewRecorder()
			if err := h.handleSession(rec, req); err != nil {
				writeAPIFailure(rec, err)
			}
			payload := decodeJSON(t, rec)
			if payload["authenticated"] != tc.want {
				t.Fatalf("authenticated = %v, want %v", payload["authenticated"], tc.want)
			}
		})
	}
}

func TestCookieCredentialRejectsCrossSite(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "s3cret" })
	h := newTestHandler()
	token, _, err := IssueSessionToken(true)
	if err != nil {
		t.Fatalf("IssueSessionToken: %v", err)
	}

	next := h.RequireBodyPassword(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	// 同源：Cookie 可用。
	req := reqWithJSONBody(t, map[string]any{})
	req.AddCookie(&http.Cookie{Name: DashboardSessionCookie, Value: token})
	rec := httptest.NewRecorder()
	next(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("同源 Cookie 登录 status = %d (body=%s)", rec.Code, rec.Body.String())
	}

	// 跨站：拒绝。
	req = reqWithJSONBody(t, map[string]any{})
	req.AddCookie(&http.Cookie{Name: DashboardSessionCookie, Value: token})
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	next(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("跨站 status = %d, want 403", rec.Code)
	}
	if got := detailOf(t, rec); got != "跨站请求已被拒绝" {
		t.Fatalf("detail = %q", got)
	}

	// Origin 与 Host 不一致：拒绝。
	req = reqWithJSONBody(t, map[string]any{})
	req.AddCookie(&http.Cookie{Name: DashboardSessionCookie, Value: token})
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	next(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("异源 status = %d, want 403", rec.Code)
	}
}

func TestExpiredCookieSession(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "s3cret" })
	h := newTestHandler()

	next := h.RequireBodyPassword(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := reqWithJSONBody(t, map[string]any{})
	req.AddCookie(&http.Cookie{Name: DashboardSessionCookie, Value: "hjs1.1.x.y"})
	rec := httptest.NewRecorder()
	next(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if got := detailOf(t, rec); got != "会话已过期，请重新登录" {
		t.Fatalf("detail = %q", got)
	}
}
