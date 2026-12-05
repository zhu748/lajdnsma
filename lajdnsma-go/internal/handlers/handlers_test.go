package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/keypool"
)

// fakeRuntime 用于隔离编排层，验证 HTTP 入口层的鉴权、解析与错误映射。
type fakeRuntime struct {
	allowUA bool
	got     *core.Request
	resp    *Result
}

func (f *fakeRuntime) VerifyUserAgent(*http.Request) bool { return f.allowUA }

func (f *fakeRuntime) HandleAistudioChat(_ context.Context, req *core.Request, _ *http.Request) (*Result, error) {
	f.got = req
	if f.resp != nil {
		return f.resp, nil
	}
	return &Result{StatusCode: http.StatusOK, ContentType: "application/json", Body: []byte(`{"ok":true}`)}, nil
}

func (f *fakeRuntime) HandleVertexChat(_ context.Context, req *core.Request, _ *http.Request) (*Result, error) {
	f.got = req
	return &Result{StatusCode: http.StatusOK, ContentType: "application/json", Body: []byte(`{"vertex":true}`)}, nil
}

func (f *fakeRuntime) HandleResponsesRequest(_ context.Context, _ map[string]any, _ *http.Request) (*Result, error) {
	return &Result{StatusCode: http.StatusOK, ContentType: "application/json", Body: []byte(`{"responses":true}`)}, nil
}

func (f *fakeRuntime) HandleClaudeMessagesRequest(_ context.Context, _ map[string]any, _ *http.Request) (*Result, error) {
	return &Result{StatusCode: http.StatusOK, ContentType: "application/json", Body: []byte(`{"claude":true}`)}, nil
}

func newTestHandler(t *testing.T, rt *fakeRuntime) *Handler {
	t.Helper()
	s := config.Get()
	s.Password = "secret"
	s.PublicMode = false
	s.WhitelistModels = nil
	s.BlockedModels = nil
	pool := keypool.New()
	return New(Deps{
		Config:  func() *config.Settings { return s },
		Keys:    pool,
		Runtime: rt,
	})
}

func doRequest(h http.HandlerFunc, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestChatCompletionsRequiresPassword(t *testing.T) {
	rt := &fakeRuntime{allowUA: true}
	h := newTestHandler(t, rt)
	body := `{"model":"gemini-2.0-flash","messages":[{"role":"user","content":"hi"}]}`

	rec := doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions", body, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	var payload map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if payload["detail"] != "Unauthorized: Invalid token" {
		t.Fatalf("detail = %v", payload["detail"])
	}

	rec = doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions", body, map[string]string{"Authorization": "Bearer secret"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	if rt.got == nil || rt.got.Model != "gemini-2.0-flash" {
		t.Fatalf("request not parsed: %+v", rt.got)
	}
}

