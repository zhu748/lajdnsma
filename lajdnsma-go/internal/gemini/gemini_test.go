package gemini

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/upstreamerr"
)

// ---- 测试辅助 ----

func f64(v float64) *float64 { return &v }
func intPtr(v int) *int      { return &v }

// withSettings 在测试期间替换全局配置快照（克隆后修改，结束时恢复）。
func withSettings(t *testing.T, mutate func(s *config.Settings)) {
	t.Helper()
	old := config.Get()
	s := old.Clone()
	mutate(s)
	config.Set(s)
	t.Cleanup(func() { config.Set(old) })
}

func withBaseURL(t *testing.T, srv *httptest.Server) {
	t.Helper()
	old := BaseURL
	BaseURL = srv.URL
	t.Cleanup(func() { BaseURL = old })
}

func withHooks(t *testing.T, prepare func(context.Context, *core.Request) (bool, []map[string]any, map[string]any, string, error),
	convert func([]map[string]any, bool, string, bool) ([]map[string]any, map[string]any, error),
	convertFull func([]map[string]any, bool, string, bool) ([]map[string]any, map[string]any, string, error)) {
	t.Helper()
	oldPrepare, oldConvert, oldFull := PrepareRequestMessages, ConvertMessages, ConvertMessagesFull
	PrepareRequestMessages, ConvertMessages, ConvertMessagesFull = prepare, convert, convertFull
	t.Cleanup(func() { PrepareRequestMessages, ConvertMessages, ConvertMessagesFull = oldPrepare, oldConvert, oldFull })
}

func assertJSONEq(t *testing.T, name string, got, want any) {
	t.Helper()
	g, err := core.MarshalJSON(got)
	if err != nil {
		t.Fatalf("%s: marshal got: %v", name, err)
	}
	w, err := core.MarshalJSON(want)
	if err != nil {
		t.Fatalf("%s: marshal want: %v", name, err)
	}
	if string(g) != string(w) {
		t.Errorf("%s mismatch\n got: %s\nwant: %s", name, g, w)
	}
}

// sampleOpenAIRequest 构造一个覆盖 temperature / max_tokens / tools / tool_choice / response_format 的 OpenAI 请求。
func sampleOpenAIRequest(model string) *core.Request {
	return core.NewOpenAIRequest(&core.ChatCompletionRequest{
		Model:       model,
		Messages:    []map[string]any{{"role": "user", "content": "hello"}},
		Temperature: f64(0.3),
		MaxTokens:   intPtr(256),
		TopP:        f64(0.9),
		TopK:        f64(40),
		N:           intPtr(1),
		Stop:        "END",
		ResponseFormat: map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   "answer",
				"strict": true,
				"schema": map[string]any{
					"type":                 "object",
					"properties":           map[string]any{"a": map[string]any{"type": "string", "default": "x"}},
					"required":             []any{"a"},
					"additionalProperties": false,
				},
			},
		},
		Tools: []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":        "f",
				"description": "d",
				"parameters": map[string]any{
					"type":                 "object",
					"properties":           map[string]any{"a": map[string]any{"type": "string", "$schema": "bad"}},
					"required":             []any{"a"},
					"additionalProperties": false,
				},
			},
		}},
		ToolChoice:      map[string]any{"type": "function", "function": map[string]any{"name": "f"}},
		ReasoningEffort: "medium",
	})
}

var sampleSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{"a": map[string]any{"type": "string"}},
	"required":   []any{"a"},
}

// ---- (1) OpenAI 格式请求的构建 ----

func TestBuildRequestDataOpenAIFormat(t *testing.T) {
	t.Setenv("SAFETY_MODE", "off_all")
	withSettings(t, func(s *config.Settings) {
		s.EnableThinking = true
		s.MaxThinking = false // 请求自带 thinkingBudget 原样透传
		s.Search.SearchMode = false
	})
	withHooks(t, nil,
		func(msgs []map[string]any, useSystemPrompt bool, model string, skip bool) ([]map[string]any, map[string]any, error) {
			if !useSystemPrompt || model != "gemini-2.5-flash" || skip {
				t.Errorf("unexpected convert args: useSystemPrompt=%v model=%s skip=%v", useSystemPrompt, model, skip)
			}
			return []map[string]any{{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
				map[string]any{"parts": []any{map[string]any{"text": "sys"}}}, nil
		}, nil)

	req := sampleOpenAIRequest("gemini-2.5-flash")
	apiVersion, url, body, headers, err := NewClient().BuildRequestData(context.Background(), req, "test-key")
	if err != nil {
		t.Fatalf("BuildRequestData: %v", err)
	}
	if apiVersion != "v1beta" {
		t.Errorf("apiVersion = %q, want v1beta", apiVersion)
	}
	if want := BaseURL + "/v1beta/models/gemini-2.5-flash:generateContent"; url != want {
		t.Errorf("url = %q, want %q", url, want)
	}
	if headers["x-goog-api-key"] != "test-key" || headers["Content-Type"] != "application/json" || headers["Accept"] != "application/json" {
		t.Errorf("unexpected headers: %v", headers)
	}
	if headers["User-Agent"] == "" {
		t.Errorf("missing User-Agent header: %v", headers)
	}

	assertJSONEq(t, "contents", body["contents"], []any{
		map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}},
	})
	assertJSONEq(t, "system_instruction", body["system_instruction"], map[string]any{
		"parts": []any{map[string]any{"text": "sys"}},
	})
	assertJSONEq(t, "generationConfig", body["generationConfig"], map[string]any{
		"temperature":        0.3,
		"maxOutputTokens":    256,
		"topP":               0.9,
		"topK":               40.0,
		"stopSequences":      []any{"END"},
		"candidateCount":     1,
		"thinkingConfig":     map[string]any{"thinkingBudget": 8192}, // reasoning_effort=medium → 8192
		"responseMimeType":   "application/json",
		"responseJsonSchema": req.OpenAI.ResponseFormat["json_schema"].(map[string]any)["schema"],
	})
	// SAFETY_MODE=off_all 且模型属于 gemini-2 → 5 类全部 OFF
	assertJSONEq(t, "safetySettings", body["safetySettings"], []any{
		map[string]any{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "OFF"},
		map[string]any{"category": "HARM_CATEGORY_HATE_SPEECH", "threshold": "OFF"},
		map[string]any{"category": "HARM_CATEGORY_SEXUALLY_EXPLICIT", "threshold": "OFF"},
		map[string]any{"category": "HARM_CATEGORY_DANGEROUS_CONTENT", "threshold": "OFF"},
		map[string]any{"category": "HARM_CATEGORY_CIVIC_INTEGRITY", "threshold": "OFF"},
	})
	// 白名单外的 schema 字段（$schema / additionalProperties / default）被剔除
	assertJSONEq(t, "tools", body["tools"], []any{
		map[string]any{"function_declarations": []any{map[string]any{"name": "f", "description": "d", "parameters": sampleSchema}}},
	})
	assertJSONEq(t, "tool_config", body["tool_config"], map[string]any{
		"function_calling_config": map[string]any{"mode": "ANY", "allowed_function_names": []any{"f"}},
	})
	for _, key := range []string{"toolConfig", "systemInstruction"} {
		if _, present := body[key]; present {
			t.Errorf("unexpected key %q in body", key)
		}
	}

	// 流式请求 → streamGenerateContent?alt=sse + text/event-stream
	req.Stream = true
	_, url, _, headers, err = NewClient().BuildRequestData(context.Background(), req, "test-key")
	if err != nil {
		t.Fatalf("BuildRequestData(stream): %v", err)
	}
	if want := BaseURL + "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse"; url != want {
		t.Errorf("stream url = %q, want %q", url, want)
	}
	if headers["Accept"] != "text/event-stream" {
		t.Errorf("stream Accept = %q, want text/event-stream", headers["Accept"])
	}
}

