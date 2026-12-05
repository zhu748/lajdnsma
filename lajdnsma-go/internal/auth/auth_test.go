package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"lajdnsma-go/internal/config"
)

// withSettings 临时替换全局配置，测试结束后恢复。
func withSettings(t *testing.T, s *config.Settings) {
	t.Helper()
	old := config.Get()
	config.Set(s)
	t.Cleanup(func() { config.Set(old) })
}

func TestPasswordMatches(t *testing.T) {
	cases := []struct {
		name      string
		candidate string
		expected  string
		want      bool
	}{
		{"both empty", "", "", false},
		{"empty candidate", "", "secret", false},
		{"empty expected", "secret", "", false},
		{"equal", "secret", "secret", true},
		{"wrong", "secret", "secreT", false},
		{"prefix only", "secret-extra", "secret", false},
		{"truncated", "secre", "secret", false},
		{"same length different bytes", "aaaaaa", "bbbbbb", false},
		{"unicode equal", "密码-测试", "密码-测试", true},
		{"unicode different", "密码-测试", "密码-测X", false},
		{"whitespace is significant", " secret", "secret", false},
		{"long equal", "0123456789abcdef0123456789abcdef", "0123456789abcdef0123456789abcdef", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := PasswordMatches(tc.candidate, tc.expected); got != tc.want {
				t.Fatalf("PasswordMatches(%q, %q) = %v，期望 %v", tc.candidate, tc.expected, got, tc.want)
			}
		})
	}
}

// TestPasswordMatchesConstantTimePath 校验比较耗时不随“第几个字节不同”变化。
// subtle.ConstantTimeCompare 会遍历全部字节；若退化成逐字节早退，末字节不同的
// 用例会比首字节不同的用例慢上千倍。
func TestPasswordMatchesConstantTimePath(t *testing.T) {
	const n = 4096
	base := strings.Repeat("a", n)
	firstDiff := "b" + base[1:]
	lastDiff := base[:n-1] + "b"

	measure := func(candidate string) time.Duration {
		start := time.Now()
		for i := 0; i < 2000; i++ {
			if PasswordMatches(candidate, base) {
				t.Fatal("不应匹配")
			}
		}
		return time.Since(start)
	}
	// 预热，避免首次调用的调度抖动影响比值。
	measure(firstDiff)
	first := measure(firstDiff)
	last := measure(lastDiff)

	ratio := float64(last) / float64(first)
	if ratio < 0.2 || ratio > 8 {
		t.Fatalf("首字节不同耗时 %v，末字节不同耗时 %v（比值 %.2f），疑似非恒定时间比较", first, last, ratio)
	}
}

func TestExtractBearerToken(t *testing.T) {
	cases := []struct {
		name          string
		authorization string
		want          string
	}{
		{"standard", "Bearer abc123", "abc123"},
		{"lowercase scheme", "bearer abc123", "abc123"},
		{"uppercase scheme", "BEARER abc123", "abc123"},
		{"mixed case scheme", "BeArEr abc123", "abc123"},
		{"multiple spaces after scheme", "Bearer   abc123", "abc123"},
		{"leading space breaks scheme", "  Bearer abc123", ""},
		{"token with inner space kept", "Bearer a b", "a b"},
		{"missing scheme", "abc123", ""},
		{"wrong scheme", "Basic abc123", ""},
		{"empty", "", ""},
		{"scheme only", "Bearer", ""},
		{"scheme with empty token", "Bearer   ", ""},
		{"basic with token", "Basic dXNlcjpwYXNz", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractBearerToken(tc.authorization); got != tc.want {
				t.Fatalf("ExtractBearerToken(%q) = %q，期望 %q", tc.authorization, got, tc.want)
			}
		})
	}
}