func TestChatCompletionsRejectsUnknownUserAgent(t *testing.T) {
	rt := &fakeRuntime{allowUA: false}
	h := newTestHandler(t, rt)
	body := `{"model":"m","messages":[]}`
	rec := doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions", body, map[string]string{"Authorization": "Bearer secret"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestChatCompletionsValidation(t *testing.T) {
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	rec := doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions", `{"messages":[]}`,
		map[string]string{"Authorization": "Bearer secret"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}
	var payload struct {
		Detail []map[string]any `json:"detail"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if len(payload.Detail) != 1 || payload.Detail[0]["type"] != "missing" {
		t.Fatalf("detail = %+v", payload.Detail)
	}
}

func TestGeminiGeneratePathParsing(t *testing.T) {
	rt := &fakeRuntime{allowUA: true}
	h := newTestHandler(t, rt)
	auth := map[string]string{"Authorization": "Bearer secret"}

	req := httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.0-flash:generateContent", strings.NewReader(`{"contents":[]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.SetPathValue("api_version", "v1beta")
	req.SetPathValue("model_and_responseType", "gemini-2.0-flash:generateContent")
	rec := httptest.NewRecorder()
	h.GeminiGenerate(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body.String())
	}
	if rt.got == nil || !rt.got.IsGemini() || rt.got.Model != "gemini-2.0-flash" || rt.got.Stream {
		t.Fatalf("gemini request = %+v", rt.got)
	}

	// 版本非法
	req = httptest.NewRequest(http.MethodPost, "/v2/models/m:generateContent", strings.NewReader(`{"contents":[]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.SetPathValue("api_version", "v2")
	req.SetPathValue("model_and_responseType", "m:generateContent")
	rec = httptest.NewRecorder()
	h.GeminiGenerate(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "无效的 Gemini API 版本") {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}

	// 动作非法
	req = httptest.NewRequest(http.MethodPost, "/v1beta/models/m:countTokens", strings.NewReader(`{"contents":[]}`))
	req.Header.Set("Authorization", "Bearer secret")
	req.SetPathValue("api_version", "v1beta")
	req.SetPathValue("model_and_responseType", "m:countTokens")
	rec = httptest.NewRecorder()
	h.GeminiGenerate(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "无效的请求路径") {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}

	// models/ 前缀会被去掉
	model, action, ok := splitModelAction("models/gemini-2.5-pro:streamGenerateContent")
	if !ok || model != "gemini-2.5-pro" || action != "streamGenerateContent" {
		t.Fatalf("split = %q %q %v", model, action, ok)
	}
	_ = auth
}

func TestModelsListShapes(t *testing.T) {
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	available := []string{"gemini-2.0-flash", "gemini-2.5-pro", "text-embedding-004"}

	payload := BuildAistudioModelList(available, nil, []string{"text-embedding-004"})
	data, _ := payload["data"].([]map[string]any)
	if len(data) != 2 {
		t.Fatalf("len(data) = %d", len(data))
	}
	if data[0]["created"] != 1678888888 || data[0]["owned_by"] != "organization-owner" {
		t.Fatalf("entry = %+v", data[0])
	}

	whitelisted := BuildAistudioModelList(available, []string{"gemini-2.5-pro"}, nil)
	data, _ = whitelisted["data"].([]map[string]any)
	if len(data) != 1 || data[0]["id"] != "gemini-2.5-pro" {
		t.Fatalf("whitelist filter = %+v", data)
	}

	claude := buildClaudeModelList(available, nil, nil, map[string]any{"claude-3-5-sonnet": "gemini-2.5-pro", "wild*": "gemini-2.0-flash"}, nil, "")
	cdata, _ := claude["data"].([]map[string]any)
	if len(cdata) != 1 || cdata[0]["id"] != "claude-3-5-sonnet" || cdata[0]["type"] != "model" {
		t.Fatalf("claude list = %+v", cdata)
	}
	if claude["has_more"] != false || claude["first_id"] != "claude-3-5-sonnet" {
		t.Fatalf("claude payload = %+v", claude)
	}
	_ = h
}

func TestEmbeddingsRequiresKey(t *testing.T) {
	rt := &fakeRuntime{allowUA: true}
	h := newTestHandler(t, rt)
	rec := doRequest(h.Embeddings, http.MethodPost, "/v1/embeddings", `{"input":"hi","model":"text-embedding-004"}`,
		map[string]string{"Authorization": "Bearer secret"})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "No available API keys") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestModelDiscoveryMatchesVertexGenerationBackend(t *testing.T) {
	h := New(Deps{
		Config:  func() *config.Settings { return &config.Settings{Password: "secret", EnableVertex: true} },
		Runtime: &fakeRuntime{allowUA: true},
		ListVertexModels: func(context.Context) (map[string]any, error) {
			return map[string]any{"object": "list", "data": []any{
				map[string]any{"id": "[PAY]gemini-3-pro", "object": "model"},
			}}, nil
		},
	})
	for _, tc := range []struct {
		path, protocol, modelType string
	}{
		{"/v1/models", "", `"object":"model"`},
		{"/vertex/models", "", `"object":"model"`},
		{"/v1/models", "2023-06-01", `"type":"model"`},
		{"/claude/v1/models", "", `"type":"model"`},
		{"/anthropic/v1/models", "", `"type":"model"`},
	} {
		headers := map[string]string{"Authorization": "Bearer secret", "anthropic-version": tc.protocol}
		rec := doRequest(h.Models, http.MethodGet, tc.path, "", headers)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[PAY]gemini-3-pro") ||
			!strings.Contains(rec.Body.String(), tc.modelType) {
			t.Errorf("%s = %d %s", tc.path, rec.Code, rec.Body.String())
		}
	}
}

// TestBuildClaudeModelListOrderAndFallbacks 覆盖键序与两条兜底路径。
func TestBuildClaudeModelListOrderAndFallbacks(t *testing.T) {
	aliases := map[string]any{
		"claude-3-5-sonnet": "gemini-2.5-pro",
		"claude-3-opus":     "gemini-2.5-pro",
		"claude-*":          "gemini-2.0-flash",
		"unknown":           "not-available",
	}
	available := []string{"gemini-2.5-pro", "gemini-2.0-flash"}

	// 声明顺序决定输出顺序（Python dict 插入序）；通配别名与目标不可用的别名被跳过。
	ordered := buildClaudeModelList(available, nil, nil, aliases, []string{"claude-3-opus", "claude-3-5-sonnet"}, "")
	data, _ := ordered["data"].([]map[string]any)
	if len(data) != 2 || data[0]["id"] != "claude-3-opus" || data[1]["id"] != "claude-3-5-sonnet" {
		t.Fatalf("ordered list = %+v", data)
	}

	// 没有键序信息时也必须稳定（不能每次请求都换顺序）。
	first, _ := buildClaudeModelList(available, nil, nil, aliases, nil, "")["data"].([]map[string]any)
	for i := 0; i < 20; i++ {
		again, _ := buildClaudeModelList(available, nil, nil, aliases, nil, "")["data"].([]map[string]any)
		for j := range first {
			if first[j]["id"] != again[j]["id"] {
				t.Fatalf("无键序时输出不稳定: %v vs %v", first, again)
			}
		}
	}

	// 没有可用别名时退回默认模型。
	fallback, _ := buildClaudeModelList(available, nil, nil, nil, nil, "gemini-2.5-pro")["data"].([]map[string]any)
	if len(fallback) != 1 || fallback[0]["id"] != "gemini-2.5-pro" {
		t.Fatalf("default fallback = %+v", fallback)
	}

	// 完全为空时 first_id / last_id 为 null。
	empty := buildClaudeModelList(nil, nil, nil, nil, nil, "")
	if empty["first_id"] != nil || empty["last_id"] != nil {
		t.Fatalf("empty list must have nil first/last: %+v", empty)
	}
}

func TestChatRequestCoercionAndValidation(t *testing.T) {
	rt := &fakeRuntime{allowUA: true}
	h := newTestHandler(t, rt)
	path := "/v1/chat/completions"
	auth := map[string]string{"Authorization": "Bearer secret"}
	rec := doRequest(h.ChatCompletions, http.MethodPost, path,
		`{"model":"m","messages":[],"temperature":"0.5","n":"1.0","stream":"false","max_tokens":"invalid","max_completion_tokens":"20"}`, auth)
	if rec.Code != http.StatusOK || rt.got == nil {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	got := rt.got.OpenAI
	if got.Stream || got.TemperatureOrDefault() != 0.5 || got.NOrDefault() != 1 || got.MaxTokens == nil || *got.MaxTokens != 20 {
		t.Fatalf("incorrectly normalized request: %+v", got)
	}
	for _, tc := range []struct {
		body string
		want string
	}{
		{`{"model":"m","messages":[],"temperature":"bad"}`, `"type":"float_parsing"`},
		{`{"model":"m","messages":[],"tools":[42]}`, `"loc":["body","tools",0]`},
		{`{"model":"m","messages":[],"max_tokens":"0"}`, `"type":"greater_than"`},
		{`{"model":"m","payload":{"contents":[]}}`, `"loc":["body","messages"]`},
	} {
		rt.got = nil
		rec := doRequest(h.ChatCompletions, http.MethodPost, path, tc.body, auth)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), tc.want) || rt.got != nil {
			t.Fatalf("request %s: status=%d body=%s routed=%v", tc.body, rec.Code, rec.Body.String(), rt.got != nil)
		}
	}
}

type failedFlushWriter struct {
	*httptest.ResponseRecorder
}

func (w failedFlushWriter) FlushError() error { return errors.New("connection closed") }

type trackedStream struct {
	io.Reader
	closed bool
}

func (s *trackedStream) Close() error {
	s.closed = true
	return nil
}

func TestWriteResultStopsAfterFlushFailure(t *testing.T) {
	rec := httptest.NewRecorder()
	stream := &trackedStream{Reader: iotest.OneByteReader(strings.NewReader("ab"))}
	WriteResult(failedFlushWriter{rec}, &Result{StatusCode: http.StatusOK, Stream: stream})
	if rec.Body.String() != "a" || !stream.closed {
		t.Fatalf("body = %q, stream closed = %v", rec.Body.String(), stream.closed)
	}
}
