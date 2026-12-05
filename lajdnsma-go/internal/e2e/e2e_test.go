// Package e2e 端到端验证：用真实装配（app.New + app.BuildHandler + web 中间件）
// 对着假上游跑通全部对外协议，确保 Go 版本的行为与 Python 版本一致。
package e2e

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"lajdnsma-go/internal/app"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/embedding"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/retry"
	"lajdnsma-go/internal/stats"
	"lajdnsma-go/internal/testutil"
)

const testPassword = "test-password-123"
const testAPIKey = "AIzaSyTESTKEYTESTKEYTESTKEYTESTKEYTES"

// uniqueKey 为每个用例生成互不相同的 API Key（经典格式：AIzaSy + 33 位），
// 这样某个用例把密钥打成冷却/永久禁用后不会影响其它用例。
var keySeq atomic.Uint64

func uniqueKey(name string) string {
	// 加上自增序号：同一用例重复执行（-count=N）也拿到新密钥，
	// 避免统计里的每分钟请求数（RPM 阈值）跨轮次累积。
	name = fmt.Sprintf("%s#%d", name, keySeq.Add(1))
	sum := sha256.Sum256([]byte(name))
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"
	var b strings.Builder
	b.WriteString("AIzaSy")
	for i := 0; i < 33; i++ {
		b.WriteByte(alphabet[int(sum[i%len(sum)])%len(alphabet)])
	}
	return b.String()
}

// env 是端到端测试的装配结果。
type env struct {
	upstream *testutil.Gemini
	server   *httptest.Server
	app      *app.App
	// key 是本用例专属的 API Key：每个用例用不同密钥，避免冷却/永久禁用状态互相污染。
	key string
}

// newEnv 装配完整服务：假上游 + 单例 + 处理器链。
func newEnv(t *testing.T) *env {
	t.Helper()
	key := uniqueKey(t.Name())
	for k, v := range map[string]string{
		"PASSWORD":                    testPassword,
		"WEB_PASSWORD":                testPassword,
		"GEMINI_API_KEYS":             key,
		"SKIP_CHECK_API_KEY":          "true",
		"ENABLE_STORAGE":              "false",
		"RANDOM_STRING":               "false",
		"PREFILL_FIX":                 "false",
		"FAKE_STREAMING":              "false",
		"ENABLE_THINKING":             "true",
		"MAX_THINKING":                "true",
		"ENABLE_VERTEX":               "false",
		"ENABLE_VERTEX_EXPRESS":       "false",
		"SAFETY_MODE":                 "default",
		"SEARCH_MODE":                 "false",
		"PUBLIC_MODE":                 "false",
		"CACHE_EXPIRY_TIME":           "600",
		"MAX_CACHE_ENTRIES":           "100",
		"WHITELIST_USER_AGENT":        "",
		"MAX_REQUESTS_PER_MINUTE":     "1000",
		"MAX_REQUESTS_PER_DAY_PER_IP": "100000",
		"API_KEY_DAILY_LIMIT":         "1000",
	} {
		t.Setenv(k, v)
	}
	config.Set(config.Load())

	upstream := testutil.NewGemini(t)
	upstream.Models = []string{"models/gemini-2.5-flash", "models/gemini-2.5-pro", "models/text-embedding-004"}
	gemini.BaseURL = upstream.URL()
	embedding.BaseURL = upstream.URL()

	application := app.New()
	// 单例状态在包内跨用例共享，先清空冷却/禁用/统计/日志，保证用例互不影响。
	application.Keys.ClearAllCooldowns()
	application.Keys.ClearAllBlocks()
	stats.Default.Reset()
	observability.Default.Reset()
	logging.Default.ClearAll("测试重置")
	if key, pending := application.ProbeKeys(t.Context()); key == "" {
		t.Fatal("启动探测未找到有效密钥")
	} else if len(pending) != 0 {
		t.Fatalf("SKIP_CHECK_API_KEY 下不应有待探测密钥: %v", pending)
	}
	if err := application.LoadModels(t.Context(), key); err != nil {
		t.Fatalf("加载模型失败: %v", err)
	}
	if got := gemini.GetAvailableModels(); len(got) == 0 {
		t.Fatal("可用模型列表为空")
	}
	application.StartBackground(t.Context())

	server := httptest.NewServer(app.BuildHandler(application))
	t.Cleanup(server.Close)
	return &env{upstream: upstream, server: server, app: application, key: key}
}

