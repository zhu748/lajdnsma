package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lajdnsma-go/internal/active"
	"lajdnsma-go/internal/cache"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/fnmatch"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/stats"
)

// withSettings 修改全局设置并在测试结束后还原。
func withSettings(t *testing.T, mutate func(*config.Settings)) {
	t.Helper()
	settings := config.Get()
	saved := *settings
	mutate(settings)
	t.Cleanup(func() { *settings = saved })
}

// withBaseURL 覆盖 gemini.BaseURL。
func withBaseURL(t *testing.T, srv *httptest.Server) {
	t.Helper()
	saved := gemini.BaseURL
	gemini.BaseURL = srv.URL
	t.Cleanup(func() { gemini.BaseURL = saved })
}

// withGeminiHooks 接上 main.go 启动时注入的消息转换钩子（否则 gemini 客户端拒绝 OpenAI 格式请求）。
func withGeminiHooks(t *testing.T) {
	t.Helper()
	previousPrepare, previousConvert := gemini.PrepareRequestMessages, gemini.ConvertMessages
	gemini.PrepareRequestMessages = messages.PrepareRequestMessagesCtx
	gemini.ConvertMessages = messages.ConvertOpenAIMessages
	t.Cleanup(func() {
		gemini.PrepareRequestMessages = previousPrepare
		gemini.ConvertMessages = previousConvert
	})
}

func newTestRuntime(t *testing.T, models ...string) *Runtime {
	t.Helper()
	withGeminiHooks(t)
	if len(models) == 0 {
		models = []string{"gemini-2.5-flash"}
	}
	pool := keypool.New()
	pool.SetKeys([]string{"test-key"})
	return NewRuntime(pool, cache.NewManager(60, 16), active.NewManager(), func() []string { return models })
}

func openAIRequest(model string, stream bool) *core.Request {
	req := core.NewOpenAIRequest(&core.ChatCompletionRequest{
		Model:    model,
		Messages: []map[string]any{{"role": "user", "content": "hi"}},
		Stream:   stream,
	})
	return req
}

func TestStreamRetriesQuotaErrorBeforeOutput(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, "data: {\"error\":{\"code\":429,\"message\":\"busy\"}}\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"retry worked\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv)
	withSettings(t, func(s *config.Settings) {
		s.FakeStreaming = false
		s.MaxRetryNum = 2
		s.PvpMode = false
		s.APIKeyDailyLimit = 100
	})
	rt := newTestRuntime(t)
	rt.Keys.SetKeys([]string{"inline-quota-first", "inline-quota-second"})
	result, err := rt.HandleAistudioChat(t.Context(), openAIRequest("gemini-2.5-flash", true), nil)
	if err != nil || result == nil || result.Stream == nil {
		t.Fatalf("result = %v, err = %v", result, err)
	}
	defer result.Stream.Close()
	body, err := io.ReadAll(result.Stream)
	if err != nil || calls.Load() != 2 || !strings.Contains(string(body), "retry worked") || strings.Contains(string(body), `"error"`) {
		t.Fatalf("calls = %d, stream = %s, err = %v", calls.Load(), body, err)
	}
}

// ---- 缓存键 ----

func TestGenerateCacheKeyDeterministic(t *testing.T) {
	first := openAIRequest("gemini-2.5-flash", false)
	second := openAIRequest("gemini-2.5-flash", false)
	keyA := testRequestCacheKey(first, false)
	keyB := testRequestCacheKey(second, false)
	if keyA != keyB {
		t.Fatalf("same request must produce the same key: %q != %q", keyA, keyB)
	}
	if len(keyA) != 64 {
		t.Fatalf("cache key must be 64 hex chars, got %q", keyA)
	}
	if keyA == testRequestCacheKey(openAIRequest("other-model", false), false) {
		t.Fatal("different model must produce a different key")
	}
	// 协议不同 → 键不同。
	if keyA == testRequestCacheKey(first, true) {
		t.Fatal("gemini protocol must produce a different key")
	}
}

func TestGenerateCacheKeyMessagesAndParams(t *testing.T) {
	base := openAIRequest("gemini-2.5-flash", false)
	baseKey := testRequestCacheKey(base, false)

	withTemp := openAIRequest("gemini-2.5-flash", false)
	withTemp.OpenAI.Temperature = floatPtr(0.9)
	if testRequestCacheKey(withTemp, false) == baseKey {
		t.Fatal("temperature must affect the cache key")
	}

	otherMessages := openAIRequest("gemini-2.5-flash", false)
	otherMessages.OpenAI.Messages = []map[string]any{{"role": "user", "content": "different"}}
	if testRequestCacheKey(otherMessages, false) == baseKey {
		t.Fatal("messages must affect the cache key")
	}

	// 流式标志不参与缓存键（Python 行为）。
	streaming := openAIRequest("gemini-2.5-flash", true)
	if testRequestCacheKey(streaming, false) != baseKey {
		t.Fatal("stream flag must not affect the cache key")
	}
}