func TestBuildRequestDataOpenAIDefaults(t *testing.T) {
	t.Setenv("SAFETY_MODE", "default") // default 模式不发送 safetySettings
	withSettings(t, func(s *config.Settings) {
		s.EnableThinking = true
		s.MaxThinking = true // 全局最高档：gemini-3-pro → thinkingLevel high
		s.MaxThinkingModelLevels = map[string]any{}
	})
	withHooks(t, nil, func(msgs []map[string]any, _ bool, _ string, _ bool) ([]map[string]any, map[string]any, error) {
		return nil, nil, nil
	}, nil)

	// 无 tools → 没有 tools / tool_config；默认 temperature 0.7 / candidateCount 1
	req := core.NewOpenAIRequest(&core.ChatCompletionRequest{Model: "gemini-3-pro", Messages: []map[string]any{{"role": "user", "content": "x"}}})
	_, _, body, _, err := NewClient().BuildRequestData(context.Background(), req, "k")
	if err != nil {
		t.Fatalf("BuildRequestData: %v", err)
	}
	if _, present := body["safetySettings"]; present {
		t.Errorf("safetySettings must be absent in default mode")
	}
	if _, present := body["tools"]; present {
		t.Errorf("tools must be absent without function tools")
	}
	assertJSONEq(t, "contents", body["contents"], []any{})
	assertJSONEq(t, "generationConfig", body["generationConfig"], map[string]any{
		"temperature":    0.7,
		"candidateCount": 1,
		"thinkingConfig": map[string]any{"thinkingLevel": "high"},
	})

	// tools 默认 tool_choice=auto → AUTO；tool_choice=none → NONE；非 function 工具被忽略
	for _, tc := range []struct {
		choice any
		want   any
	}{{nil, map[string]any{"mode": "AUTO"}}, {"none", map[string]any{"mode": "NONE"}}, {"required", map[string]any{"mode": "ANY"}},
		{map[string]any{"type": "function_calling_config", "mode": "ANY"}, map[string]any{"mode": "ANY"}},
		{map[string]any{"type": "function", "function": map[string]any{"name": "g"}}, map[string]any{"mode": "ANY", "allowed_function_names": []any{"g"}}},
		{"bogus", nil}, {map[string]any{"type": "web_search"}, nil}} {
		req = core.NewOpenAIRequest(&core.ChatCompletionRequest{
			Model:      "gemini-2.5-flash",
			Messages:   []map[string]any{{"role": "user", "content": "x"}},
			Tools:      []map[string]any{{"type": "function", "function": map[string]any{"name": "f"}}, {"type": "web_search"}},
			ToolChoice: tc.choice,
		})
		_, _, body, _, err = NewClient().BuildRequestData(context.Background(), req, "k")
		if err != nil {
			t.Fatalf("BuildRequestData(tool_choice=%v): %v", tc.choice, err)
		}
		var got any
		if v, present := body["tool_config"]; present {
			got = v.(map[string]any)["function_calling_config"]
		}
		assertJSONEq(t, "tool_config", got, tc.want)
	}

	// thinking_budget 优先于 reasoning_effort；-1 被钳成 0；expose_reasoning → include_thoughts
	withSettings(t, func(s *config.Settings) { s.MaxThinking = false })
	req = core.NewOpenAIRequest(&core.ChatCompletionRequest{
		Model: "gemini-2.5-flash", Messages: []map[string]any{{"role": "user", "content": "x"}},
		ReasoningEffort: "high", ThinkingBudget: intPtr(-1), ExposeReasoning: true,
	})
	_, _, body, _, _ = NewClient().BuildRequestData(context.Background(), req, "k")
	assertJSONEq(t, "thinkingConfig", body["generationConfig"].(map[string]any)["thinkingConfig"],
		map[string]any{"thinkingBudget": 0, "include_thoughts": true})

	// ENABLE_THINKING=false → 不附加 thinkingConfig
	withSettings(t, func(s *config.Settings) { s.EnableThinking = false })
	req = core.NewOpenAIRequest(&core.ChatCompletionRequest{Model: "gemini-2.5-flash", Messages: []map[string]any{{"role": "user", "content": "x"}}, ReasoningEffort: "high"})
	_, _, body, _, _ = NewClient().BuildRequestData(context.Background(), req, "k")
	if _, present := body["generationConfig"].(map[string]any)["thinkingConfig"]; present {
		t.Errorf("thinkingConfig must be absent when ENABLE_THINKING=false")
	}

	// json_object / 无 response_format
	req = core.NewOpenAIRequest(&core.ChatCompletionRequest{Model: "gemini-2.5-flash", Messages: []map[string]any{{"role": "user", "content": "x"}}, ResponseFormat: map[string]any{"type": "json_object"}})
	_, _, body, _, _ = NewClient().BuildRequestData(context.Background(), req, "k")
	assertJSONEq(t, "generationConfig", body["generationConfig"], map[string]any{"temperature": 0.7, "candidateCount": 1, "responseMimeType": "application/json"})

	// 模型名含 think → v1alpha
	req = core.NewOpenAIRequest(&core.ChatCompletionRequest{Model: "gemini-2.5-flash-think", Messages: []map[string]any{{"role": "user", "content": "x"}}})
	apiVersion, _, _, _, _ := NewClient().BuildRequestData(context.Background(), req, "k")
	if apiVersion != "v1alpha" {
		t.Errorf("apiVersion = %q, want v1alpha", apiVersion)
	}
}

func TestBuildRequestDataSearchMode(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.Search.SearchMode = true
		s.EnableThinking = true
		s.MaxThinking = false
	})
	var gotModel string
	withHooks(t, nil, func(msgs []map[string]any, _ bool, model string, _ bool) ([]map[string]any, map[string]any, error) {
		gotModel = model
		return []map[string]any{{"role": "user", "parts": []any{map[string]any{"text": "q"}}}}, nil, nil
	}, nil)

	req := sampleOpenAIRequest("gemini-2.5-flash-search")
	_, url, body, _, err := NewClient().BuildRequestData(context.Background(), req, "k")
	if err != nil {
		t.Fatalf("BuildRequestData: %v", err)
	}
	if gotModel != "gemini-2.5-flash-search" {
		t.Errorf("convert_messages 收到的 model = %q（Python 原样传入带 -search 的名字）", gotModel)
	}
	if want := BaseURL + "/v1beta/models/gemini-2.5-flash:generateContent"; url != want {
		t.Errorf("url = %q, want %q（-search 后缀不进入上游 URL）", url, want)
	}
	assertJSONEq(t, "tools", body["tools"], []any{
		map[string]any{"function_declarations": []any{map[string]any{"name": "f", "description": "d", "parameters": sampleSchema}}},
		map[string]any{"google_search": map[string]any{}},
	})

	// 联网搜索关闭 → 不注入 google_search，且 URL 仍带 -search（Python 同样如此）
	withSettings(t, func(s *config.Settings) { s.Search.SearchMode = false })
	_, url, body, _, _ = NewClient().BuildRequestData(context.Background(), req, "k")
	if strings.Contains(jsonOf(t, body["tools"]), "google_search") {
		t.Errorf("google_search must not be injected when search mode is off")
	}
	if !strings.HasSuffix(url, "/models/gemini-2.5-flash-search:generateContent") {
		t.Errorf("url = %q, want keep -search suffix when search mode is off", url)
	}
}