// do 发起一次请求，返回状态码、响应头与响应体。
func (e *env) do(t *testing.T, method, path string, body any, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("序列化请求体失败: %v", err)
		}
		reader = strings.NewReader(string(raw))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, e.server.URL+path, reader)
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败 %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读取响应失败: %v", err)
	}
	return resp.StatusCode, resp.Header, payload
}

func (e *env) authed() map[string]string {
	return map[string]string{"Authorization": "Bearer " + testPassword}
}

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("解析响应失败: %v（body=%s）", err, raw)
	}
	return out
}

func TestHealthWithoutAuth(t *testing.T) {
	e := newEnv(t)
	status, _, body := e.do(t, http.MethodGet, "/health", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if decode(t, body)["status"] != "ok" {
		t.Fatalf("body = %s", body)
	}
}

func TestChatRequiresPassword(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "你好"}},
	}
	status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if decode(t, body)["detail"] != "Unauthorized: Invalid token" {
		t.Fatalf("body = %s", body)
	}
}

func TestChatNonStreamAndCache(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "你好"}},
	}
	status, header, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if ct := header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("content-type = %q", ct)
	}
	resp := decode(t, body)
	if resp["object"] != "chat.completion" {
		t.Fatalf("object = %v", resp["object"])
	}
	choices := core.GetSlice(resp, "choices")
	if len(choices) != 1 {
		t.Fatalf("choices = %v", resp)
	}
	message := core.AsMap(core.GetMap(core.AsMap(choices[0]), "message"))
	if message["content"] != "你好，世界" {
		t.Fatalf("content = %v", message["content"])
	}
	if message["role"] != "assistant" {
		t.Fatalf("role = %v", message["role"])
	}
	usage := core.AsMap(resp["usage"])
	if n, ok := core.AsInt(usage["total_tokens"]); !ok || n != 9 {
		t.Fatalf("usage = %v", usage)
	}

	// 第二次相同请求必须命中缓存（上游请求数不增加）。
	before := len(e.upstream.Requests())
	status, _, body = e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("cached status = %d body = %s", status, body)
	}
	if after := len(e.upstream.Requests()); after != before {
		t.Fatalf("缓存未命中：上游请求数 %d → %d", before, after)
	}
	if got := core.AsMap(core.GetSlice(decode(t, body), "choices")[0].(map[string]any)["message"])["content"]; got != "你好，世界" {
		t.Fatalf("cached content = %v", got)
	}

	// Store a fresh response, change policy, then verify the cached result is bypassed.
	status, _, body = e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("refill status = %d body = %s", status, body)
	}
	before = len(e.upstream.Requests())
	config.Update(func(s *config.Settings) { s.EnableThinking = !s.EnableThinking })
	status, _, body = e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusOK || len(e.upstream.Requests()) != before+1 {
		t.Fatalf("policy update reused stale response: status=%d upstream requests=%d, want %d", status, len(e.upstream.Requests()), before+1)
	}

}

func TestChatStream(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "你好"}},
		"stream":   true,
	}
	status, header, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if ct := header.Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type = %q", ct)
	}
	text := string(body)
	if !strings.Contains(text, "data: ") {
		t.Fatalf("流式响应缺少 data: 前缀: %q", text)
	}
	if !strings.HasSuffix(strings.TrimSpace(text), "data: [DONE]") {
		t.Fatalf("流式响应缺少结束标记: %q", text)
	}
	var content strings.Builder
	scanner := bufio.NewScanner(strings.NewReader(text))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data: ") || strings.Contains(line, "[DONE]") {
			continue
		}
		var chunk map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &chunk); err != nil {
			t.Fatalf("解析流式块失败: %v（%s）", err, line)
		}
		for _, choice := range core.GetSlice(chunk, "choices") {
			delta := core.AsMap(core.GetMap(core.AsMap(choice), "delta"))
			if s, ok := delta["content"].(string); ok {
				content.WriteString(s)
			}
		}
	}
	if content.String() != "你好，世界" {
		t.Fatalf("流式拼接内容 = %q", content.String())
	}
}