func TestAPIKeyFromRequestPriority(t *testing.T) {
	cases := []struct {
		name    string
		url     string
		headers map[string]string
		want    string
	}{
		{
			name: "x-api-key wins over everything",
			url:  "/v1?key=from-query",
			headers: map[string]string{
				"x-api-key":      "from-x-api-key",
				"x-goog-api-key": "from-goog",
				"Authorization":  "Bearer from-bearer",
			},
			want: "from-x-api-key",
		},
		{
			name: "x-goog-api-key beats query and bearer",
			url:  "/v1?key=from-query",
			headers: map[string]string{
				"x-goog-api-key": "from-goog",
				"Authorization":  "Bearer from-bearer",
			},
			want: "from-goog",
		},
		{
			name:    "query key beats bearer",
			url:     "/v1?key=from-query",
			headers: map[string]string{"Authorization": "Bearer from-bearer"},
			want:    "from-query",
		},
		{
			name:    "bearer fallback",
			url:     "/v1",
			headers: map[string]string{"Authorization": "Bearer from-bearer"},
			want:    "from-bearer",
		},
		{
			name:    "lowercase bearer fallback",
			url:     "/v1",
			headers: map[string]string{"Authorization": "bearer from-bearer"},
			want:    "from-bearer",
		},
		{
			name:    "empty header does not shadow lower priority",
			url:     "/v1?key=from-query",
			headers: map[string]string{"x-api-key": "", "x-goog-api-key": ""},
			want:    "from-query",
		},
		{
			name: "nothing provided",
			url:  "/v1",
			want: "",
		},
		{
			name:    "bearer with wrong scheme ignored",
			url:     "/v1",
			headers: map[string]string{"Authorization": "Basic dXNlcjpwYXNz"},
			want:    "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.url, nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := APIKeyFromRequest(r); got != tc.want {
				t.Fatalf("APIKeyFromRequest() = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// PUBLIC_MODE 不豁免鉴权（与 Python custom_verify_password 一致，该开关
// 只影响请求合并与保活策略）。凭据不匹配时即便 PUBLIC_MODE 也要拒绝。
func TestVerifyPasswordPublicModeStillRequiresCredentials(t *testing.T) {
	withSettings(t, &config.Settings{PublicMode: true, Password: "s3cret"})

	cases := []struct {
		name    string
		url     string
		headers map[string]string
	}{
		{"no credentials at all", "/v1/models", nil},
		{"wrong password", "/v1/models", map[string]string{"x-api-key": "nope"}},
		{"wrong bearer", "/v1/models", map[string]string{"Authorization": "Bearer nope"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.url, nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if VerifyPassword(r) {
				t.Fatal("PUBLIC_MODE 不应豁免鉴权")
			}
		})
	}
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	r.Header.Set("Authorization", "Bearer s3cret")
	if !VerifyPassword(r) {
		t.Fatal("正确凭据应通过")
	}
}

func TestVerifyPasswordProtectedMode(t *testing.T) {
	withSettings(t, &config.Settings{PublicMode: false, Password: "s3cret"})

	cases := []struct {
		name    string
		url     string
		headers map[string]string
		want    bool
	}{
		{"correct via x-api-key", "/v1/models", map[string]string{"x-api-key": "s3cret"}, true},
		{"correct via x-goog-api-key", "/v1/models", map[string]string{"x-goog-api-key": "s3cret"}, true},
		{"correct via query", "/v1/models?key=s3cret", nil, true},
		{"correct via bearer", "/v1/models", map[string]string{"Authorization": "Bearer s3cret"}, true},
		{"wrong via x-api-key", "/v1/models", map[string]string{"x-api-key": "wrong"}, false},
		{"no credentials", "/v1/models", nil, false},
		{"empty password field never matches", "/v1/models", map[string]string{"x-api-key": ""}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, tc.url, nil)
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := VerifyPassword(r); got != tc.want {
				t.Fatalf("VerifyPassword() = %v，期望 %v", got, tc.want)
			}
		})
	}
}

func TestVerifyPasswordEmptyConfiguredPasswordRejectsAll(t *testing.T) {
	withSettings(t, &config.Settings{PublicMode: false, Password: ""})
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	r.Header.Set("x-api-key", "")
	if VerifyPassword(r) {
		t.Fatal("未配置密码时不应放行空凭据")
	}
	r2 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	r2.Header.Set("x-api-key", "anything")
	if VerifyPassword(r2) {
		t.Fatal("未配置密码时不应匹配任意凭据")
	}
}

func TestVerifyWebPassword(t *testing.T) {
	withSettings(t, &config.Settings{WebPassword: "panel-pw"})
	cases := []struct {
		name      string
		candidate string
		want      bool
	}{
		{"correct", "panel-pw", true},
		{"wrong", "panel-pW", false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := VerifyWebPassword(tc.candidate); got != tc.want {
				t.Fatalf("VerifyWebPassword(%q) = %v，期望 %v", tc.candidate, got, tc.want)
			}
		})
	}
}