func TestBuildRequestDataMessageErrors(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.EnableThinking = true; s.MaxThinking = false })
	req := core.NewOpenAIRequest(&core.ChatCompletionRequest{Model: "gemini-2.5-flash", Messages: []map[string]any{{"role": "user", "content": "x"}}})

	// 钩子未接入 → 描述内部错误的普通 error
	withHooks(t, nil, nil, nil)
	_, _, _, _, err := NewClient().BuildRequestData(context.Background(), req, "k")
	var ue *upstreamerr.UpstreamError
	if err == nil || errors.As(err, &ue) {
		t.Fatalf("expected plain error when hooks are not wired, got %v", err)
	}

	// 消息非法 → 400 UpstreamError（对应 HTTPException(400, detail="Invalid request messages: ...")）
	withHooks(t, nil, func([]map[string]any, bool, string, bool) ([]map[string]any, map[string]any, error) {
		return nil, nil, errors.New("messages must alternate user/assistant")
	}, nil)
	_, _, _, _, err = NewClient().BuildRequestData(context.Background(), req, "k")
	if !errors.As(err, &ue) || ue.StatusCode != 400 {
		t.Fatalf("expected 400 UpstreamError, got %v", err)
	}
	if want := `{"detail":"Invalid request messages: messages must alternate user/assistant"}`; string(ue.Body) != want {
		t.Errorf("body = %s, want %s", ue.Body, want)
	}
}

// ---- (2) Gemini 原生格式 ----

func TestBuildRequestDataGeminiFormat(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.EnableThinking = true
		s.MaxThinking = false // 请求自带 generationConfig 透传
		s.Search.SearchMode = false
		s.PrefillFix = true
	})
	withHooks(t, func(ctx context.Context, r *core.Request) (bool, []map[string]any, map[string]any, string, error) {
		t.Errorf("PrepareRequestMessages must not be called for gemini-format requests")
		return false, nil, nil, "", nil
	}, nil, nil)

	payload := map[string]any{
		"contents": []any{map[string]any{
			"role":  "assistant",
			"parts": []any{map[string]any{"text": "hi"}},
		}},
		"system_instruction": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "sys"}}},
		"tool_config":        map[string]any{"function_calling_config": map[string]any{"mode": "AUTO"}},
		"tools": []any{map[string]any{"function_declarations": []any{
			map[string]any{"name": "f", "parameters": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"a": map[string]any{"type": "string", "$ref": "#"}}}},
		}}},
		"generationConfig": map[string]any{"temperature": 0.5, "thinkingConfig": map[string]any{"thinkingBudget": 1024}},
		"unknownField":     1,
	}
	req := core.NewGeminiRequest(payload, "gemini-2.5-flash", false, "v1alpha")
	apiVersion, url, body, headers, err := NewClient().BuildRequestData(context.Background(), req, "k")
	if err != nil {
		t.Fatalf("BuildRequestData: %v", err)
	}
	if apiVersion != "v1alpha" {
		t.Errorf("apiVersion = %q, want requested v1alpha", apiVersion)
	}
	if want := BaseURL + "/v1alpha/models/gemini-2.5-flash:generateContent"; url != want {
		t.Errorf("url = %q, want %q", url, want)
	}
	if headers["x-goog-api-key"] != "k" {
		t.Errorf("x-goog-api-key = %q", headers["x-goog-api-key"])
	}

	assertJSONEq(t, "contents", body["contents"], []any{map[string]any{"role": "model", "parts": []any{map[string]any{"text": "hi"}}}})
	assertJSONEq(t, "systemInstruction", body["systemInstruction"], map[string]any{"parts": []any{map[string]any{"text": "sys"}}})
	assertJSONEq(t, "toolConfig", body["toolConfig"], map[string]any{"function_calling_config": map[string]any{"mode": "AUTO"}})
	assertJSONEq(t, "tools", body["tools"], []any{map[string]any{"function_declarations": []any{
		map[string]any{"name": "f", "parameters": map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}}}},
	}}})
	assertJSONEq(t, "generationConfig", body["generationConfig"], map[string]any{"temperature": 0.5, "thinkingConfig": map[string]any{"thinkingBudget": 1024}})
	for _, key := range []string{"system_instruction", "tool_config", "unknownField"} {
		if _, present := body[key]; present {
			t.Errorf("unexpected key %q in body", key)
		}
	}
	// 原始 payload 不被原地修改
	if role := core.GetString(core.GetSlice(payload, "contents")[0].(map[string]any), "role"); role != "assistant" {
		t.Errorf("payload contents mutated: role=%s", role)
	}
	if _, present := payload["system_instruction"].(map[string]any)["role"]; !present {
		t.Errorf("payload system_instruction mutated")
	}

	// api_version 选择：未指定 → v1beta；模型名含 think → v1alpha；非法值 → 回落默认
	for _, tc := range []struct{ apiVersion, model, want string }{
		{"", "gemini-2.5-flash", "v1beta"},
		{"", "gemini-2.5-flash-think", "v1alpha"},
		{"v9", "gemini-2.5-flash", "v1beta"},
		{"v1", "gemini-2.5-flash", "v1"},
		{"v1beta", "gemini-2.5-flash-think", "v1beta"},
	} {
		_, url, _, _, err := NewClient().BuildRequestData(context.Background(), core.NewGeminiRequest(nil, tc.model, true, tc.apiVersion), "k")
		if err != nil {
			t.Fatalf("BuildRequestData(%q,%q): %v", tc.model, tc.apiVersion, err)
		}
		if !strings.Contains(url, "/"+tc.want+"/models/") || !strings.HasSuffix(url, ":streamGenerateContent?alt=sse") {
			t.Errorf("url = %q, want %s stream url", url, tc.want)
		}
	}

	// 全局最高档：gemini-2.5-flash → thinkingBudget 24576 覆盖请求自带配置
	withSettings(t, func(s *config.Settings) { s.MaxThinking = true })
	_, _, body, _, _ = NewClient().BuildRequestData(context.Background(), req, "k")
	assertJSONEq(t, "thinkingConfig", body["generationConfig"].(map[string]any)["thinkingConfig"], map[string]any{"thinkingBudget": 24576})
}

func TestGeminiFormatPrefillFix(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.EnableThinking = true
		s.MaxThinking = false
		s.PrefillFix = true
		s.PrefillFixPrompt = ""
	})
	contents := []any{
		map[string]any{"role": "user", "parts": []any{map[string]any{"text": "question"}}},
		map[string]any{"role": "model", "parts": []any{map[string]any{"text": "partial answer"}}},
	}
	req := core.NewGeminiRequest(map[string]any{"contents": contents}, "gemini-3.5-flash-lite", false, "v1beta")
	built, err := NewClient().Build(context.Background(), req, "k")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.PrefillEcho != "partial answer" {
		t.Errorf("PrefillEcho = %q, want %q", built.PrefillEcho, "partial answer")
	}
	got := built.Body["contents"].([]any)
	if len(got) != 3 {
		t.Fatalf("contents length = %d, want 3 (prefill fix appends a user turn)", len(got))
	}
	assertJSONEq(t, "appended turn", got[2], map[string]any{
		"role": "user", "parts": []any{map[string]any{"text": messages.DefaultPrefillFixPrompt}},
	})
	// 原始 payload 未被改动
	if len(payloadContents(req)) != 2 {
		t.Errorf("original payload contents changed")
	}

	// PREFILL_FIX=false → 不打补丁，echo 为空
	withSettings(t, func(s *config.Settings) { s.PrefillFix = false })
	built, err = NewClient().Build(context.Background(), req, "k")
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if built.PrefillEcho != "" || len(built.Body["contents"].([]any)) != 2 {
		t.Errorf("prefill fix must be skipped when PREFILL_FIX=false")
	}

	// PREFILL_FIX_EXCLUDE_MODELS 命中 → 不打补丁
	withSettings(t, func(s *config.Settings) {
		s.PrefillFix = true
		s.PrefillFixExcludeModels = []string{"gemini-3.5*"}
	})
	built, _ = NewClient().Build(context.Background(), req, "k")
	if built.PrefillEcho != "" {
		t.Errorf("prefill fix must be skipped for excluded models")
	}
}