func TestZeroEmptyLimitStillCallsUpstream(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct {
		name      string
		stream    bool
		fake      bool
		keepalive bool
	}{
		{name: "non-stream"},
		{name: "JSON keepalive", keepalive: true},
		{name: "native stream", stream: true},
		{name: "fake stream", stream: true, fake: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config.Update(func(s *config.Settings) {
				s.MaxEmptyResponses = 0
				s.FakeStreaming = tc.fake
				s.NonstreamKeepaliveEnabled = tc.keepalive
			})
			before := len(e.upstream.Requests())
			payload := map[string]any{
				"model":    "gemini-2.5-flash",
				"messages": []any{map[string]any{"role": "user", "content": tc.name}},
				"stream":   tc.stream,
			}
			status, _, body := e.do(t, http.MethodPost, "/aistudio/chat/completions", payload, e.authed())
			if status != http.StatusOK || !strings.Contains(string(body), "你好") {
				t.Fatalf("status = %d body = %s", status, body)
			}
			if got := len(e.upstream.Requests()) - before; got != 1 {
				t.Fatalf("upstream calls = %d, want 1", got)
			}
		})
	}
}

func TestEmptyNativeStreamCountsTowardEmptyLimit(t *testing.T) {
	e := newEnv(t)
	e.upstream.StreamChunks = nil
	config.Update(func(s *config.Settings) {
		s.MaxEmptyResponses = 1
		s.MaxRetryNum = 3
	})
	payload := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "empty stream"}},
		"stream":   true,
	}
	before := len(e.upstream.Requests())
	status, _, body := e.do(t, http.MethodPost, "/aistudio/chat/completions", payload, e.authed())
	if status != http.StatusOK || !strings.Contains(string(body), retry.EmptyResponseLimitMessage) {
		t.Fatalf("expected the empty-response error frame, got %d %s", status, body)
	}
	if got := len(e.upstream.Requests()) - before; got != 1 {
		t.Fatalf("empty stream made %d upstream calls, want 1", got)
	}
}

func TestProtocolKeepalivePreservesUpstreamFailure(t *testing.T) {
	e := newEnv(t)
	e.upstream.SetFail(e.key, http.StatusServiceUnavailable)
	config.Update(func(s *config.Settings) {
		s.NonstreamKeepaliveEnabled = true
		s.MaxRetryNum = 1
	})

	for _, tc := range []struct {
		path    string
		payload map[string]any
		field   string
		want    string
	}{
		{"/v1/responses", map[string]any{"model": "gemini-2.5-flash", "input": "Hello"}, "status", "failed"},
		{"/v1/messages", map[string]any{"model": "gemini-2.5-flash", "max_tokens": 64, "messages": []any{map[string]any{"role": "user", "content": "Hello"}}}, "type", "error"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e.app.Keys.ClearCooldown(e.key)
			status, _, body := e.do(t, http.MethodPost, tc.path, tc.payload, e.authed())
			if status != http.StatusOK {
				t.Fatalf("keepalive status = %d, body = %s", status, body)
			}
			data := decode(t, body)
			if got := core.GetString(core.GetMap(data, "error"), "message"); data[tc.field] != tc.want || got != retry.AllKeysFailedContent {
				t.Fatalf("expected protocol error, body = %s", body)
			}
		})
	}
}