func TestCacheKeyIncludesHistoryEvenWithCacheDisabled(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.MaxCacheEntries = 0; s.CacheExpiryTime = 0 })
	request := func(prefix string) *core.Request {
		req := openAIRequest("gemini-2.5-flash", false)
		req.OpenAI.Messages = []map[string]any{
			{"role": "user", "content": prefix},
			{"role": "assistant", "content": "ok"},
			{"role": "user", "content": "same latest turn"},
		}
		return req
	}
	if testRequestCacheKey(request("context A"), false) == testRequestCacheKey(request("context B"), false) {
		t.Fatal("different conversations must have different keys even when response caching is disabled")
	}
}

func TestGenerateCacheKeyGeminiPayload(t *testing.T) {
	payload := map[string]any{
		"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
		"generationConfig": map[string]any{"temperature": 0.2},
	}
	req := core.NewGeminiRequest(payload, "gemini-2.5-flash", false, "v1beta")
	first := testRequestCacheKey(req, true)
	second := testRequestCacheKey(req, true)
	if first != second {
		t.Fatal("gemini cache key must be stable")
	}
	payload["generationConfig"] = map[string]any{"temperature": 0.9}
	changed := core.NewGeminiRequest(payload, "gemini-2.5-flash", false, "v1beta")
	if testRequestCacheKey(changed, true) == first {
		t.Fatal("generationConfig must affect the gemini cache key")
	}
	withContext := core.NewGeminiRequest(map[string]any{
		"generationConfig": payload["generationConfig"], "contents": payload["contents"],
		"cachedContent": "cachedContents/context",
	}, "gemini-2.5-flash", false, "v1beta")
	if testRequestCacheKey(withContext, true) == testRequestCacheKey(changed, true) {
		t.Fatal("cached Gemini context must affect the request key")
	}
}

// ---- fnmatch / User-Agent ----

func TestFnmatchCase(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		want    bool
	}{
		{"curl/8.0", "curl/*", true},
		{"curl/8.0", "Curl/*", false},
		{"python-requests/2.31", "python-requests/*", true},
		{"abc", "a?c", true},
		{"abc", "a[bd]c", true},
		{"abc", "a[!bd]c", false},
		{"abc", "a[!x]c", true},
		{"a.c", "a.c", true},
		{"abc", "a.c", false},
	}
	for _, tc := range cases {
		if got := fnmatch.MatchCase(tc.name, tc.pattern); got != tc.want {
			t.Errorf("fnmatchCase(%q, %q) = %v, want %v", tc.name, tc.pattern, got, tc.want)
		}
	}
}

func TestVerifyUserAgent(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.WhitelistUserAgent = nil })
	rt := newTestRuntime(t)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	request.Header.Set("User-Agent", "anything")
	if !rt.VerifyUserAgent(request) {
		t.Fatal("empty whitelist must allow every client")
	}

	withSettings(t, func(s *config.Settings) { s.WhitelistUserAgent = []string{"curl/*"} })
	allowed := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	allowed.Header.Set("User-Agent", "CURL/8.0")
	if !rt.VerifyUserAgent(allowed) {
		t.Fatal("UA must be lowercased before matching")
	}
	denied := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	denied.Header.Set("User-Agent", "python-requests/2.31")
	if rt.VerifyUserAgent(denied) {
		t.Fatal("non matching UA must be rejected")
	}
	err := rt.CheckUserAgent(denied)
	if err == nil || err.Error() != "Not allowed client" {
		t.Fatalf("error = %v", err)
	}
	var httpErr *HTTPError
	if !asHTTPError(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %v", httpErr)
	}
}

func asHTTPError(err error, target **HTTPError) bool {
	httpErr, ok := err.(*HTTPError)
	if ok {
		*target = httpErr
	}
	return ok
}

// ---- 模型列表 ----

func TestFilterModelNames(t *testing.T) {
	if got := filterModelNames([]string{"a", "b"}, []string{"b"}, []string{"a"}); len(got) != 1 || got[0] != "b" {
		t.Fatalf("whitelist wins: %v", got)
	}
	if got := filterModelNames([]string{"a", "b"}, nil, []string{"a"}); len(got) != 1 || got[0] != "b" {
		t.Fatalf("blocked filter: %v", got)
	}
}

// ---- 假流式 ----