func payloadContents(req *core.Request) []any {
	c, _ := req.Payload["contents"].([]any)
	return c
}

// ---- (3) CompleteChat ----

const fakeGeminiJSON = `{"candidates":[{"content":{"role":"model","parts":[{"text":"Hello"},{"thought":true,"text":"thinking..."},{"functionCall":{"name":"get_weather","args":{"city":"Paris"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":15,"thoughtsTokenCount":3},"modelVersion":"gemini-2.5-flash"}`

func TestCompleteChat(t *testing.T) {
	var gotPath, gotKey, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		gotKey = r.Header.Get("x-goog-api-key")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fakeGeminiJSON))
	}))
	defer srv.Close()
	withBaseURL(t, srv)
	withSettings(t, func(s *config.Settings) { s.EnableThinking = true; s.MaxThinking = true; s.PrefillFixStripEcho = true })

	req := core.NewGeminiRequest(map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}, "gemini-2.5-flash", false, "v1beta")
	resp, err := NewClient().CompleteChat(context.Background(), req, "abc123")
	if err != nil {
		t.Fatalf("CompleteChat: %v", err)
	}
	if gotPath != "/v1beta/models/gemini-2.5-flash:generateContent" || gotKey != "abc123" {
		t.Errorf("path=%q key=%q", gotPath, gotKey)
	}
	if !strings.Contains(gotBody, `"contents":[{"parts":[{"text":"hi"}],"role":"user"}]`) || !strings.Contains(gotBody, `"generationConfig":{"thinkingConfig":{"thinkingBudget":24576}}`) {
		t.Errorf("unexpected request body: %s", gotBody)
	}
	if resp.Text() != "Hello" {
		t.Errorf("Text() = %q", resp.Text())
	}
	if got := resp.CacheSizeBytes(); got != int64(len(fakeGeminiJSON)) {
		t.Errorf("cache payload bytes = %d, want %d", got, len(fakeGeminiJSON))
	}
	if thoughts := resp.Thoughts(); thoughts == nil || *thoughts != "thinking..." {
		t.Errorf("Thoughts() = %v", thoughts)
	}
	calls := resp.FunctionCalls()
	if len(calls) != 1 || core.GetString(calls[0], "name") != "get_weather" {
		t.Errorf("FunctionCalls() = %v", calls)
	}
	if args := core.GetMap(calls[0], "args"); core.GetString(args, "city") != "Paris" {
		t.Errorf("args = %v", args)
	}
	if resp.FinishReason() != "STOP" {
		t.Errorf("FinishReason() = %q", resp.FinishReason())
	}
	if *resp.PromptTokenCount() != 10 || *resp.CandidatesTokenCount() != 5 || *resp.TotalTokenCount() != 15 || *resp.ThoughtsTokenCount() != 3 {
		t.Errorf("usage = %v/%v/%v/%v", resp.PromptTokenCount(), resp.CandidatesTokenCount(), resp.TotalTokenCount(), resp.ThoughtsTokenCount())
	}

	// 非 200 → UpstreamError（StatusCode + Body）
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":{"code":400,"message":"Invalid argument","status":"INVALID_ARGUMENT"}}`))
	})
	_, err = NewClient().CompleteChat(context.Background(), req, "abc123")
	var ue *upstreamerr.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 400 || !strings.Contains(string(ue.Body), "Invalid argument") {
		t.Fatalf("expected 400 UpstreamError, got %v", err)
	}
}

// ---- (4) StreamChat ----

type fakeEchoFilter struct {
	prefill string
	seen    []map[string]any
}

func (f *fakeEchoFilter) FilterGeminiChunk(chunk map[string]any) {
	f.seen = append(f.seen, chunk)
	for _, c := range core.GetSlice(chunk, "candidates") {
		for _, p := range core.GetSlice(core.GetMap(core.AsMap(c), "content"), "parts") {
			if part, ok := p.(map[string]any); ok {
				if text, _ := part["text"].(string); strings.HasPrefix(f.prefill, text) {
					delete(part, "text")
					part["thought"] = false
				}
			}
		}
	}
}

func (f *fakeEchoFilter) FilterCompleteResponse(map[string]any) {}
func (f *fakeEchoFilter) FinalizeGemini() []messages.PrefillTail {
	return []messages.PrefillTail{{Index: 0, Text: f.prefill}}
}

func TestStreamChatPreservesPendingTextBeforeReadError(t *testing.T) {
	wire := "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]}}]}\n\n"
	stream := &Stream{
		ctx:    t.Context(),
		reader: httpx.NewSSEReader(io.MultiReader(strings.NewReader(wire), iotest.ErrReader(io.ErrUnexpectedEOF))),
		filter: messages.NewEchoStreamFilter("hello world"),
	}
	defer stream.Close()
	if chunk, err := stream.Next(); err != nil || chunk.Text() != "" {
		t.Fatalf("pending prefix chunk = %v, %v", chunk, err)
	}
	if chunk, err := stream.Next(); err != nil || chunk.Text() != "hello" {
		t.Fatalf("tail chunk = %v, %v", chunk, err)
	}
	if _, err := stream.Next(); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("stream error = %v", err)
	}
}