func TestGeminiNativeReturnsMediaOnlyOutput(t *testing.T) {
	e := newEnv(t)
	e.upstream.SetBody(e.key, `{"candidates":[{"content":{"role":"model","parts":[{"inlineData":{"mimeType":"image/png","data":"aW1hZ2U="}}]},"finishReason":"STOP"}]}`)
	payload := map[string]any{"contents": []any{map[string]any{
		"role": "user", "parts": []any{map[string]any{"text": "Draw an image"}},
	}}}
	before := len(e.upstream.Requests())
	for range 2 {
		status, _, body := e.do(t, http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", payload, e.authed())
		if status != http.StatusOK || !strings.Contains(string(body), `"data":"aW1hZ2U="`) {
			t.Fatalf("status = %d body = %s", status, body)
		}
	}
	if calls := len(e.upstream.Requests()) - before; calls != 1 {
		t.Fatalf("generateContent calls = %d, want one call and one cache hit", calls)
	}
}

func TestGeminiNativeGenerateContent(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"contents": []any{map[string]any{
			"role":  "user",
			"parts": []any{map[string]any{"text": "你好"}},
		}},
	}
	status, _, body := e.do(t, http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent?key="+testPassword, payload, nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	resp := decode(t, body)
	candidates := core.GetSlice(resp, "candidates")
	if len(candidates) == 0 {
		t.Fatalf("candidates 为空: %s", body)
	}
	parts := core.GetSlice(core.GetMap(core.AsMap(candidates[0]), "content"), "parts")
	if len(parts) == 0 {
		t.Fatalf("parts 为空: %s", body)
	}
	if text := core.GetString(core.AsMap(parts[0]), "text"); text != "你好，世界" {
		t.Fatalf("text = %v（%s）", text, body)
	}
	if _, ok := resp["usageMetadata"]; !ok {
		t.Fatalf("缺少 usageMetadata: %s", body)
	}
}

func TestAIStudioWrappedGeminiNonStream(t *testing.T) {
	e := newEnv(t)
	for _, name := range []string{"native", "mixed"} {
		t.Run(name, func(t *testing.T) {
			request := map[string]any{
				"model": "gemini-2.5-flash",
				"payload": map[string]any{
					"contents": []any{map[string]any{
						"role":  "user",
						"parts": []any{map[string]any{"text": name}},
					}},
				},
			}
			if name == "mixed" {
				request["messages"] = []any{map[string]any{"role": "user", "content": "OpenAI input"}}
			}

			before := len(e.upstream.Requests())
			for range 2 {
				status, header, body := e.do(t, http.MethodPost, "/aistudio/chat/completions", request, e.authed())
				if status != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "application/json") {
					t.Fatalf("status = %d, type = %s, body = %s", status, header.Get("Content-Type"), body)
				}
				resp := decode(t, body)
				if len(core.GetSlice(resp, "candidates")) == 0 || core.GetMap(resp, "usageMetadata") == nil || resp["choices"] != nil {
					t.Fatalf("invalid Gemini response: %s", body)
				}
			}
			requests := e.upstream.Requests()[before:]
			if len(requests) != 1 {
				t.Fatalf("expected one upstream request followed by a cache hit, got %d upstream calls", len(requests))
			}
			contents := core.GetSlice(requests[0].Body, "contents")
			if len(contents) == 0 {
				t.Fatal("missing upstream contents")
			}
			parts := core.GetSlice(core.AsMap(contents[0]), "parts")
			if len(parts) == 0 || core.GetString(core.AsMap(parts[0]), "text") != name {
				t.Fatalf("upstream parts = %v, want Gemini payload text %q", parts, name)
			}
		})
	}
}

func TestGeminiNativeInvalidVersion(t *testing.T) {
	e := newEnv(t)
	status, _, body := e.do(t, http.MethodPost, "/v2/models/gemini-2.5-flash:generateContent", map[string]any{"contents": []any{}}, e.authed())
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if decode(t, body)["detail"] != "无效的 Gemini API 版本" {
		t.Fatalf("body = %s", body)
	}
}