func TestKeepalivePayload(t *testing.T) {
	openaiReq := openAIRequest("gemini-2.5-flash", true)
	payload := keepalivePayload(openaiReq, false)
	choices := core.GetSlice(payload, "choices")
	if len(choices) != 1 {
		t.Fatalf("choices = %v", payload)
	}
	delta := core.AsMap(core.AsMap(choices[0])["delta"])
	// Python 的 `if content:` 让空 content 的 delta 变成 {}（不写 content 字段）。
	if _, hasContent := delta["content"]; hasContent {
		t.Fatalf("keepalive delta must be empty: %v", delta)
	}
	sse := core.SSEData(payload)
	if !strings.HasPrefix(sse, "data: ") || !strings.HasSuffix(sse, "\n\n") {
		t.Fatalf("sse framing = %q", sse)
	}
	if strings.Count(sse, "\n\n") != 1 {
		t.Fatalf("sse must contain exactly one blank line: %q", sse)
	}

	geminiReq := core.NewGeminiRequest(map[string]any{"contents": []any{}}, "gemini-2.5-flash", true, "v1beta")
	geminiPayload := keepalivePayload(geminiReq, true)
	if _, ok := geminiPayload["candidates"]; !ok {
		t.Fatalf("gemini keepalive payload = %v", geminiPayload)
	}
}

func TestJitteredIntervalBounds(t *testing.T) {
	for i := 0; i < 50; i++ {
		got := jitteredInterval(1.0)
		if got < 700*time.Millisecond || got > 1300*time.Millisecond {
			t.Fatalf("jitter out of range: %v", got)
		}
	}
	if got := jitteredInterval(0); got != 50*time.Millisecond {
		t.Fatalf("zero interval floor = %v", got)
	}
}

// ---- 批次记账 ----

func doneTask(apiKey, status string, response *core.GeminiResponse) *keyedTask {
	task := &keyedTask{apiKey: apiKey, status: status, response: response, done: make(chan struct{})}
	close(task.done)
	return task
}

func newBatch(tasks ...*keyedTask) *keyedBatch {
	batch := &keyedBatch{tasks: tasks, ready: make(chan *keyedTask, len(tasks)+4), cancel: func() {}}
	return batch
}

func TestRunNonstreamBatchUntilSuccessSuccess(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.MaxEmptyResponses = 5 })
	rt := newTestRuntime(t)
	response := core.WrapGemini(map[string]any{
		"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hello"}}}, "finishReason": "STOP"}},
	})
	empty := doneTask("k1", "empty", nil)
	success := doneTask("k2", "success", response)
	batch := newBatch(empty, success)
	batch.ready <- empty
	batch.ready <- success

	outcome := rt.runNonstreamBatchUntilSuccess(context.Background(), batch, len(batch.tasks), openAIRequest("gemini-2.5-flash", false), false, 0, 0, false)
	if !outcome.success || outcome.result == nil {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.emptyResponseCount != 1 {
		t.Fatalf("empty count = %d", outcome.emptyResponseCount)
	}
	if !outcome.hasEmpty {
		t.Fatal("hasEmpty must be true")
	}
	if !strings.Contains(string(outcome.result.Body), "hello") {
		t.Fatalf("body = %s", outcome.result.Body)
	}
	if outcome.result.chatPayload == nil {
		t.Fatal("chat response must be retained for protocol converters")
	}
}

func TestRunNonstreamBatchUntilSuccessAllEmpty(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.MaxEmptyResponses = 5 })
	rt := newTestRuntime(t)
	first := doneTask("k1", "empty", nil)
	second := doneTask("k2", "error", nil)
	batch := newBatch(first, second)
	batch.ready <- first
	batch.ready <- second

	outcome := rt.runNonstreamBatchUntilSuccess(context.Background(), batch, len(batch.tasks), openAIRequest("gemini-2.5-flash", false), false, 2, 0, false)
	if outcome.success {
		t.Fatal("must not succeed")
	}
	if outcome.emptyResponseCount != 3 {
		t.Fatalf("empty count = %d", outcome.emptyResponseCount)
	}
}

func TestRunNonstreamBatchUntilSuccessTimeout(t *testing.T) {
	rt := newTestRuntime(t)
	pending := &keyedTask{apiKey: "k1", done: make(chan struct{})}
	batch := newBatch(pending)

	outcome := rt.runNonstreamBatchUntilSuccess(context.Background(), batch, len(batch.tasks), openAIRequest("gemini-2.5-flash", false), false, 0, 10*time.Millisecond, true)
	if !outcome.pending || outcome.remaining != 1 {
		t.Fatalf("outcome = %+v", outcome)
	}
}