func TestGoogleErrorInsideSuccessfulHTTPResponse(t *testing.T) {
	const failure = `{"error":{"status":"RESOURCE_EXHAUSTED","message":"busy"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		if r.URL.Query().Get("alt") == "sse" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: "+failure+"\n\n")
		} else {
			_, _ = io.WriteString(w, failure)
		}
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv)
	req := core.NewGeminiRequest(map[string]any{}, "gemini-2.5-flash", true, "v1beta")
	client := NewClient()
	check := func(err error) {
		t.Helper()
		var failure *upstreamerr.UpstreamError
		if !errors.As(err, &failure) || failure.StatusCode != http.StatusTooManyRequests ||
			failure.RetryAfter != "7" || upstreamerr.Classify(err) != "quota" {
			t.Fatalf("unexpected error: %v", err)
		}
	}

	stream, err := client.StreamChat(t.Context(), req, "key")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	chunk, err := stream.Next()
	if chunk != nil {
		t.Fatalf("received content for an error response: %v", chunk)
	}
	check(err)
	_, err = client.CompleteChat(t.Context(), req, "key")
	check(err)
	_, err = client.ListNativeModels(t.Context(), "key", "", "")
	check(err)
}

func TestStreamChat(t *testing.T) {
	sse := "event: candidate\n" +
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"He"}]},"index":0}],"usageMetadata":{"promptTokenCount":3}}` + "\n\n" +
		": keep-alive comment\n\n" +
		"event: candidate\n" +
		`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"llo"}]},"finishReason":"STOP"}],"usageMetadata":{"totalTokenCount":7}}` + "\n\n" +
		"data: [DONE]\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-2.5-flash:streamGenerateContent" || r.URL.Query().Get("alt") != "sse" {
			t.Errorf("unexpected request: %s", r.URL.RequestURI())
		}
		if r.Header.Get("x-goog-api-key") != "stream-key" || r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("unexpected headers: %v", r.Header)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sse))
	}))
	defer srv.Close()
	withBaseURL(t, srv)
	withSettings(t, func(s *config.Settings) { s.EnableThinking = true; s.MaxThinking = false })

	req := core.NewGeminiRequest(map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}, "gemini-2.5-flash", true, "v1beta")
	stream, err := NewClient().StreamChat(context.Background(), req, "stream-key")
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}
	defer stream.Close()
	var texts []string
	var errCount int
	for {
		chunk, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		texts = append(texts, chunk.Text())
		if v := chunk.TotalTokenCount(); v != nil {
			errCount++
		}
	}
	if strings.Join(texts, "") != "Hello" || len(texts) != 2 {
		t.Errorf("stream texts = %v, want [He llo]", texts)
	}
	if errCount != 1 {
		t.Errorf("expected one chunk with totalTokenCount, got %d", errCount)
	}
	// 流结束后 Next 持续返回 io.EOF
	if _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("Next after EOF = %v", err)
	}

	// 非 200 → UpstreamError，且不会返回流
	var hits int32
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"Resource exhausted, please retry later","status":"RESOURCE_EXHAUSTED"}}`))
	})
	_, err = NewClient().StreamChat(context.Background(), req, "stream-key")
	var ue *upstreamerr.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != 429 || !strings.Contains(string(ue.Body), "Resource exhausted") {
		t.Fatalf("expected 429 UpstreamError, got %v", err)
	}
	if atomic.LoadInt32(&hits) != 1 {
		t.Errorf("expected exactly one upstream request, got %d", hits)
	}

	// 网络错误 → UpstreamError（Wrap）
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	old := BaseURL
	BaseURL = dead.URL
	_, err = NewClient().StreamChat(context.Background(), req, "stream-key")
	BaseURL = old
	if !errors.As(err, &ue) {
		t.Fatalf("expected UpstreamError for network failure, got %T %v", err, err)
	}
}

func TestHTTPErrorRetainsStatusAndRetryAfterWhenBodyReadFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		size int
		err  error
	}{
		{"oversized", strings.Repeat("x", (1<<20)+1), (1 << 20) + 1, httpx.ErrResponseTooLarge},
		{"truncated", "partial", 128, io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "83")
				w.Header().Set("Content-Length", fmt.Sprint(tc.size))
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			withBaseURL(t, srv)
			client := NewClientForKey("synthetic-key")
			ctx := t.Context()
			request := core.NewGeminiRequest(map[string]any{
				"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
			}, "gemini-2.5-flash", false, "v1beta")

			_, completeErr := client.CompleteChat(ctx, request, "")
			_, streamErr := client.StreamChat(ctx, request, "")
			_, listErr := client.ListNativeModels(ctx, "", "", "")
			for i, err := range []error{completeErr, streamErr, listErr} {
				var upstream *upstreamerr.UpstreamError
				if !errors.As(err, &upstream) || upstream.StatusCode != 429 ||
					upstream.RetryAfter != "83" || !errors.Is(err, tc.err) {
					t.Errorf("call %d lost HTTP status, retry hint, or read error: %#v", i, err)
				}
			}
		})
	}
}

func TestStreamChatEchoFilter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"He\"}]}}]}\n\n"))
	}))
	defer srv.Close()
	withBaseURL(t, srv)
	withSettings(t, func(s *config.Settings) { s.EnableThinking = true; s.MaxThinking = false; s.PrefillFixStripEcho = true })

	filter := &fakeEchoFilter{prefill: "Hello"}
	oldFactory := newPrefillEchoFilter
	newPrefillEchoFilter = func(prefill string) prefillEchoFilter {
		if prefill != "Hello" {
			t.Errorf("prefill = %q, want Hello", prefill)
		}
		return filter
	}
	t.Cleanup(func() { newPrefillEchoFilter = oldFactory })
	withHooks(t, nil, nil,
		func([]map[string]any, bool, string, bool) ([]map[string]any, map[string]any, string, error) {
			return []map[string]any{{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}, nil, "Hello", nil
		})

	req := core.NewOpenAIRequest(&core.ChatCompletionRequest{Model: "gemini-2.5-flash", Stream: true, Messages: []map[string]any{{"role": "user", "content": "hi"}}})
	stream, err := NewClient().StreamChat(context.Background(), req, "k")
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}
	defer stream.Close()
	var texts []string
	for {
		chunk, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		texts = append(texts, chunk.Text())
	}
	// 第一块 "He" 被回显过滤扣留，流结束时以尾块形式放出 prefill 原文
	if strings.Join(texts, "|") != "|Hello" {
		t.Errorf("texts = %v, want [\"\" \"Hello\"]", texts)
	}
	if len(filter.seen) != 1 {
		t.Errorf("filter saw %d chunks, want 1", len(filter.seen))
	}

	// PREFILL_FIX_STRIP_ECHO=false → 不过滤
	withSettings(t, func(s *config.Settings) { s.PrefillFixStripEcho = false })
	newPrefillEchoFilter = func(string) prefillEchoFilter {
		t.Errorf("filter must not be constructed when PREFILL_FIX_STRIP_ECHO=false")
		return filter
	}
	stream, err = NewClient().StreamChat(context.Background(), req, "k")
	if err != nil {
		t.Fatalf("StreamChat: %v", err)
	}
	defer stream.Close()
	chunk, err := stream.Next()
	if err != nil || chunk.Text() != "He" {
		t.Errorf("first chunk = %v, %v; want unfiltered \"He\"", chunk, err)
	}
}

// ---- (5) 模型列表 ----

func TestRefreshModelsPaginatesAndPublishesAtomically(t *testing.T) {
	const nextPage = "page +/=2"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1beta/models" {
			t.Errorf("unexpected model request: %s %s", r.Method, r.URL.Path)
		}
		key := r.Header.Get("X-Goog-Api-Key")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("pageToken") {
		case "":
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"}],"nextPageToken":"page +/=2"}`))
		case nextPage:
			switch key {
			case "bad":
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":403,"message":"invalid key","status":"PERMISSION_DENIED"}}`))
			case "loop":
				_, _ = w.Write([]byte(`{"models":[],"nextPageToken":"page +/=2"}`))
			default:
				_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"},{"name":"models/gemini-3-pro"},{"name":"models/gemini-embedding-001"}]}`))
			}
		default:
			t.Errorf("unexpected page token %q", r.URL.RawQuery)
			http.Error(w, "unexpected page", http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv)
	oldExtra := ExtraModels
	oldCatalog := availableModels.Load()
	ExtraModels = []string{"custom-model-x", "models/legacy-y"}
	t.Cleanup(func() {
		ExtraModels = oldExtra
		availableModels.Store(oldCatalog)
	})
	withSettings(t, func(s *config.Settings) { s.Search.SearchMode = false })

	client := NewClient()
	if err := client.RefreshModels(t.Context(), "mk"); err != nil {
		t.Fatal(err)
	}
	want := "gemini-2.5-flash,gemini-3-pro,gemini-embedding-001,custom-model-x,legacy-y"
	if got := strings.Join(GetAvailableModels(), ","); got != want {
		t.Fatalf("complete catalog = %s, want %s", got, want)
	}

	for _, key := range []string{"bad", "loop"} {
		if err := client.RefreshModels(t.Context(), key); err == nil {
			t.Fatalf("expected refresh failure for %s", key)
		}
		if got := strings.Join(GetAvailableModels(), ","); got != want {
			t.Fatalf("refresh failure replaced catalog: %s", got)
		}
	}

	config.Update(func(s *config.Settings) { s.Search.SearchMode = true })
	want = "gemini-2.5-flash,gemini-2.5-flash-search,gemini-3-pro,gemini-3-pro-search,gemini-embedding-001,custom-model-x,legacy-y"
	if got := strings.Join(GetAvailableModels(), ","); got != want {
		t.Fatalf("live search catalog = %s, want %s", got, want)
	}
	if !HasAvailableModel("gemini-3-pro-search", true) || HasAvailableModel("gemini-3-pro-search", false) ||
		!HasAvailableModel("legacy-y", false) || HasAvailableModel("missing", true) {
		t.Fatal("model lookup index disagrees with catalog views")
	}
}