func TestGeminiRejectsInvalidRequestBeforeUpstream(t *testing.T) {
	e := newEnv(t)
	before := len(e.upstream.Requests())
	for _, tc := range []struct {
		body map[string]any
		loc  string
	}{
		{map[string]any{}, `["body","contents"]`},
		{map[string]any{"contents": []any{"invalid"}}, `["body","contents",0]`},
		{map[string]any{"contents": []any{}, "generationConfig": []any{}}, `["body","generationConfig"]`},
	} {
		status, _, body := e.do(t, http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", tc.body, e.authed())
		if status != http.StatusUnprocessableEntity || !strings.Contains(string(body), tc.loc) {
			t.Fatalf("status=%d body=%s, want 422 at %s", status, body, tc.loc)
		}
	}
	if after := len(e.upstream.Requests()); after != before {
		t.Fatalf("invalid requests reached Gemini: %d → %d", before, after)
	}
}

func TestClaudeMessages(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"model":      "gemini-2.5-flash",
		"max_tokens": 128,
		"messages":   []any{map[string]any{"role": "user", "content": "你好"}},
	}
	status, _, body := e.do(t, http.MethodPost, "/v1/messages", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	resp := decode(t, body)
	if resp["type"] != "message" {
		t.Fatalf("type = %v（%s）", resp["type"], body)
	}
	if !strings.HasPrefix(core.AsString(resp["id"]), "msg_") {
		t.Fatalf("id = %v", resp["id"])
	}
	if resp["stop_reason"] != "end_turn" {
		t.Fatalf("stop_reason = %v", resp["stop_reason"])
	}
	content := core.GetSlice(resp, "content")
	if len(content) == 0 || core.AsMap(content[0])["text"] != "你好，世界" {
		t.Fatalf("content = %v", content)
	}
	upstreamCalls := len(e.upstream.Requests())
	status, _, body = e.do(t, http.MethodPost, "/v1/messages", payload, e.authed())
	cached := decode(t, body)
	content = core.GetSlice(cached, "content")
	if status != http.StatusOK || len(content) != 1 || core.GetString(core.AsMap(content[0]), "text") != "你好，世界" {
		t.Fatalf("cached Claude content: status=%d body=%s", status, body)
	}
	if len(e.upstream.Requests()) != upstreamCalls {
		t.Fatal("second Claude request should use the cached generation")
	}
}

func TestResponsesAPI(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"model": "gemini-2.5-flash",
		"input": []any{map[string]any{
			"role":    "user",
			"content": []any{map[string]any{"type": "input_text", "text": "你好"}},
		}},
	}
	status, _, body := e.do(t, http.MethodPost, "/v1/responses", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	resp := decode(t, body)
	if resp["object"] != "response" {
		t.Fatalf("object = %v（%s）", resp["object"], body)
	}
	if !strings.HasPrefix(core.AsString(resp["id"]), "resp_") {
		t.Fatalf("id = %v", resp["id"])
	}
	if resp["status"] != "completed" {
		t.Fatalf("status = %v", resp["status"])
	}
	output := core.GetSlice(resp, "output")
	if len(output) == 0 {
		t.Fatalf("output 为空: %s", body)
	}
}

func TestModelList(t *testing.T) {
	e := newEnv(t)
	status, _, body := e.do(t, http.MethodGet, "/v1/models", nil, e.authed())
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	resp := decode(t, body)
	if resp["object"] != "list" {
		t.Fatalf("object = %v", resp["object"])
	}
	data := core.GetSlice(resp, "data")
	if len(data) == 0 {
		t.Fatalf("data 为空: %s", body)
	}
	first := core.AsMap(data[0])
	if first["object"] != "model" || first["owned_by"] != "organization-owner" {
		t.Fatalf("entry = %v", first)
	}

	// Claude 协议入口应返回 anthropic 形态的模型列表。
	status, _, body = e.do(t, http.MethodGet, "/claude/v1/models", nil, e.authed())
	if status != http.StatusOK {
		t.Fatalf("claude status = %d body = %s", status, body)
	}
	claude := decode(t, body)
	if _, ok := claude["has_more"]; !ok {
		t.Fatalf("claude list = %s", body)
	}
}

func TestEmbeddings(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{"model": "text-embedding-004", "input": []any{"a", "b"}}
	status, _, body := e.do(t, http.MethodPost, "/v1/embeddings", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	resp := decode(t, body)
	if resp["object"] != "list" {
		t.Fatalf("object = %v", resp["object"])
	}
	data := core.GetSlice(resp, "data")
	if len(data) != 2 {
		t.Fatalf("data = %v", data)
	}
	if emb, ok := core.AsMap(data[0])["embedding"].([]any); !ok || len(emb) != 3 {
		t.Fatalf("embedding = %v", core.AsMap(data[0])["embedding"])
	}
}

func TestInvalidModelRejected(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"model":    "not-a-real-model",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
	status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if decode(t, body)["detail"] != "无效的模型" {
		t.Fatalf("body = %s", body)
	}
}

func TestDashboardLoginAndData(t *testing.T) {
	e := newEnv(t)
	// 未登录访问面板数据必须 401。
	status, _, body := e.do(t, http.MethodGet, "/api/dashboard-data", nil, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("未登录 status = %d body = %s", status, body)
	}
	// 登录后带上会话 Cookie。
	status, header, body := e.do(t, http.MethodPost, "/api/auth/login", map[string]any{"password": testPassword}, nil)
	if status != http.StatusOK {
		t.Fatalf("login status = %d body = %s", status, body)
	}
	cookies := header.Values("Set-Cookie")
	if len(cookies) == 0 {
		t.Fatal("登录未下发 Cookie")
	}
	cookie := strings.SplitN(cookies[0], ";", 2)[0]
	status, _, body = e.do(t, http.MethodGet, "/api/dashboard-data", nil, map[string]string{"Cookie": cookie})
	if status != http.StatusOK {
		t.Fatalf("dashboard-data status = %d body = %s", status, body)
	}
	data := decode(t, body)
	// 字段名与 Python app/api/dashboard/stats.py::get_dashboard_data 完全一致。
	for _, key := range []string{"api_key_stats", "key_count", "last_24h_calls", "calls_time_series", "available_models", "monitor"} {
		if _, ok := data[key]; !ok {
			t.Fatalf("dashboard-data 缺少 %s", key)
		}
	}
	if n, _ := core.AsInt(data["key_count"]); n != 1 {
		t.Fatalf("key_count = %v", data["key_count"])
	}

	// /api/logs 应返回请求日志（此前已产生若干请求日志）。
	status, _, body = e.do(t, http.MethodGet, "/api/logs", nil, map[string]string{"Cookie": cookie})
	if status != http.StatusOK {
		t.Fatalf("logs status = %d body = %s", status, body)
	}
	if !strings.Contains(string(body), "logs") {
		t.Fatalf("logs body = %s", body)
	}
}

func TestDashboardServesIndex(t *testing.T) {
	e := newEnv(t)
	status, header, body := e.do(t, http.MethodGet, "/", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	if ct := header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("content-type = %q", ct)
	}
	if !strings.Contains(string(body), "<div id=\"app\">") {
		t.Fatalf("index.html 内容异常: %.200s", body)
	}
}

func TestStatsRecorded(t *testing.T) {
	e := newEnv(t)
	payload := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "统计"}},
	}
	if status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed()); status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if calls := stats.Default.CallsLast24H(); calls == 0 {
		t.Fatal("统计数据未记录调用次数")
	}
	if tokens := stats.Default.TokensLast24H(); tokens == 0 {
		t.Fatal("统计数据未记录 token 用量")
	}
}