func TestNonstreamBatchWaitsForCompletedButUncollectedTask(t *testing.T) {
	rt := newTestRuntime(t)
	req := openAIRequest("gemini-2.5-flash", false)
	first := doneTask("k1", "empty", nil)
	second := doneTask("k2", "success", core.WrapGemini(map[string]any{
		"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "winner"}}}}},
	}))
	batch := newBatch(first, second)
	batch.ready <- first

	outcome := rt.runNonstreamBatchUntilSuccess(t.Context(), batch, len(batch.tasks), req, false, 0, time.Millisecond, true)
	if !outcome.pending || outcome.remaining != 1 || outcome.emptyResponseCount != 1 {
		t.Fatalf("batch must still wait for the second task: %+v", outcome)
	}
	batch.ready <- second
	outcome = rt.runNonstreamBatchUntilSuccess(t.Context(), batch, outcome.remaining, req, false, outcome.emptyResponseCount, 0, true)
	if !outcome.success || !strings.Contains(outcome.body, "winner") {
		t.Fatalf("completed result lost: %+v", outcome)
	}
}

func TestRunNonstreamBatchUntilSuccessSerializesJSON(t *testing.T) {
	rt := newTestRuntime(t)
	response := core.WrapGemini(map[string]any{
		"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hi"}}}, "finishReason": "STOP"}},
	})
	task := doneTask("k1", "success", response)
	batch := newBatch(task)
	batch.ready <- task

	outcome := rt.runNonstreamBatchUntilSuccess(context.Background(), batch, len(batch.tasks), openAIRequest("gemini-2.5-flash", false), false, 0, 0, true)
	if !outcome.success || outcome.result != nil {
		t.Fatalf("serialized outcome must not build ChatResult: %+v", outcome)
	}
	if !strings.HasPrefix(outcome.body, "{") {
		t.Fatalf("body = %q", outcome.body)
	}
}

// ---- 错误体 ----

func TestErrorHelpers(t *testing.T) {
	if got := geminiJSONResult(map[string]any{"error": map[string]any{"message": "x"}}).StatusCode; got != http.StatusServiceUnavailable {
		t.Fatalf("Gemini error status = %d", got)
	}
	if got := geminiJSONResult(map[string]any{"candidates": []any{}}).StatusCode; got != http.StatusOK {
		t.Fatalf("Gemini success status = %d", got)
	}
	if got := errorStatusFromMap(map[string]any{"error": map[string]any{"code": float64(429)}}); got != 429 {
		t.Fatalf("status = %d", got)
	}
	if got := errorStatusFromMap(map[string]any{"error": map[string]any{"type": "rate_limit_error"}}); got != http.StatusTooManyRequests {
		t.Fatalf("status = %d", got)
	}
	if got := errorStatusFromMap(map[string]any{}); got != http.StatusBadGateway {
		t.Fatalf("status = %d", got)
	}
	if got := errorMessageFromBody([]byte("data: {\"error\":{\"message\":\"boom\"}}\n\n")); got != "boom" {
		t.Fatalf("message = %q", got)
	}
	if got := errorMessageFromMap(map[string]any{}); got != "Upstream service error" {
		t.Fatalf("message = %q", got)
	}
}

func TestDetailResult(t *testing.T) {
	result := detailResult(http.StatusBadRequest, "无效的模型")
	if result.StatusCode != http.StatusBadRequest || result.ContentType != "application/json" {
		t.Fatalf("result = %+v", result)
	}
	if string(result.Body) != `{"detail":"无效的模型"}` {
		t.Fatalf("body = %s", result.Body)
	}
	validation := validationResult(&validationError{})
	if validation.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", validation.StatusCode)
	}
}

// validationError 模拟 messages.ValidationError 的形态。
type validationError struct{}

func (e *validationError) Error() string { return "Invalid request messages: bad" }

// ---- 入参归一化 ----