func TestEmptyRefreshKeepsPublishedCatalog(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Goog-Api-Key") {
		case "empty":
			_, _ = io.WriteString(w, `{"models":[]}`)
		case "invalid":
			_, _ = io.WriteString(w, `{"models":[{"name":" "},{"name":"models/ "},{}]}`)
		default:
			_, _ = io.WriteString(w, `{"models":[{"name":"models/gemini-3-pro"}]}`)
		}
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv)
	oldExtra, oldCatalog := ExtraModels, availableModels.Load()
	ExtraModels = nil
	t.Cleanup(func() {
		ExtraModels = oldExtra
		availableModels.Store(oldCatalog)
	})
	withSettings(t, func(s *config.Settings) { s.Search.SearchMode = false })
	client := NewClient()
	if err := client.RefreshModels(t.Context(), "populated"); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"empty", "invalid"} {
		if err := client.RefreshModels(t.Context(), key); !errors.Is(err, ErrEmptyModelCatalog) {
			t.Errorf("refresh with %s catalog = %v", key, err)
		}
		if got := strings.Join(GetAvailableModels(), ","); got != "gemini-3-pro" {
			t.Errorf("failed refresh replaced catalog: %q", got)
		}
	}
	native, err := client.ListNativeModels(t.Context(), "empty", "", "")
	if models, ok := native["models"].([]any); err != nil || !ok || len(models) != 0 {
		t.Fatalf("native empty catalog = %v, %v", native, err)
	}
	ExtraModels = []string{"models/custom-model"}
	if err := client.RefreshModels(t.Context(), "empty"); err != nil || !HasAvailableModel("custom-model", false) {
		t.Fatalf("configured extra models could not supply an empty upstream catalog: %v", err)
	}
}

// ---- (6) thinking budget 钳制与等级换算 ----

func TestClampThinkingBudget(t *testing.T) {
	for _, tc := range []struct {
		in   any
		want int
	}{
		{-1, 0}, {0, 0}, {1024, 1024}, {24576, 24576}, {30000, 24576}, {"abc", 0}, {nil, 0},
		{"1024", 1024}, {" -7 ", 0}, {1024.9, 1024}, {float64(24576.5), 24576}, {true, 1}, {"1.5", 0},
	} {
		if got := ClampThinkingBudget(tc.in); got != tc.want {
			t.Errorf("ClampThinkingBudget(%v) = %d, want %d", tc.in, got, tc.want)
		}
	}
	if GeminiMaxThinkingBudget != 24576 {
		t.Errorf("GEMINI_MAX_THINKING_BUDGET = %d", GeminiMaxThinkingBudget)
	}
	for _, tc := range []struct {
		effort string
		want   int
		ok     bool
	}{{"low", 1024, true}, {"MEDIUM", 8192, true}, {"high", 24576, true}, {"minimal", 0, false}, {"", 0, false}} {
		got, ok := ThinkingBudgetForEffort(tc.effort)
		if got != tc.want || ok != tc.ok {
			t.Errorf("ThinkingBudgetForEffort(%q) = %d,%v", tc.effort, got, ok)
		}
	}
}

func TestSanitizeThinkingForModel(t *testing.T) {
	withSettings(t, func(s *config.Settings) { s.EnableThinking = true })
	gen := func(tc map[string]any) map[string]any {
		return map[string]any{"generationConfig": map[string]any{"thinkingConfig": tc, "temperature": 1.0}}
	}

	// 等级制模型：budget 就近换算为 level
	for _, tc := range []struct {
		budget any
		level  string
	}{
		{1024, "low"}, {2048, "low"}, {5000, "medium"}, {10240, "medium"}, {24576, "high"}, {float64(8192), "medium"},
	} {
		data := gen(map[string]any{"thinkingBudget": tc.budget})
		if !SanitizeThinkingForModel(context.Background(), "gemini-3-pro", data) {
			t.Errorf("budget %v: expected conversion", tc.budget)
		}
		assertJSONEq(t, "thinkingConfig", data["generationConfig"].(map[string]any)["thinkingConfig"], map[string]any{"thinkingLevel": tc.level})
	}

	// budget <= 0 / 非法值：丢弃 budget，thinkingConfig 变空后整个键被移除
	for _, budget := range []any{0, -5, "abc", true, nil} {
		data := gen(map[string]any{"thinkingBudget": budget})
		if SanitizeThinkingForModel(context.Background(), "gemini-3-pro", data) {
			t.Errorf("budget %v: unexpected conversion", budget)
		}
		if _, present := data["generationConfig"].(map[string]any)["thinkingConfig"]; present {
			t.Errorf("budget %v: thinkingConfig should be removed", budget)
		}
		if _, present := data["generationConfig"].(map[string]any)["temperature"]; !present {
			t.Errorf("budget %v: other generationConfig keys must survive", budget)
		}
	}

	// 已显式指定 thinkingLevel → 只丢弃 budget
	data := gen(map[string]any{"thinkingBudget": 4096, "thinkingLevel": "low"})
	if SanitizeThinkingForModel(context.Background(), "gemini-3-pro", data) {
		t.Errorf("explicit thinkingLevel must not count as conversion")
	}
	assertJSONEq(t, "thinkingConfig", data["generationConfig"].(map[string]any)["thinkingConfig"], map[string]any{"thinkingLevel": "low"})

	// 非等级制模型 / 无 budget / 总闸关闭 → 不处理
	data = gen(map[string]any{"thinkingBudget": 1024})
	if SanitizeThinkingForModel(context.Background(), "gemini-2.5-flash", data) {
		t.Errorf("2.5 family must keep thinkingBudget")
	}
	assertJSONEq(t, "thinkingConfig", data["generationConfig"].(map[string]any)["thinkingConfig"], map[string]any{"thinkingBudget": 1024})
	data = gen(map[string]any{"thinkingLevel": "high"})
	if SanitizeThinkingForModel(context.Background(), "gemini-3-pro", data) {
		t.Errorf("no budget → nothing to do")
	}
	withSettings(t, func(s *config.Settings) { s.EnableThinking = false })
	data = gen(map[string]any{"thinkingBudget": 1024})
	if SanitizeThinkingForModel(context.Background(), "gemini-3-pro", data) {
		t.Errorf("ENABLE_THINKING=false → sanitize must be a no-op")
	}
}