func TestBodySizeLimit(t *testing.T) {
	e := newEnv(t)
	// 超过 50MB 的请求体必须被中间件拒绝（413）。
	big := strings.Repeat("a", 51*1024*1024)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.server.URL+"/v1/chat/completions", strings.NewReader(`{"model":"x","messages":[],"pad":"`+big+`"}`))
	if err != nil {
		t.Fatalf("构造请求失败: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, raw)
	}
}

func TestUpstreamFailureRotatesToNextKey(t *testing.T) {
	e := newEnv(t)
	secondKey := "AIzaSySECONDKEYSECONDKEYSECONDKEYSECO"
	payload := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "轮换测试"}},
	}

	// 第一步：池里只有会返回 429 的密钥，重试耗尽后应给出 503，并把该密钥打入冷却。
	e.app.Keys.SetKeys([]string{e.key})
	e.upstream.SetFail(e.key, http.StatusTooManyRequests)
	if status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed()); status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if !e.app.Keys.IsCooledDown(e.key) {
		t.Fatal("429 后密钥未进入冷却")
	}

	// 第二步：追加一个健康密钥，请求应跳过冷却中的密钥并成功。
	e.app.Keys.SetKeys([]string{e.key, secondKey})
	status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusOK {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if got := core.AsMap(core.GetSlice(decode(t, body), "choices")[0].(map[string]any)["message"])["content"]; got != "你好，世界" {
		t.Fatalf("content = %v", got)
	}
}

func TestRetryAfterCoolsDownAIStudioKey(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		stream     bool
		errorBody  string
		wantStatus int
	}{
		{"oversized quota error", 429, false, strings.Repeat("x", (1<<20)+1), 503},
		{"stream unavailable", 503, true, "temporarily unavailable", 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "180")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.errorBody)
			}))
			t.Cleanup(upstream.Close)
			base, previous := gemini.BaseURL, config.Get()
			t.Cleanup(func() {
				gemini.BaseURL = base
				config.Set(previous)
			})
			gemini.BaseURL = upstream.URL
			config.Update(func(s *config.Settings) {
				s.PvpMode = false
				s.MaxRetryNum = 1
				s.NonstreamKeepaliveEnabled = false
			})
			status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", map[string]any{
				"model": "gemini-2.5-flash", "stream": tc.stream,
				"messages": []any{map[string]any{"role": "user", "content": "retry hint regression"}},
			}, e.authed())
			if status != tc.wantStatus || !strings.Contains(string(body), `"error"`) {
				t.Fatalf("status = %d, response = %q", status, body)
			}
			if remaining := e.app.Keys.PeekCooldownRemaining(e.key); remaining < 170 || remaining > 180 {
				t.Fatalf("cooldown remaining = %.2fs, expected the 180s Retry-After", remaining)
			}
		})
	}
}