func TestNormalizeChatInput(t *testing.T) {
	two := openAIRequest("gemini-2.5-flash", false)
	two.OpenAI.N = intPtr(2)
	result := normalizeChatInput(two)
	if result == nil || result.StatusCode != http.StatusBadRequest {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(string(result.Body), "n=1") {
		t.Fatalf("body = %s", result.Body)
	}
	if result := normalizeChatInput(openAIRequest("gemini-2.5-flash", false)); result != nil {
		t.Fatalf("valid request must pass: %+v", result)
	}
	geminiReq := core.NewGeminiRequest(map[string]any{"contents": []any{}}, "gemini-2.5-flash", false, "v1beta")
	if result := normalizeChatInput(geminiReq); result != nil {
		t.Fatalf("gemini format must be skipped: %+v", result)
	}
}

// ---- 协议适配（非流式） ----

func TestAdaptClaudeResultUsesChatResponse(t *testing.T) {
	rt := newTestRuntime(t)
	response := core.WrapGemini(map[string]any{
		"candidates":    []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hello"}}}, "finishReason": "STOP"}},
		"usageMetadata": map[string]any{"promptTokenCount": 1, "candidatesTokenCount": 2, "totalTokenCount": 3},
	})
	result := jsonResult(200, openai.FromGeminiWithOptions(context.Background(), response, "gemini-2.5-flash", openai.ConvertOptions{Stream: false}))

	adapted := rt.adaptClaudeResult(context.Background(), result, "gemini-2.5-flash")
	if adapted.StatusCode != 200 || adapted.ContentType != "application/json" {
		t.Fatalf("adapted = %+v", adapted)
	}
	if !strings.Contains(string(adapted.Body), `"type":"message"`) || !strings.Contains(string(adapted.Body), "hello") {
		t.Fatalf("body = %s", adapted.Body)
	}
}

func TestAdaptClaudeResultErrorBody(t *testing.T) {
	rt := newTestRuntime(t)
	result := jsonResult(http.StatusServiceUnavailable, map[string]any{
		"error": map[string]any{"message": "The model is currently overloaded. Please try again later.", "code": 503},
	})
	adapted := rt.adaptClaudeResult(context.Background(), result, "gemini-2.5-flash")
	if adapted.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d", adapted.StatusCode)
	}
	body := string(adapted.Body)
	if !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, "overloaded") {
		t.Fatalf("body = %s", body)
	}
}

func TestProtocolAdaptsLocalValidationError(t *testing.T) {
	rt := newTestRuntime(t)
	result := detailResult(http.StatusBadRequest, "无效的模型")
	for _, got := range []*ChatResult{
		rt.adaptClaudeResult(t.Context(), result, ""),
		rt.adaptResponsesResult(t.Context(), result, "", nil),
	} {
		if got.StatusCode != http.StatusBadRequest || !strings.Contains(string(got.Body), `"error"`) ||
			!strings.Contains(string(got.Body), "无效的模型") {
			t.Fatalf("status=%d body=%s", got.StatusCode, got.Body)
		}
	}
}

func TestAdaptResponsesResultErrorBody(t *testing.T) {
	rt := newTestRuntime(t)
	result := jsonResult(http.StatusBadGateway, map[string]any{
		"error": map[string]any{"message": "boom", "code": 502},
	})
	adapted := rt.adaptResponsesResult(context.Background(), result, "gemini-2.5-flash", map[string]any{"model": "gemini-2.5-flash"})
	if adapted.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d", adapted.StatusCode)
	}
	body := string(adapted.Body)
	if !strings.Contains(body, `"error"`) || !strings.Contains(body, "boom") {
		t.Fatalf("body = %s", body)
	}
}

// ---- 端到端（httptest + gemini.BaseURL 覆盖） ----