func TestResolveThinkingOverride(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.EnableThinking = true
		s.MaxThinking = false
		s.MaxThinkingModelLevels = map[string]any{
			"gemini-3-pro":          "low",
			"gemini-2.5-flash":      100,
			"gemini-2.5-pro":        100,
			"gemini-2.5-flash-lite": "dynamic",
			"GEMINI-4-ARGON":        "off",
			"gemini-3-flash":        "bogus",
			"gemma-3":               "high",
			"gemini-tts":            1,
			"prefix-model":          nil,
		}
	})
	for _, tc := range []struct {
		model, source string
		want          map[string]any
		nilOverride   bool
	}{
		{"gemini-3-pro", "模型指定覆盖", map[string]any{"thinkingLevel": "low"}, false},
		{"GEMINI-3-PRO", "模型指定覆盖", map[string]any{"thinkingLevel": "low"}, false}, // 大小写不敏感
		{"gemini-2.5-flash", "模型指定覆盖", map[string]any{"thinkingBudget": 100}, false},
		{"gemini-2.5-pro", "模型指定覆盖", map[string]any{"thinkingBudget": 128}, false}, // Pro 最低 128
		{"gemini-2.5-flash-lite", "模型指定覆盖", map[string]any{"thinkingBudget": -1}, false},
		{"gemini-4-argon", "模型指定覆盖", map[string]any{}, false}, // 等级制不可关闭 → {}
		{"gemma-3", "模型指定覆盖", nil, false},                     // 不支持思考的模型给合法等级 → 无效 → 继续向下
		{"", "", nil, true},
	} {
		override, source := ResolveThinkingOverrideWithSource(context.Background(), tc.model)
		switch {
		case strings.HasPrefix(tc.model, "gemma"):
			if override != nil || source != "" {
				t.Errorf("%s: invalid spec must fall through to MAX_THINKING branch, got %v %q", tc.model, override, source)
			}
		case tc.nilOverride:
			if override != nil || source != tc.source {
				t.Errorf("%s: override=%v source=%q", tc.model, override, source)
			}
		default:
			if source != tc.source || override == nil {
				t.Errorf("%s: override=%v source=%q, want source %q", tc.model, override, source, tc.source)
				continue
			}
			assertJSONEq(t, tc.model+" config", override.Config, tc.want)
		}
	}

	// MAX_THINKING=true：全局最高档 / 不支持思考 → {}；无效的模型指定被跳过
	withSettings(t, func(s *config.Settings) {
		s.MaxThinking = true
		s.MaxThinkingModelLevels = map[string]any{"gemini-3-flash": "bogus", "gemini-tts": 1}
	})
	for _, tc := range []struct {
		model, source string
		want          map[string]any
	}{
		{"gemini-2.5-pro", "全局最高档", map[string]any{"thinkingBudget": 32768}},
		{"gemini-2.5-flash-lite", "全局最高档", map[string]any{"thinkingBudget": 24576}},
		{"gemini-3-pro", "全局最高档", map[string]any{"thinkingLevel": "high"}},
		{"gemini-tts", "不支持思考", map[string]any{}}, // 数字指定对不支持思考的模型无效 → 回落 MAX_THINKING 分支
		{"gemma-3-27b-it", "不支持思考", map[string]any{}},
	} {
		override, source := ResolveThinkingOverrideWithSource(context.Background(), tc.model)
		if override == nil || source != tc.source {
			t.Errorf("%s: override=%v source=%q, want %q", tc.model, override, source, tc.source)
			continue
		}
		assertJSONEq(t, tc.model+" config", override.Config, tc.want)
	}

	// 总闸关闭
	withSettings(t, func(s *config.Settings) { s.EnableThinking = false })
	if override, source := ResolveThinkingOverrideWithSource(context.Background(), "gemini-3-pro"); override != nil || source != "总闸关闭" {
		t.Errorf("ENABLE_THINKING=false: override=%v source=%q", override, source)
	}

	// determine_thinking_source
	withSettings(t, func(s *config.Settings) {
		s.EnableThinking = true
		s.MaxThinking = false
		s.MaxThinkingModelLevels = map[string]any{}
	})
	for _, tc := range []struct {
		model     string
		tc        map[string]any
		sanitized bool
		want      string
	}{
		{"gemini-3-pro", nil, false, "模型默认"},
		{"gemini-3-pro", map[string]any{"thinkingLevel": "low"}, false, "请求透传"},
		{"gemini-3-pro", nil, true, "等级防呆换算"},
		{"gemma-3", nil, false, "不支持思考"},
	} {
		if got := DetermineThinkingSource(context.Background(), tc.model, tc.tc, tc.sanitized, false); got != tc.want {
			t.Errorf("DetermineThinkingSource(%s) = %q, want %q", tc.model, got, tc.want)
		}
	}
	if got := DetermineThinkingSource(context.Background(), "gemini-3-pro", nil, false, true); got != "后缀策略" {
		t.Errorf("suffix_policy → %q", got)
	}
}

func TestApplyThinkingOverride(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.EnableThinking = true
		s.MaxThinking = true
		s.MaxThinkingModelLevels = map[string]any{}
	})

	// 全局最高档覆盖请求自带 thinkingConfig，但保留 includeThoughts
	data := map[string]any{"generationConfig": map[string]any{
		"temperature":    0.5,
		"thinkingConfig": map[string]any{"thinkingBudget": 100, "includeThoughts": true},
	}}
	ApplyThinkingOverride(context.Background(), "gemini-3-pro", data)
	assertJSONEq(t, "thinkingConfig", data["generationConfig"].(map[string]any)["thinkingConfig"],
		map[string]any{"thinkingLevel": "high", "includeThoughts": true})

	// 不支持思考的模型 → 移除 thinkingConfig（{}）
	data = map[string]any{"generationConfig": map[string]any{"thinkingConfig": map[string]any{"thinkingBudget": 100}}}
	ApplyThinkingOverride(context.Background(), "gemma-3", data)
	if _, present := data["generationConfig"].(map[string]any)["thinkingConfig"]; present {
		t.Errorf("thinkingConfig should be removed for non-thinking models")
	}

	// 请求没有 generationConfig，且模型不支持思考 → 不新增 generationConfig
	data = map[string]any{"contents": []any{}}
	ApplyThinkingOverride(context.Background(), "gemma-3", data)
	if _, present := data["generationConfig"]; present {
		t.Errorf("generationConfig should not be created for {} override without prior thinkingConfig")
	}

	// 总闸关闭 → 不动
	withSettings(t, func(s *config.Settings) { s.EnableThinking = false })
	data = map[string]any{"generationConfig": map[string]any{"thinkingConfig": map[string]any{"thinkingBudget": 7}}}
	ApplyThinkingOverride(context.Background(), "gemini-3-pro", data)
	assertJSONEq(t, "thinkingConfig", data["generationConfig"].(map[string]any)["thinkingConfig"], map[string]any{"thinkingBudget": 7})

	// genai（snake_case）版本
	withSettings(t, func(s *config.Settings) { s.EnableThinking = true })
	genConfig := map[string]any{"temperature": 1, "thinking_config": map[string]any{"include_thoughts": true}}
	ApplyThinkingOverrideGenai(context.Background(), "gemini-2.5-flash", genConfig)
	assertJSONEq(t, "thinking_config", genConfig["thinking_config"], map[string]any{"thinking_budget": 24576, "include_thoughts": true})

	genConfig = map[string]any{"thinking_config": map[string]any{"thinking_budget": 30000}}
	if !SanitizeThinkingGenai(context.Background(), "gemini-3-pro", genConfig) {
		t.Errorf("SanitizeThinkingGenai expected conversion")
	}
	assertJSONEq(t, "thinking_config", genConfig["thinking_config"], map[string]any{"thinking_level": "high"})
	genConfig = map[string]any{"thinking_config": map[string]any{"thinking_budget": 0}}
	SanitizeThinkingGenai(context.Background(), "gemini-3-pro", genConfig)
	if _, present := genConfig["thinking_config"]; present {
		t.Errorf("thinking_config should be removed when empty")
	}
}

func TestModelFamily(t *testing.T) {
	for model, want := range map[string]string{
		"gemini-2.5-pro":        familyBudgetPro,
		"gemini-2.5-flash":      familyBudgetFlash,
		"gemini-2.5-flash-lite": familyBudgetFlash,
		"gemini-2.5-pro-image":  "",
		"gemini-2.0-flash":      "",
		"gemini-3-pro":          familyLevel,
		"gemini-4-argon":        familyLevel,
		"gemini-3-pro-latest":   familyLevel,
		"nano-banana-2":         familyLevel,
		"nano-banana-pro":       familyLevel,
		"nano-banana":           "",
		"robotics-er-1.5":       familyLevel,
		"text-embedding-004":    "",
		"gemini-2.5-flash-tts":  "",
	} {
		if got := modelFamily(model); got != want {
			t.Errorf("modelFamily(%q) = %q, want %q", model, got, want)
		}
	}
}

// ---- prefill detector / apply_prefill_fix ----

// ---- 别名选择 / fnmatch / schema 清洗 ----