func TestAllKeysFailedReturns503(t *testing.T) {
	e := newEnv(t)
	e.upstream.SetFail(e.key, http.StatusForbidden)
	payload := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "全失败"}},
	}
	status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body = %s", status, body)
	}
	if !strings.Contains(string(body), "error") {
		t.Fatalf("body = %s", body)
	}
	if !e.app.Keys.IsBlocked(e.key) {
		t.Fatal("403 后密钥应被永久禁用")
	}
}

func TestVertexAppliesBackendSpecificCandidateLimit(t *testing.T) {
	e := newEnv(t)
	config.Update(func(s *config.Settings) { s.FakeStreaming = true })
	payload := map[string]any{
		"model":    "[PAY]gemini-2.5-pro-openai",
		"messages": []any{map[string]any{"role": "user", "content": "Vertex 流式测试"}},
		"n":        2,
		"stream":   true,
	}
	status, _, body := e.do(t, http.MethodPost, "/vertex/chat/completions", payload, e.authed())
	if status != http.StatusBadRequest || !strings.Contains(string(body), "Vertex fake streaming currently supports n=1 only") {
		t.Fatalf("status = %d body = %s", status, body)
	}
}

func TestRuntimeReportsAndExportsDebugCapture(t *testing.T) {
	e := newEnv(t)
	debugDir := t.TempDir()
	config.Update(func(s *config.Settings) {
		s.DebugCaptureDir = debugDir
		s.DebugMode = true
	})
	payload := map[string]any{
		"model":       "gemini-2.5-flash",
		"messages":    []any{map[string]any{"role": "user", "content": "capture-regression"}},
		"temperature": 0.4,
	}
	status, headers, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	requestID := headers.Get("X-Request-ID")
	if status != http.StatusOK || requestID == "" {
		t.Fatalf("chat status = %d, request ID = %q: %s", status, requestID, body)
	}
	status, _, body = e.do(t, http.MethodGet, "/api/runtime-data", nil, e.authed())
	if status != http.StatusOK {
		t.Fatalf("runtime status = %d: %s", status, body)
	}
	var record map[string]any
	for _, request := range core.GetSlice(decode(t, body), "requests") {
		if m := core.AsMap(request); m["request_id"] == requestID {
			record = m
			break
		}
	}
	params := core.GetMap(record, "params")
	attempts := core.GetSlice(record, "attempts")
	if record["outcome"] != "成功" || record["has_debug_capture"] != true ||
		params["temperature"] != float64(0.4) || len(attempts) != 1 {
		t.Fatalf("runtime report incomplete: %#v", record)
	}
	if got := core.GetMap(core.AsMap(attempts[0]), "usage")["total_tokens"]; got != float64(9) {
		t.Fatalf("upstream token usage = %v", got)
	}

	status, _, body = e.do(t, http.MethodGet, "/api/debug/records/"+requestID+"/download", nil, e.authed())
	if status != http.StatusOK {
		t.Fatalf("debug download status = %d: %s", status, body)
	}
	details := decode(t, body)
	upstream := core.GetSlice(details, "upstream_attempts")
	if len(upstream) != 1 || core.GetMap(core.AsMap(upstream[0]), "request") == nil ||
		core.GetMap(core.GetMap(core.AsMap(upstream[0]), "response"), "raw_response") == nil {
		t.Fatalf("debug capture missing upstream request or response: %s", body)
	}
	if strings.Contains(string(body), e.key) || strings.Contains(string(body), testPassword) {
		t.Fatal("debug export leaked an authentication credential")
	}
}

