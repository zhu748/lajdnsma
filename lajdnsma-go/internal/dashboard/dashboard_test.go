// dashboard_test.go 覆盖路由挂载、写接口密码校验与公共 JSON 形状。
package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/keypool"
)

// testSettings 在测试期间替换全局配置，结束后恢复。
func testSettings(t *testing.T, mutate func(*config.Settings)) {
	t.Helper()
	previous := config.Get()
	next := previous.Clone()
	mutate(next)
	config.Set(next)
	t.Cleanup(func() { config.Set(previous) })
}

// newTestHandler 构造一个不访问网络的 Handler。
func newTestHandler() *Handler {
	return New(Deps{
		Keys: keypool.New(),
		RefreshModels: func(_ context.Context, _ []string) error {
			return errors.New("stub: 离线测试")
		},
	})
}

// doJSON 发起一次带 JSON body 的请求。
func doJSON(t *testing.T, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = strings.NewReader(string(raw))
	}
	req := httptest.NewRequest(method, target, reader)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// newRecorder 返回一个空的响应记录器。
func newRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

// reqWithJSONBody 构造一个带 JSON body 的请求（不经过 mux）。
func reqWithJSONBody(t *testing.T, body map[string]any) *http.Request {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	return req
}

// asAPIError 是 errors.As 的测试用简写。
func asAPIError(err error, target **apiError) bool { return errors.As(err, target) }

// itoa 是 strconv.FormatInt 的简写。
func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// decodeJSON 把响应体解析为通用对象。
func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return payload
}

// detailOf 取出 {"detail": "..."} 里的字符串。
func detailOf(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	payload := decodeJSON(t, rec)
	detail, _ := payload["detail"].(string)
	return detail
}

func TestRequireBodyPassword(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "s3cret" })
	h := newTestHandler()

	called := false
	next := h.RequireBodyPassword(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if bodyFrom(r) == nil {
			t.Fatal("body 未注入上下文")
		}
		w.WriteHeader(http.StatusOK)
	})
	mux := http.NewServeMux()
	mux.Handle("POST /probe", next)

	tests := []struct {
		name       string
		body       string
		wantStatus int
		wantDetail string
		wantCalled bool
	}{
		{name: "空请求体", body: "", wantStatus: 422},
		{name: "密码错误", body: `{"password":"nope"}`, wantStatus: 401, wantDetail: "密码错误"},
		{name: "缺少密码", body: `{}`, wantStatus: 400, wantDetail: "缺少密码参数"},
		{name: "密码类型错误", body: `{"password":123}`, wantStatus: 422, wantDetail: "密码参数类型错误：应为字符串"},
		{name: "密码正确", body: `{"password":"s3cret"}`, wantStatus: 200, wantCalled: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			req := httptest.NewRequest(http.MethodPost, "/probe", strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantDetail != "" && detailOf(t, rec) != tc.wantDetail {
				t.Fatalf("detail = %q, want %q", detailOf(t, rec), tc.wantDetail)
			}
			if called != tc.wantCalled {
				t.Fatalf("handler called = %v, want %v", called, tc.wantCalled)
			}
		})
	}
}

func TestRegisterRoutes(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.WebPassword = "s3cret" })
	h := newTestHandler()
	mux := http.NewServeMux()
	h.Register(mux)

	// 未带凭据的 GET 必须是 401 Authentication required。
	req := httptest.NewRequest(http.MethodGet, "/api/dashboard-data", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/dashboard-data status = %d, want 401", rec.Code)
	}
	if got := detailOf(t, rec); got != "Authentication required" {
		t.Fatalf("detail = %q", got)
	}

	// 写接口在缺少密码时拒绝（400 缺少密码参数）。
	rec = doJSON(t, mux, http.MethodPost, "/api/update-config", map[string]any{"key": "max_retry_num"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/update-config status = %d, want 400", rec.Code)
	}

	// 全部 23 条路由都应已注册（重复注册会 panic，这里只看是否命中非 404）。
	routes := []struct{ method, path string }{
		{http.MethodPost, "/api/test-api-keys"},
		{http.MethodGet, "/api/test-api-keys/progress"},
		{http.MethodPost, "/api/clear-invalid-api-keys"},
		{http.MethodPost, "/api/export-valid-api-keys"},
		{http.MethodPost, "/api/api-key-detail"},
		{http.MethodPost, "/api/api-key-enable"},
		{http.MethodPost, "/api/update-config"},
		{http.MethodGet, "/api/debug/records"},
		{http.MethodGet, "/api/debug/records/abc/download"},
		{http.MethodGet, "/api/debug/download-all"},
		{http.MethodPost, "/api/debug/clear"},
		{http.MethodPost, "/api/debug/delete"},
		{http.MethodGet, "/api/deploy-info"},
		{http.MethodPost, "/api/update-responses-model-mapping"},
		{http.MethodPost, "/api/update-claude-model-mapping"},
		{http.MethodPost, "/api/auth/login"},
		{http.MethodPost, "/api/auth/logout"},
		{http.MethodGet, "/api/auth/session"},
		{http.MethodGet, "/api/dashboard-data"},
		{http.MethodPost, "/api/reset-stats"},
		{http.MethodPost, "/api/clear-logs"},
		{http.MethodGet, "/api/runtime-data"},
		{http.MethodGet, "/api/logs"},
	}
	for _, route := range routes {
		rec = doJSON(t, mux, route.method, route.path, nil)
		if rec.Code == http.StatusNotFound {
			t.Fatalf("%s %s 未注册", route.method, route.path)
		}
	}
}

func TestPythonValueHelpers(t *testing.T) {
	if got := pyBool(true); got != "True" {
		t.Fatalf("pyBool(true) = %q", got)
	}
	if got := pyBool(false); got != "False" {
		t.Fatalf("pyBool(false) = %q", got)
	}
	if got := pyFloat(1.0); got != "1.0" {
		t.Fatalf("pyFloat(1.0) = %q", got)
	}
	if got := pyFloat(0.25); got != "0.25" {
		t.Fatalf("pyFloat(0.25) = %q", got)
	}
	if got := pyStr(nil); got != "None" {
		t.Fatalf("pyStr(nil) = %q", got)
	}
	if got := formatMessage("共 {count} 个", "count", "3"); got != "共 3 个" {
		t.Fatalf("formatMessage = %q", got)
	}
}