func TestSelectAliasModelAndFnmatch(t *testing.T) {
	if got := SelectAliasModel("gpt", map[string]any{"gpt": "gpt-4"}); got != "gpt-4" {
		t.Errorf("exact alias = %q", got)
	}
	if got := SelectAliasModel("gemini-3-pro", map[string]any{"gemini-*": "mapped", "other": "x"}); got != "mapped" {
		t.Errorf("wildcard alias = %q", got)
	}
	if got := SelectAliasModel("nope", map[string]any{"a*": "x", "b*": "y"}); got != "" {
		t.Errorf("no match = %q", got)
	}
	if got := SelectAliasModel("gpt", nil); got != "" {
		t.Errorf("nil aliases = %q", got)
	}
	if got := SelectAliasModel("gpt", map[string]any{"gpt": "", "g*": "wild"}); got != "wild" {
		t.Errorf("empty exact target must fall through to wildcard, got %q", got)
	}
	for _, tc := range []struct {
		name, pattern string
		want          bool
	}{
		{"gemini-2.5-flash", "gemini-*", true},
		{"Gemini", "gemini*", false},
		{"a.txt", "*.txt", true},
		{"abc", "a?c", true},
		{"ab", "a?c", false},
		{"b", "[a-c]", true},
		{"d", "[!a-c]", true},
		{"[", "[", true},
		{"a", "[", false},
		{"ab", "[", false},
		{"", "*", true},
		{"a*b", `a\*b`, false},
		{"-x", "a[-b]", false},
		{"a-b", "*-b", true},
		{"abc", "a[", false},
	} {
		if got := FnmatchCase(tc.name, tc.pattern); got != tc.want {
			t.Errorf("FnmatchCase(%q, %q) = %v, want %v", tc.name, tc.pattern, got, tc.want)
		}
	}
}

func TestSanitizeGeminiSchemaAndPayload(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"anyKey$": map[string]any{"type": "array", "items": map[string]any{"type": "string", "title": "t"}},
			"nested":  map[string]any{"$ref": "#/$defs/x", "enum": []any{1, 2}},
		},
		"required":             []any{"anyKey$"},
		"additionalProperties": false,
		"propertyOrdering":     []any{"nested"},
	}
	got := SanitizeGeminiSchema(schema)
	assertJSONEq(t, "schema", got, map[string]any{
		"type": "object",
		"properties": map[string]any{
			"anyKey$": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"nested":  map[string]any{"enum": []any{1, 2}},
		},
		"required":         []any{"anyKey$"},
		"propertyOrdering": []any{"nested"},
	})
	if v := SanitizeGeminiSchemaValue([]any{map[string]any{"type": "string", "foo": 1}}); jsonOf(t, v) != `[{"type":"string"}]` {
		t.Errorf("list schema = %s", jsonOf(t, v))
	}
	if v := SanitizeGeminiSchemaValue(nil); v != nil {
		t.Errorf("nil schema = %v", v)
	}
	if v := SanitizeGeminiSchemaValue("str"); v != "str" {
		t.Errorf("scalar schema = %v", v)
	}

	data := map[string]any{
		"contents": []any{
			map[string]any{"role": "system", "parts": []any{}},
			map[string]any{"role": "developer", "parts": []any{}},
			map[string]any{"role": "assistant", "parts": []any{}},
			map[string]any{"role": "user", "parts": []any{}},
			"not-a-dict",
		},
		"systemInstruction": map[string]any{"role": "user", "parts": []any{map[string]any{"text": "s"}}},
		"tools": []any{map[string]any{"functionDeclarations": []any{
			map[string]any{"name": "f", "parameters": map[string]any{"type": "object", "x": 1}},
			map[string]any{"name": "g"},
		}}},
	}
	SanitizeGeminiPayload(data)
	roles := []string{}
	for _, c := range core.GetSlice(data, "contents")[:4] {
		roles = append(roles, core.GetString(c.(map[string]any), "role"))
	}
	if strings.Join(roles, ",") != "user,user,model,user" {
		t.Errorf("roles = %v", roles)
	}
	if _, present := data["systemInstruction"].(map[string]any)["role"]; present {
		t.Errorf("systemInstruction.role must be removed")
	}
	decs := core.GetSlice(core.GetSlice(data, "tools")[0].(map[string]any), "functionDeclarations")
	assertJSONEq(t, "parameters", decs[0].(map[string]any)["parameters"], map[string]any{"type": "object"})
	if _, present := decs[1].(map[string]any)["parameters"]; present {
		t.Errorf("declaration without parameters must stay without parameters")
	}

	if m := GuessMimeTypeFromURL("https://x.example/a/b.PNG?x=1#f"); m != "image/png" {
		t.Errorf("mime = %q", m)
	}
	for _, u := range []string{"https://x.example/a.jpeg", "https://x.example/a.jpg"} {
		if m := GuessMimeTypeFromURL(u); m != "image/jpeg" {
			t.Errorf("mime(%s) = %q", u, m)
		}
	}
	if GuessMimeTypeFromURL("https://x.example/a.txt") != "" || GuessMimeTypeFromURL("::bad url") != "" {
		t.Errorf("unexpected mime for unknown suffix")
	}
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := core.MarshalJSON(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// TestSelectAliasModelOrderedFirstMatchWins 覆盖 select_alias_model 的取值顺序：
// Python 按 dict 插入序遍历通配模式、返回第一个匹配项，所以声明顺序改变结果。
func TestSelectAliasModelOrderedFirstMatchWins(t *testing.T) {
	aliases := map[string]any{"a*": "A", "ab*": "AB"}

	// CPython: select_alias_model('abc', {'a*':'A','ab*':'AB'}) == 'A'
	if got := SelectAliasModelOrdered("abc", aliases, []string{"a*", "ab*"}); got != "A" {
		t.Errorf("声明 a* 在前 = %q, want A", got)
	}
	// CPython: select_alias_model('abc', {'ab*':'AB','a*':'A'}) == 'AB'
	if got := SelectAliasModelOrdered("abc", aliases, []string{"ab*", "a*"}); got != "AB" {
		t.Errorf("声明 ab* 在前 = %q, want AB", got)
	}
	// 没有键序时退回排序（确定但可能与声明序不同）。
	if got := SelectAliasModel("abc", aliases); got != "A" {
		t.Errorf("无键序回退 = %q, want A", got)
	}
	// 键序里出现别名表中不存在的键时跳过，剩余键排序补后。
	if got := SelectAliasModelOrdered("abc", aliases, []string{"zzz", "ab*"}); got != "AB" {
		t.Errorf("跳过未知键 = %q, want AB", got)
	}
	// 精确别名优先于任何通配模式。
	if got := SelectAliasModelOrdered("abc", map[string]any{"abc": "exact", "a*": "wild"}, []string{"a*"}); got != "exact" {
		t.Errorf("精确别名 = %q, want exact", got)
	}
}

func TestOlderModelRefreshCannotReplaceNewerCatalog(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		model := "gemini-current"
		if r.Header.Get("X-Goog-Api-Key") == "old" {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
			model = "gemini-old"
		}
		_, _ = fmt.Fprintf(w, `{"models":[{"name":%q}]}`, model)
	}))
	t.Cleanup(srv.Close)
	withBaseURL(t, srv)
	oldCatalog := availableModels.Load()
	t.Cleanup(func() { availableModels.Store(oldCatalog) })
	finished := make(chan error, 1)
	client := NewClient()
	go func() { finished <- client.RefreshModels(ctx, "old") }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("older refresh did not start")
	}
	if err := client.RefreshModels(ctx, "new"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := GetAvailableModels(); len(got) == 0 || got[0] != "gemini-current" {
		t.Fatalf("late earlier result replaced current catalog: %v", got)
	}
}