const fakeGeminiCompletion = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15},"modelVersion":"gemini-2.5-flash"}`

func TestHandleAistudioChatNonStream(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.WhitelistModels = nil
		s.FakeStreaming = false
		s.NonstreamKeepaliveEnabled = false
		s.PublicMode = false
		s.EnableVertex = false
		s.MaxRetryNum = 1
	})
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fakeGeminiCompletion))
	}))
	defer srv.Close()
	withBaseURL(t, srv)

	rt := newTestRuntime(t)
	result, err := rt.HandleAistudioChat(context.Background(), openAIRequest("gemini-2.5-flash", false),
		httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.StatusCode != 200 {
		t.Fatalf("status = %d, body = %s", result.StatusCode, result.Body)
	}
	if !strings.HasPrefix(gotPath, "/v1beta/models/gemini-2.5-flash") {
		t.Fatalf("upstream path = %q", gotPath)
	}
	body := string(result.Body)
	if !strings.Contains(body, `"choices"`) || !strings.Contains(body, "Hello") {
		t.Fatalf("body = %s", body)
	}
}

func TestHandleAistudioChatUnknownModel(t *testing.T) {
	rt := newTestRuntime(t)
	result, err := rt.HandleAistudioChat(context.Background(), openAIRequest("nope", false),
		httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d", result.StatusCode)
	}
	if string(result.Body) != `{"detail":"无效的模型"}` {
		t.Fatalf("body = %s", result.Body)
	}
}

func TestClaudeKeepsVertexModelVariants(t *testing.T) {
	previous, previousHandler := config.Get(), VertexHandler
	t.Cleanup(func() {
		config.Set(previous)
		VertexHandler = previousHandler
	})
	config.Update(func(s *config.Settings) {
		s.EnableVertex = true
		s.ClaudeModelAliases = nil
		s.ClaudeDefaultModel = "gemini-fallback"
	})

	var upstreamModel string
	VertexHandler = func(_ context.Context, _ *http.Request, req *core.Request) (*ChatResult, error) {
		upstreamModel = req.Model
		return jsonResult(http.StatusOK, map[string]any{"choices": []any{
			map[string]any{"message": map[string]any{"role": "assistant", "content": "hello"}, "finish_reason": "stop"},
		}}), nil
	}
	rt := NewRuntime(nil, nil, nil, nil)
	for _, tc := range []struct {
		model, want string
	}{
		{"[PAY]gemini-2.5-pro-openai", "[PAY]gemini-2.5-pro-openai"},
		{"[EXPRESS] gemini-2.5-flash", "[EXPRESS] gemini-2.5-flash"},
		{"claude-example", "gemini-fallback"},
	} {
		result, err := rt.HandleClaudeMessagesRequest(t.Context(), map[string]any{
			"model": tc.model, "max_tokens": 32, "messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}, nil)
		if err != nil || result.StatusCode != http.StatusOK || upstreamModel != tc.want {
			t.Errorf("Claude model %q: routed = %q, want %q; response = %+v, err = %v", tc.model, upstreamModel, tc.want, result, err)
		}
	}
}

func TestAistudioChatUsesPinnedSearchModelAvailability(t *testing.T) {
	previous, previousModels := config.Get(), gemini.GetAvailableModels()
	t.Cleanup(func() {
		config.Set(previous)
		gemini.SetAvailableModels(previousModels)
	})
	config.Update(func(s *config.Settings) {
		s.Search.SearchMode = true
		s.Search.SearchPrompt = ""
		s.NonstreamKeepaliveEnabled = false
		s.MaxRetryNum = 1
	})
	gemini.SetAvailableModels([]string{"gemini-2.5-flash"})
	rt := newTestRuntime(t)
	rt.AvailableModels = nil
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/gemini-2.5-flash:generateContent") {
			t.Errorf("upstream path = %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, fakeGeminiCompletion)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv)
	ctx := config.WithGenerationSettings(t.Context())
	config.Update(func(s *config.Settings) { s.Search.SearchMode = false })
	alias := "gemini-2.5-flash-search"
	pinned, err := rt.HandleAistudioChat(ctx, openAIRequest(alias, false), nil)
	if err != nil || pinned.StatusCode != http.StatusOK {
		t.Fatalf("pinned request lost search model: %+v, %v", pinned, err)
	}
	live, err := rt.HandleAistudioChat(t.Context(), openAIRequest(alias, false), nil)
	if err != nil || live.StatusCode != http.StatusBadRequest {
		t.Fatalf("next request should see disabled search mode: %+v, %v", live, err)
	}
}

func TestHandleAistudioChatGeminiPayloadRequired(t *testing.T) {
	rt := newTestRuntime(t)
	req := core.NewGeminiRequest(nil, "gemini-2.5-flash", false, "v1beta")
	result, err := rt.HandleAistudioChat(context.Background(), req, httptest.NewRequest(http.MethodPost, "/v1beta/models/x:generateContent", nil))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.StatusCode != http.StatusBadRequest || !strings.Contains(string(result.Body), "payload") {
		t.Fatalf("result = %+v %s", result, result.Body)
	}
}

func TestHandleAistudioChatStream(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.WhitelistModels = nil
		s.FakeStreaming = false
		s.PublicMode = false
		s.MaxRetryNum = 1
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"He\"}]}}]}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"llo\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"totalTokenCount\":3}}\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()
	withBaseURL(t, srv)

	rt := newTestRuntime(t)
	result, err := rt.HandleAistudioChat(context.Background(), openAIRequest("gemini-2.5-flash", true),
		httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.Stream == nil || result.ContentType != "text/event-stream" {
		t.Fatalf("result = %+v", result)
	}
	body, err := io.ReadAll(result.Stream)
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	_ = result.Stream.Close()
	text := string(body)
	if !strings.Contains(text, "He") || !strings.Contains(text, "llo") {
		t.Fatalf("stream body = %q", text)
	}
	if !strings.HasSuffix(text, "data: [DONE]\n\n") {
		t.Fatalf("stream must end with [DONE]: %q", text)
	}
}

func TestConcurrentRequestsShareOneProcessingTask(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.ConcurrentRequests = 1
		s.MaxRetryNum = 1
		s.NonstreamKeepaliveEnabled = false
	})
	rt := newTestRuntime(t)
	rt.Keys.SetKeys([]string{"coalescing-test-key"})
	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"shared response"}]},"finishReason":"STOP"}]}`)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv)

	const requests = 16
	start := make(chan struct{})
	type joined struct {
		task  *processingTask
		owner bool
	}
	results := make(chan joined, requests)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for range requests {
		go func() {
			<-start
			req := openAIRequest("gemini-2.5-flash", false)
			task, owner := rt.startOrJoinTask(ctx, req, testRequestCacheKey(req, false), false)
			results <- joined{task: task, owner: owner}
		}()
	}
	close(start)

	first := <-results
	owners := 0
	if first.owner {
		owners++
	}
	for i := 1; i < requests; i++ {
		result := <-results
		if result.owner {
			owners++
		}
		if result.task != first.task {
			t.Error("identical requests joined different tasks")
		}
	}
	close(unblock)
	if owners != 1 {
		t.Errorf("started %d tasks, want 1", owners)
	}
	select {
	case <-first.task.done:
		if first.task.err != nil || first.task.result == nil || !strings.Contains(string(first.task.result.Body), "shared response") {
			t.Errorf("upstream task failed: %+v, %v", first.task.result, first.task.err)
		}
	case <-ctx.Done():
		t.Fatal("upstream task didn't finish")
	}
}