func TestAistudioFiltersPrefillEchoAcrossStreamChunks(t *testing.T) {
	e := newEnv(t)
	gemini.SetAvailableModels([]string{"gemini-3.6-flash"})
	config.Update(func(s *config.Settings) {
		s.PrefillFix = true
		s.PrefillFixStripEcho = true
	})
	e.upstream.StreamChunks = []string{
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"Once"}]},"index":0}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":" upon a time"}]},"finishReason":"STOP","index":0}]}`,
	}
	payload := map[string]any{
		"model": "gemini-3.6-flash",
		"messages": []any{
			map[string]any{"role": "user", "content": "Tell a story"},
			map[string]any{"role": "assistant", "content": "Once upon"},
		},
		"stream": true,
	}
	status, _, body := e.do(t, http.MethodPost, "/v1/chat/completions", payload, e.authed())
	if status != http.StatusOK || strings.Contains(string(body), "Once") ||
		strings.Contains(string(body), "upon") || !strings.Contains(string(body), `"content":" a time"`) {
		t.Fatalf("prefill returned in stream: status=%d body=%s", status, body)
	}
}

func TestNativeGeminiModelsForwardsPagination(t *testing.T) {
	e := newEnv(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if query.Get("pageSize") != "1" || query.Get("pageToken") != "opaque+/=" || query.Has("key") {
			t.Errorf("unexpected upstream query: %v", query)
		}
		if r.Header.Get("X-Goog-Api-Key") != e.key {
			t.Error("upstream request must carry the provider key")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-3-pro"}],"nextPageToken":"continue"}`)
	}))
	t.Cleanup(upstream.Close)
	baseURL := gemini.BaseURL
	gemini.BaseURL = upstream.URL
	t.Cleanup(func() { gemini.BaseURL = baseURL })

	status, _, body := e.do(t, http.MethodGet, "/gemini/v1beta/models?pageSize=1&pageToken=opaque%2B%2F%3D&key="+testPassword, nil, nil)
	if status != http.StatusOK || core.GetString(decode(t, body), "nextPageToken") != "continue" {
		t.Fatalf("native model page = %d %s", status, body)
	}
}

func TestDailyRateLimitIsSharedAcrossBackendsAndProtocols(t *testing.T) {
	e := newEnv(t)
	config.Update(func(s *config.Settings) { s.MaxRequestsPerDayPerIP = 2 })
	messages := map[string]any{
		"model":    "gemini-2.5-flash",
		"messages": []any{map[string]any{"role": "user", "content": "daily limit test"}},
	}
	if status, _, body := e.do(t, http.MethodPost, "/aistudio/chat/completions", messages, e.authed()); status != http.StatusOK {
		t.Fatalf("AI Studio request = %d %s", status, body)
	}
	embedding := map[string]any{"model": "text-embedding-004", "input": "daily limit test"}
	if status, _, body := e.do(t, http.MethodPost, "/v1/embeddings", embedding, e.authed()); status != http.StatusOK {
		t.Fatalf("embedding request = %d %s", status, body)
	}

	for _, tc := range []struct {
		path string
		body map[string]any
	}{
		{"/vertex/chat/completions", messages},
		{"/v1/responses", map[string]any{"model": "gemini-2.5-flash", "input": "daily limit test", "stream": true}},
		{"/v1/messages", map[string]any{"model": "gemini-2.5-flash", "messages": messages["messages"]}},
	} {
		status, _, body := e.do(t, http.MethodPost, tc.path, tc.body, e.authed())
		if status != http.StatusTooManyRequests || !strings.Contains(string(body), "Too many requests per day from this IP") {
			t.Errorf("%s = %d %s", tc.path, status, body)
		}
	}
}

func TestTrustedProxySeparatesDailyLimitsByClient(t *testing.T) {
	t.Setenv("TRUSTED_PROXIES", "127.0.0.1")
	e := newEnv(t)
	config.Update(func(s *config.Settings) { s.MaxRequestsPerDayPerIP = 1 })
	input := map[string]any{"model": "text-embedding-004", "input": "proxy test"}
	for _, tc := range []struct {
		ip   string
		want int
	}{
		{"203.0.113.1", http.StatusOK},
		{"203.0.113.2", http.StatusOK},
		{"203.0.113.1", http.StatusTooManyRequests},
	} {
		headers := e.authed()
		headers["X-Forwarded-For"] = tc.ip
		if status, _, body := e.do(t, http.MethodPost, "/v1/embeddings", input, headers); status != tc.want {
			t.Errorf("client %s = %d, want %d: %s", tc.ip, status, tc.want, body)
		}
	}
}