func TestCoalescedRequestCancellation(t *testing.T) {
	for _, leaveFollower := range []bool{false, true} {
		name := "last waiter cancels upstream"
		if leaveFollower {
			name = "follower survives leader cancellation"
		}
		t.Run(name, func(t *testing.T) {
			withSettings(t, func(s *config.Settings) {
				s.ConcurrentRequests = 1
				s.MaxRetryNum = 1
				s.NonstreamKeepaliveEnabled = false
				s.PublicMode = false
			})
			rt := newTestRuntime(t)
			rt.Keys.SetStats(stats.NewManager())
			var calls atomic.Int32
			started := make(chan struct{})
			upstreamDone := make(chan error, 1)
			unblock := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if calls.Add(1) != 1 {
					t.Error("identical requests started additional upstream calls")
					http.Error(w, "unexpected upstream call", http.StatusInternalServerError)
					return
				}
				close(started)
				select {
				case <-unblock:
					_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"shared response"}]},"finishReason":"STOP"}]}`)
				case <-r.Context().Done():
				}
				upstreamDone <- r.Context().Err()
			}))
			withBaseURL(t, srv)
			t.Cleanup(srv.Close)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			leaderCtx, cancelLeader := context.WithCancel(ctx)
			defer cancelLeader()
			leaderDone := make(chan error, 1)
			go func() {
				_, err := rt.HandleAistudioChat(leaderCtx, openAIRequest("gemini-2.5-flash", false), nil)
				leaderDone <- err
			}()
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("leader did not start an upstream call")
			}
			key := testRequestCacheKey(openAIRequest("gemini-2.5-flash", false), false)
			rt.mu.Lock()
			task := rt.tasks[key]
			rt.mu.Unlock()
			if task == nil {
				t.Fatal("shared task is missing")
			}

			type response struct {
				result *ChatResult
				err    error
			}
			followerDone := make(chan response, 1)
			if leaveFollower {
				go func() {
					result, err := rt.HandleAistudioChat(ctx, openAIRequest("gemini-2.5-flash", false), nil)
					followerDone <- response{result, err}
				}()
				ticker := time.NewTicker(time.Millisecond)
				defer ticker.Stop()
				for {
					rt.mu.Lock()
					waiters := task.waiters
					rt.mu.Unlock()
					if waiters == 2 {
						break
					}
					select {
					case <-ticker.C:
					case <-ctx.Done():
						t.Fatal("follower did not join the shared task")
					}
				}
			}

			cancelLeader()
			select {
			case err := <-leaderDone:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("leader returned %v, want context cancellation", err)
				}
			case <-ctx.Done():
				t.Fatal("leader did not return after cancellation")
			}
			if leaveFollower {
				close(unblock)
				select {
				case reply := <-followerDone:
					if reply.err != nil || reply.result == nil || !strings.Contains(string(reply.result.Body), "shared response") {
						t.Fatalf("follower did not get the shared response: %v", reply.err)
					}
				case <-ctx.Done():
					t.Fatal("follower did not finish")
				}
			}
			select {
			case err := <-upstreamDone:
				if leaveFollower && err != nil || !leaveFollower && !errors.Is(err, context.Canceled) {
					t.Fatalf("unexpected upstream cancellation state: %v", err)
				}
			case <-ctx.Done():
				t.Fatal("upstream request did not finish")
			}
			select {
			case <-task.done:
			case <-ctx.Done():
				t.Fatal("shared task did not finish")
			}
			if rt.Active.Len() != 0 || calls.Load() != 1 {
				t.Fatal("shared task was retained or duplicated")
			}
		})
	}
}

func TestProtocolKeepaliveForwardsHeartbeatBeforeResult(t *testing.T) {
	rt := newTestRuntime(t)
	for _, tc := range []struct {
		name, marker string
		adapt        func(*ChatResult) *ChatResult
	}{
		{"Claude", `"type":"message"`, func(result *ChatResult) *ChatResult {
			return rt.adaptClaudeResult(t.Context(), result, "gemini-2.5-flash")
		}},
		{"Responses", `"object":"response"`, func(result *ChatResult) *ChatResult {
			return rt.adaptResponsesResult(t.Context(), result, "gemini-2.5-flash", nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, upstream := io.Pipe()
			t.Cleanup(func() { _ = src.Close() })
			t.Cleanup(func() { _ = upstream.Close() })
			adapted := make(chan *ChatResult, 1)
			go func() {
				adapted <- tc.adapt(&ChatResult{StatusCode: 200, ContentType: "application/json", Stream: src})
			}()
			var result *ChatResult
			select {
			case result = <-adapted:
			case <-time.After(time.Second):
				t.Fatal("adapter blocked before returning the downstream stream")
			}
			t.Cleanup(func() { _ = result.Stream.Close() })

			first := make(chan string, 1)
			go func() {
				var b [1]byte
				n, _ := io.ReadFull(result.Stream, b[:])
				first <- string(b[:n])
			}()
			go func() { _, _ = io.WriteString(upstream, "\n") }()
			select {
			case got := <-first:
				if got != "\n" {
					t.Fatalf("heartbeat = %q", got)
				}
			case <-time.After(time.Second):
				t.Fatal("heartbeat waited for the final JSON")
			}

			go func() {
				defer upstream.Close()
				_, _ = io.WriteString(upstream, `{"model":"gemini-2.5-flash","choices":[{"message":{"content":"hi"},"finish_reason":"stop"}]}`)
			}()
			body, err := io.ReadAll(result.Stream)
			if err != nil || !strings.Contains(string(body), tc.marker) || !strings.Contains(string(body), `"hi"`) {
				t.Fatalf("final response = %q, err=%v", body, err)
			}
		})
	}
}

func testRequestCacheKey(req *core.Request, isGemini bool) string {
	return buildRequestCacheKey(req, isGemini, config.CurrentGenerationSettings(context.Background()))
}

func TestRequestCacheKeyUsesPinnedGenerationSettings(t *testing.T) {
	old := config.Get()
	t.Cleanup(func() { config.Set(old) })

	ctx := config.WithGenerationSettings(context.Background())
	req := openAIRequest("gemini-2.5-flash", false)
	before := buildRequestCacheKey(req, false, config.CurrentGenerationSettings(ctx))
	config.Update(func(s *config.Settings) { s.DebugMode = !s.DebugMode })
	if before != testRequestCacheKey(req, false) {
		t.Fatal("debug settings invalidated response cache")
	}
	config.Update(func(s *config.Settings) { s.EnableThinking = !s.EnableThinking })
	if before == testRequestCacheKey(req, false) {
		t.Fatal("thinking change reused previous cache key")
	}
	if before != buildRequestCacheKey(req, false, config.CurrentGenerationSettings(ctx)) {
		t.Fatal("in-flight request lost its generation settings")
	}
}

func TestProtocolAdaptersReportInvalidSSE(t *testing.T) {
	rt := newTestRuntime(t)
	for _, tc := range []struct {
		name, failure, success string
		adapt                  func(*ChatResult) *ChatResult
	}{
		{"Responses", "event: response.failed", "event: response.completed", func(result *ChatResult) *ChatResult {
			return rt.adaptResponsesResult(t.Context(), result, "gemini-2.5-flash", nil)
		}},
		{"Claude", "event: error", "event: message_stop", func(result *ChatResult) *ChatResult {
			return rt.adaptClaudeResult(t.Context(), result, "gemini-2.5-flash")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := tc.adapt(&ChatResult{
				StatusCode: http.StatusOK, ContentType: "text/event-stream",
				Stream: newStringStream(`data: {"choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":"stop"}]}` +
					"\n\ndata: {invalid}\n\n"),
			})
			defer result.Stream.Close()
			data, err := io.ReadAll(result.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "partial") || !strings.Contains(string(data), tc.failure) ||
				strings.Contains(string(data), tc.success) {
				t.Fatalf("stream ended with the wrong terminal event: %s", data)
			}
		})
	}
}
