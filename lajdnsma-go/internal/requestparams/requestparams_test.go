package requestparams

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"lajdnsma-go/internal/core"
)

// 夹具来源：lajdnsma/tests/test_request_params.py（各用例注释标出对应的 Python 测试函数）。

// mustJSON 解析 JSON 夹具（数字统一为 float64，与 Python json 解码后的请求体一致）。
func mustJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	v, err := core.Unmarshal([]byte(s))
	if err != nil {
		t.Fatalf("bad fixture JSON: %v", err)
	}
	m := core.AsMap(v)
	if m == nil {
		t.Fatalf("fixture is not a JSON object: %s", s)
	}
	return m
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := core.MarshalJSON(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

// stripNull 递归去掉值为 null 的字典键，便于用 Python 字典字面量（省略 None 键）做比较；
// None 值键是否存在由各用例单独断言。
func stripNull(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if val == nil {
				continue
			}
			out[k] = stripNull(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = stripNull(val)
		}
		return out
	}
	return v
}

// canonJSON 把任意 JSON 形状的值规范化为键排序、去 null 的紧凑 JSON。
func canonJSON(t *testing.T, v any) string {
	t.Helper()
	var back any
	if err := json.Unmarshal(mustMarshal(t, v), &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	b, err := json.Marshal(stripNull(back))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// assertJSON 断言 got 与 wantJSON（Python 字典的 JSON 形式，可省略 None 键）完全相同。
func assertJSON(t *testing.T, got any, wantJSON string) {
	t.Helper()
	want := canonJSON(t, mustJSON(t, wantJSON))
	have := canonJSON(t, got)
	if want != have {
		t.Errorf("params mismatch\n want: %s\n  got: %s", want, have)
	}
}

func intPtr(n int) *int           { return &n }
func floatPtr(f float64) *float64 { return &f }
func boolPtr(b bool) *bool        { return &b }

// 对应 test_protocol_label_from_path_covers_all_protocols
func TestProtocolLabelFromPathCoversAllProtocols(t *testing.T) {
	cases := map[string]string{
		"/v1/chat/completions": ProtocolChat,
		"/v1/responses":        ProtocolResponses,
		"/v1/messages":         ProtocolClaude,
		"/v1beta/models/gemini-2.5-pro:streamGenerateContent": ProtocolGemini,
		"/v1/embeddings":    ProtocolEmbedding,
		"/api/vector/query": ProtocolEmbedding,
		"/custom":           ProtocolChat,
		"":                  ProtocolChat,
	}
	for path, want := range cases {
		if got := ProtocolLabelFromPath(path); got != want {
			t.Errorf("ProtocolLabelFromPath(%q) = %q, want %q", path, got, want)
		}
	}
	if got := ProtocolLabelFromPathAndSource("/custom", "claude"); got != ProtocolClaude {
		t.Errorf("source_protocol=claude → %q, want Claude", got)
	}
	for source, want := range map[string]string{
		"Responses": ProtocolResponses, "CLAUDE": ProtocolClaude, "gemini": ProtocolGemini,
		"embedding": ProtocolEmbedding, "chat": ProtocolChat, "unknown": ProtocolChat,
	} {
		if got := ProtocolLabelFromPathAndSource("", source); got != want {
			t.Errorf("source_protocol=%q → %q, want %q", source, got, want)
		}
	}
}

// 对应 test_extract_client_request_params_openai_chat_no_prompt_or_secret_leakage
func TestExtractClientRequestParamsOpenAIChatNoPromptLeakage(t *testing.T) {
	body := mustJSON(t, `{
		"model": "gemini-2.5-pro-search",
		"stream": true,
		"reasoning_effort": "high",
		"max_completion_tokens": 4096,
		"temperature": 0.65,
		"top_p": 0.9,
		"seed": 42,
		"stop": ["END", "STOP"],
		"response_format": {"type": "json_object"},
		"tools": [{"type": "function", "function": {"name": "search_docs"}}],
		"tool_choice": "auto",
		"parallel_tool_calls": false,
		"messages": [
			{"role": "system", "content": "TOP_SECRET_PROMPT Bearer sk-secret-12345 AIzaSySecretKey999"},
			{"role": "user", "content": [
				{"type": "text", "text": "TOP_SECRET_PROMPT Bearer sk-secret-12345 AIzaSySecretKey999"},
				{"type": "image_url", "image_url": {"url": "data:image/png;base64,AAA"}}
			]}
		]
	}`)
	bodyBefore := string(mustMarshal(t, body))

	params := ExtractClientRequestParams(body, "/v1/chat/completions")

	assertJSON(t, params, `{
		"protocol": "Chat",
		"stream_requested": true,
		"search_enabled": true,
		"message_count": 2,
		"has_system_prompt": true,
		"image_count": 1,
		"requested_max_output_tokens": 4096,
		"max_output_tokens": 4096,
		"requested_thinking": {"raw_field": "reasoning_effort", "level": "high", "enabled": true},
		"temperature": 0.65,
		"top_p": 0.9,
		"seed": 42,
		"stop_count": 2,
		"response_format": "json_object",
		"tools_count": 1,
		"tool_choice": "auto",
		"parallel_tool_calls": false
	}`)
	if rt := core.AsMap(params["requested_thinking"]); rt["level"] != "high" || rt["raw_field"] != "reasoning_effort" {
		t.Errorf("requested_thinking wrong: %v", params["requested_thinking"])
	}
	serialized := string(mustMarshal(t, params))
	for _, secret := range []string{"TOP_SECRET_PROMPT", "sk-secret-12345", "AIzaSySecretKey999"} {
		if strings.Contains(serialized, secret) {
			t.Errorf("serialized params leak %q: %s", secret, serialized)
		}
	}
	if string(mustMarshal(t, body)) != bodyBefore {
		t.Errorf("ExtractClientRequestParams mutated its body argument")
	}
}

// 对应 test_extract_client_request_params_responses_claude_gemini_and_embedding
func TestExtractClientRequestParamsResponsesClaudeGeminiAndEmbedding(t *testing.T) {
	respParams := ExtractClientRequestParams(mustJSON(t, `{
		"model": "gemini-2.5-flash",
		"instructions": "You are helpful.",
		"input": [{"role": "user", "content": [{"type": "input_text", "text": "hello"}]}],
		"reasoning": {"effort": "medium"},
		"max_output_tokens": 2048
	}`), "/v1/responses")
	assertJSON(t, respParams, `{
		"protocol": "Responses",
		"has_system_prompt": true,
		"message_count": 1,
		"requested_max_output_tokens": 2048,
		"max_output_tokens": 2048,
		"requested_thinking": {"raw_field": "reasoning.effort", "level": "medium", "enabled": true}
	}`)

	claudeParams := ExtractClientRequestParams(mustJSON(t, `{
		"model": "gemini-2.5-pro",
		"system": "System instructions",
		"messages": [{"role": "user", "content": "hi"}],
		"max_tokens": 16384,
		"thinking": {"type": "enabled", "budget_tokens": 8192}
	}`), "/v1/messages")
	assertJSON(t, claudeParams, `{
		"protocol": "Claude",
		"has_system_prompt": true,
		"message_count": 1,
		"requested_max_output_tokens": 16384,
		"max_output_tokens": 16384,
		"requested_thinking": {"raw_field": "thinking", "enabled": true, "budget": 8192}
	}`)

	geminiParams := ExtractClientRequestParams(mustJSON(t, `{
		"systemInstruction": {"parts": [{"text": "sys"}]},
		"contents": [{"role": "user", "parts": [{"text": "look"}, {"inlineData": {"mimeType": "image/jpeg", "data": "AA"}}]}],
		"generationConfig": {
			"maxOutputTokens": 4096,
			"temperature": 0.4,
			"thinkingConfig": {"thinkingBudget": 1024, "includeThoughts": true}
		},
		"tools": [{"googleSearch": {}}]
	}`), "/v1beta/models/gemini-2.5-pro:streamGenerateContent")
	assertJSON(t, geminiParams, `{
		"protocol": "Gemini",
		"api_version": "v1beta",
		"stream_requested": true,
		"message_count": 1,
		"image_count": 1,
		"has_system_prompt": true,
		"requested_max_output_tokens": 4096,
		"max_output_tokens": 4096,
		"temperature": 0.4,
		"requested_thinking": {"raw_field": "thinkingConfig", "budget": 1024, "enabled": true, "include_thoughts": true},
		"search_enabled": true
	}`)

	embParams := ExtractClientRequestParams(mustJSON(t, `{
		"model": "text-embedding-004", "input": ["a", "b", "c"], "encoding_format": "float"
	}`), "/v1/embeddings")
	assertJSON(t, embParams, `{"protocol": "Embedding", "message_count": 3, "response_format": "float"}`)
}

// 对应 test_upstream_param_extractors_and_thinking_labels
func TestUpstreamParamExtractorsAndThinkingLabels(t *testing.T) {
	geminiEff := ExtractGeminiUpstreamParams(mustJSON(t, `{
		"generationConfig": {
			"maxOutputTokens": 8192,
			"temperature": 0.5,
			"topP": 0.85,
			"thinkingConfig": {"thinkingLevel": "high", "includeThoughts": true}
		},
		"tools": [{"google_search": {}}, {"function_declarations": [{"name": "get_weather"}]}]
	}`), UpstreamOptions{Model: "gemini-3-pro-preview", APIVersion: "v1alpha", ThinkingSource: "全局最高档", PrefillFixed: true})
	assertJSON(t, geminiEff, `{
		"api_version": "v1alpha",
		"prefill_fixed": true,
		"max_output_tokens": 8192,
		"temperature": 0.5,
		"top_p": 0.85,
		"effective_thinking": {"level": "high", "mode": "level", "enabled": true, "include_thoughts": true, "source": "全局最高档"},
		"search_enabled": true,
		"tools_count": 1
	}`)

	base := Params{"protocol": "Chat", "requested_thinking": map[string]any{"level": "low", "raw_field": "reasoning_effort"}}
	baseSnapshot := string(mustMarshal(t, base))
	merged := Merge(base, geminiEff)
	assertJSON(t, merged, `{
		"protocol": "Chat",
		"requested_thinking": {"level": "low", "raw_field": "reasoning_effort"},
		"api_version": "v1alpha",
		"prefill_fixed": true,
		"requested_max_output_tokens": 8192,
		"max_output_tokens": 8192,
		"temperature": 0.5,
		"top_p": 0.85,
		"effective_thinking": {"level": "high", "mode": "level", "enabled": true, "include_thoughts": true, "source": "全局最高档"},
		"search_enabled": true,
		"tools_count": 1,
		"thinking_label": "等级 high"
	}`)
	if string(mustMarshal(t, base)) != baseSnapshot {
		t.Errorf("Merge mutated its base argument")
	}
	if merged["thinking_label"] != "等级 high" || merged["api_version"] != "v1alpha" || merged["max_output_tokens"] != 8192 {
		t.Errorf("merged values wrong: %v", merged)
	}
	if eff := core.AsMap(merged["effective_thinking"]); eff["source"] != "全局最高档" {
		t.Errorf("effective_thinking.source wrong: %v", eff)
	}

	vertexEff := ExtractVertexUpstreamParams(mustJSON(t, `{
		"max_output_tokens": 2048,
		"temperature": 0.3,
		"thinking_config": {"thinking_budget": 0, "include_thoughts": false}
	}`), UpstreamOptions{ThinkingSource: "总闸关闭"})
	assertJSON(t, vertexEff, `{
		"max_output_tokens": 2048,
		"temperature": 0.3,
		"effective_thinking": {"budget": 0, "mode": "off", "enabled": false, "include_thoughts": false, "source": "总闸关闭"}
	}`)
	if got := FormatThinkingLabel(vertexEff["effective_thinking"]); got != "关闭 (0)" {
		t.Errorf("vertex label = %q, want 关闭 (0)", got)
	}

	openaiEff := ExtractOpenAIDirectUpstreamParams(mustJSON(t, `{
		"max_tokens": 1024,
		"temperature": 0.2,
		"reasoning_effort": "minimal",
		"response_format": {"type": "json_schema"}
	}`))
	assertJSON(t, openaiEff, `{
		"max_output_tokens": 1024,
		"temperature": 0.2,
		"response_format": "json_schema",
		"effective_thinking": {"level": "minimal", "mode": "level", "enabled": true, "source": "请求透传"}
	}`)
	if got := FormatThinkingLabel(openaiEff["effective_thinking"]); got != "等级 minimal" {
		t.Errorf("openai-direct label = %q, want 等级 minimal", got)
	}
	// effort=none → mode off。
	offEff := ExtractOpenAIDirectUpstreamParams(map[string]any{"reasoning_effort": "none"})
	assertJSON(t, offEff, `{"effective_thinking": {"level": "none", "mode": "off", "enabled": false, "source": "请求透传"}}`)

	// Python 夹具为 SimpleNamespace(model=..., stream=True, max_tokens=4096, ...)，其未设置的属性
	// 经 getattr 得到 None；真实 pydantic 对象则携带 schemas.py 的默认值（presence_penalty /
	// frequency_penalty = 0.0）。Go 侧用已解析的 core.Request（OpenAI 兼容请求对象）表达，
	// nil 指针对应「客户端未传」= pydantic 默认值，故此处预期含两个 0.0 的惩罚项。
	reqObj := &core.Request{FormatType: "openai", OpenAI: &core.ChatCompletionRequest{
		Model:             "gemini-2.5-flash",
		Stream:            true,
		MaxTokens:         intPtr(4096),
		Temperature:       floatPtr(0.7),
		TopP:              floatPtr(0.95),
		TopK:              floatPtr(40),
		N:                 intPtr(1),
		Seed:              intPtr(99),
		Stop:              []any{"DONE"},
		ResponseFormat:    map[string]any{"type": "json_object"},
		Tools:             []map[string]any{{"type": "function"}},
		ToolChoice:        "required",
		ParallelToolCalls: boolPtr(false),
		ReasoningEffort:   "medium",
		EnableThinking:    boolPtr(true),
		ExposeReasoning:   true,
	}}
	objParams := ExtractRequestObjectParams(reqObj)
	assertJSON(t, objParams, `{
		"protocol": "Chat",
		"stream_requested": true,
		"message_count": 0,
		"requested_max_output_tokens": 4096,
		"max_output_tokens": 4096,
		"temperature": 0.7,
		"top_p": 0.95,
		"top_k": 40,
		"presence_penalty": 0.0,
		"frequency_penalty": 0.0,
		"candidate_count": 1,
		"seed": 99,
		"stop_count": 1,
		"response_format": "json_object",
		"tools_count": 1,
		"tool_choice": "required",
		"parallel_tool_calls": false,
		"requested_thinking": {"level": "medium", "enabled": true, "raw_field": "reasoning_effort", "include_thoughts": true}
	}`)
	if rt := core.AsMap(objParams["requested_thinking"]); rt["level"] != "medium" {
		t.Errorf("requested_thinking.level wrong: %v", rt)
	}
	if objParams["tool_choice"] != "required" || objParams["parallel_tool_calls"] != false ||
		objParams["requested_max_output_tokens"] != 4096 {
		t.Errorf("request object params wrong: %v", objParams)
	}
}

func TestExtractRequestObjectParamsGeminiAndDefaults(t *testing.T) {
	payload := map[string]any{
		"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}},
		"generationConfig": map[string]any{
			"maxOutputTokens": 2048,
			"temperature":     nil,
			"thinkingConfig":  map[string]any{"thinkingBudget": 128},
		},
		"tools": []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "f"}}}},
	}
	before := string(mustMarshal(t, payload))
	got := ExtractRequestObjectParams(&core.Request{
		FormatType: "gemini", Model: "gemini-2.5-flash", Stream: true, APIVersion: "v1beta", Payload: payload,
	})
	assertJSON(t, got, `{
		"protocol": "Gemini",
		"api_version": "v1beta",
		"stream_requested": true,
		"message_count": 1,
		"image_count": 0,
		"requested_max_output_tokens": 2048,
		"max_output_tokens": 2048,
		"requested_thinking": {"raw_field": "thinkingConfig", "budget": 128, "enabled": true},
		"tools_count": 1
	}`)
	if string(mustMarshal(t, payload)) != before {
		t.Errorf("ExtractRequestObjectParams mutated request.Payload")
	}
	// 无 api_version 时路径回退 /v1beta/…，api_version 由路径推导得出（Python 同样如此）。
	got = ExtractRequestObjectParams(&core.Request{FormatType: "gemini", Model: "m", Payload: map[string]any{}})
	if got["protocol"] != ProtocolGemini || got["stream_requested"] != false || got["api_version"] != "v1beta" {
		t.Errorf("gemini object defaults wrong: %v", got)
	}

	// OpenAI 请求对象：未设置的 Optional 字段按 None 处理，非 Optional 字段取 pydantic 默认值
	// （app/models/schemas.py：temperature=0.7、presence/frequency_penalty=0.0、n=1、
	// tool_choice="auto"、enable_thinking=True、stream=False）。
	def := ExtractRequestObjectParams(&core.Request{FormatType: "openai", OpenAI: &core.ChatCompletionRequest{Model: "m"}})
	assertJSON(t, def, `{
		"protocol": "Chat",
		"stream_requested": false,
		"message_count": 0,
		"temperature": 0.7,
		"presence_penalty": 0.0,
		"frequency_penalty": 0.0,
		"candidate_count": 1,
		"tool_choice": "auto",
		"requested_thinking": {"enabled": true, "raw_field": "enable_thinking"}
	}`)
	search := ExtractRequestObjectParams(core.NewOpenAIRequest(&core.ChatCompletionRequest{Model: "gemini-2.5-pro-search"}))
	if search["search_enabled"] != true || search["protocol"] != ProtocolChat {
		t.Errorf("-search suffix on request object: %v", search)
	}
	search = ExtractRequestObjectParams(&core.Request{FormatType: "openai", OpenAI: &core.ChatCompletionRequest{Model: "m-search"}})
	if search["search_enabled"] != true {
		t.Errorf("-search suffix read from OpenAI request: %v", search)
	}
	if got := ExtractRequestObjectParams(nil); len(got) != 0 {
		t.Errorf("nil request must give empty params: %v", got)
	}
}

// 对应 test_request_report_records_params_attempts_snapshot_and_log_output 的参数部分
// （RequestReport: default_request_params(path) + record_params 合并链）。
func TestMergeChainMatchesRequestReport(t *testing.T) {
	params := DefaultRequestParams("/v1/messages")
	client := ExtractClientRequestParams(mustJSON(t, `{
		"model": "gemini-2.5-pro",
		"max_tokens": 8192,
		"thinking": {"type": "enabled", "budget_tokens": 4096},
		"messages": [{"role": "user", "content": "ping"}]
	}`), "/v1/messages")
	params = Merge(params, client)
	params = Merge(params, mustJSON(t, `{
		"max_output_tokens": 16384,
		"effective_thinking": {"budget": 24576, "mode": "budget", "enabled": true, "source": "全局最高档"},
		"search_enabled": true,
		"prefill_fixed": true,
		"cache_key_prefix": "ab12cd34"
	}`))

	if params["protocol"] != "Claude" {
		t.Errorf("protocol = %v", params["protocol"])
	}
	if params["thinking_label"] != "预算 24,576" || params["max_output_tokens"] != 16384 ||
		params["requested_max_output_tokens"] != 8192 || params["cache_key_prefix"] != "ab12cd34" {
		t.Errorf("merged report params wrong: %v", params)
	}
	if eff := core.AsMap(params["effective_thinking"]); eff["source"] != "全局最高档" || eff["budget"] != float64(24576) {
		t.Errorf("effective_thinking wrong: %v", eff)
	}
	if rt := core.AsMap(params["requested_thinking"]); rt["budget"] != 4096 || rt["raw_field"] != "thinking" {
		t.Errorf("requested_thinking wrong: %v", rt)
	}
	assertJSON(t, params, `{
		"protocol": "Claude",
		"message_count": 1,
		"requested_max_output_tokens": 8192,
		"max_output_tokens": 16384,
		"requested_thinking": {"raw_field": "thinking", "enabled": true, "budget": 4096},
		"effective_thinking": {"budget": 24576, "mode": "budget", "enabled": true, "source": "全局最高档"},
		"thinking_label": "预算 24,576",
		"cache_key_prefix": "ab12cd34",
		"search_enabled": true,
		"prefill_fixed": true,
		"image_count": 0,
		"tools_count": 0
	}`)
}

// 对应 test_middleware_extracts_client_request_params_safely 的参数部分。
func TestNormalizeMatchesMiddlewareParams(t *testing.T) {
	client := ExtractClientRequestParams(mustJSON(t, `{
		"model": "gemini-2.5-pro",
		"reasoning_effort": "high",
		"max_tokens": 2048,
		"messages": [{"role": "user", "content": "MY_PRIVATE_TEXT_SHOULD_NOT_APPEAR"}]
	}`), "/v1/chat/completions")
	params := NormalizeForPath("/v1/chat/completions", client)
	if params["protocol"] != "Chat" || params["thinking_label"] != "等级 high" || params["max_output_tokens"] != 2048 {
		t.Errorf("normalized params wrong: %v", params)
	}
	if strings.Contains(string(mustMarshal(t, params)), "MY_PRIVATE_TEXT_SHOULD_NOT_APPEAR") {
		t.Errorf("normalized params leak the prompt")
	}
}

func TestFormatThinkingLabel(t *testing.T) {
	cases := []struct {
		thinking map[string]any
		want     string
	}{
		{nil, ""},
		{map[string]any{}, ""},
		{map[string]any{"mode": "unsupported"}, "不支持思考"},
		{map[string]any{"level": "High", "mode": "level", "enabled": true}, "等级 high"},
		{map[string]any{"budget": 0, "mode": "off", "enabled": false}, "关闭 (0)"},
		{map[string]any{"budget": -1, "mode": "dynamic", "enabled": true}, "动态 (-1)"},
		{map[string]any{"budget": 24576, "mode": "budget", "enabled": true}, "预算 24,576"},
		{map[string]any{"budget": 1234567}, "预算 1,234,567"},
		{map[string]any{"enabled": false}, "关闭"},
		{map[string]any{"mode": "default", "source": "模型默认"}, "模型默认"},
		{map[string]any{"enabled": true}, "已启用"},
		{map[string]any{"raw_field": "enable_thinking", "enabled": true}, "已启用"},
		{map[string]any{"mode": "weird"}, ""},
		{map[string]any{"budget": 12.0, "enabled": true}, "预算 12"},
	}
	for _, c := range cases {
		if got := FormatThinkingLabel(c.thinking); got != c.want {
			t.Errorf("FormatThinkingLabel(%v) = %q, want %q", c.thinking, got, c.want)
		}
	}
}

func TestDefaultRequestParams(t *testing.T) {
	def := DefaultRequestParams("")
	assertJSON(t, def, `{
		"protocol": "Chat",
		"image_count": 0,
		"requested_thinking": {},
		"effective_thinking": {},
		"thinking_label": "",
		"tools_count": 0,
		"search_enabled": false,
		"prefill_fixed": false
	}`)
	if len(def) != len(schemaKeys) {
		t.Fatalf("default params has %d keys, schema has %d", len(def), len(schemaKeys))
	}
	for _, key := range []string{"api_version", "stream_requested", "message_count", "has_system_prompt", "cache_key_prefix",
		"requested_max_output_tokens", "max_output_tokens", "temperature", "top_p", "top_k", "candidate_count", "seed",
		"stop_count", "presence_penalty", "frequency_penalty", "response_format", "tool_choice", "parallel_tool_calls"} {
		if v, ok := def[key]; !ok || v != nil {
			t.Errorf("default %s = %#v (present=%v), want nil", key, v, ok)
		}
	}

	gemini := DefaultRequestParams("/v1beta/models/gemini-2.5-pro:streamGenerateContent")
	if gemini["protocol"] != ProtocolGemini || gemini["api_version"] != "v1beta" || gemini["stream_requested"] != true {
		t.Errorf("gemini defaults wrong: %v", gemini)
	}
	if got := DefaultRequestParams("/v1/models/x:generateContent")["stream_requested"]; got != false {
		t.Errorf("generateContent stream_requested = %v, want false", got)
	}
	if got := DefaultRequestParams("/v1alpha/models/x:generateContent")["api_version"]; got != "v1alpha" {
		t.Errorf("v1alpha api_version = %v", got)
	}
	if got := DefaultRequestParams("/v1/chat/completions")["api_version"]; got != nil {
		t.Errorf("chat api_version = %v, want nil", got)
	}
}

func TestMergeRules(t *testing.T) {
	base := DefaultRequestParams("")
	base["protocol"] = "Chat"
	base["image_count"] = 2
	base["tools_count"] = 3
	base["requested_max_output_tokens"] = 100
	base["max_output_tokens"] = 100
	base["presence_penalty"] = 0.5
	base["requested_thinking"] = map[string]any{"level": "low", "raw_field": "reasoning_effort"}
	base["effective_thinking"] = map[string]any{"mode": "default", "source": "模型默认"}
	updates := Params{
		"temperature":                 nil,
		"image_count":                 1,
		"tools_count":                 0,
		"requested_max_output_tokens": 999,
		"max_output_tokens":           999,
		"presence_penalty":            0.0,
		"frequency_penalty":           0.0,
		"search_enabled":              true,
		"prefill_fixed":               true,
		"requested_thinking":          map[string]any{"level": "high", "budget": 1024},
		"effective_thinking":          map[string]any{"level": "high", "mode": "level", "enabled": true, "source": nil},
		"cache_key_prefix":            "ab12cd34",
	}
	merged := Merge(base, updates)
	assertJSON(t, merged, `{
		"protocol": "Chat",
		"cache_key_prefix": "ab12cd34",
		"requested_max_output_tokens": 100,
		"max_output_tokens": 999,
		"requested_thinking": {"level": "high", "raw_field": "reasoning_effort", "budget": 1024},
		"effective_thinking": {"level": "high", "mode": "level", "enabled": true},
		"thinking_label": "等级 high",
		"presence_penalty": 0.0,
		"image_count": 2,
		"tools_count": 3,
		"search_enabled": true,
		"prefill_fixed": true
	}`)
	// tools_count 仅在新值 > 0 或旧值为空时覆盖；image_count 取最大值。
	if merged["tools_count"] != 3 || merged["image_count"] != 2 {
		t.Errorf("count merge rules wrong: tools=%v image=%v", merged["tools_count"], merged["image_count"])
	}
	// presence_penalty：旧值非 None 时 0 也会写入；frequency_penalty：旧值为 None 时 0 不写入。
	if merged["presence_penalty"] != 0.0 || merged["frequency_penalty"] != nil {
		t.Errorf("penalty merge wrong: %v %v", merged["presence_penalty"], merged["frequency_penalty"])
	}
	if merged["requested_max_output_tokens"] != 100 || merged["max_output_tokens"] != 999 {
		t.Errorf("max tokens merge wrong: %v %v", merged["requested_max_output_tokens"], merged["max_output_tokens"])
	}
	if rt := core.AsMap(merged["requested_thinking"]); rt["level"] != "high" || rt["raw_field"] != "reasoning_effort" || rt["budget"] != 1024 {
		t.Errorf("requested_thinking merge wrong: %v", rt)
	}
	// 更新不得修改入参。
	if base["tools_count"] != 3 || base["max_output_tokens"] != 100 || len(base) != len(schemaKeys) {
		t.Errorf("Merge mutated its base argument: %v", base)
	}

	// 空字典 / None 的 effective_thinking 不覆盖旧值。
	again := Merge(merged, Params{"effective_thinking": map[string]any{}, "requested_thinking": nil, "temperature": nil})
	if !reflect.DeepEqual(again["effective_thinking"], merged["effective_thinking"]) || again["temperature"] != nil {
		t.Errorf("empty updates should be ignored: %v", again)
	}
	// tools_count 的新值 0 仅在旧值为空时写入。
	if got := Merge(nil, Params{"tools_count": 0})["tools_count"]; got != 0 {
		t.Errorf("tools_count 0 on empty base = %v", got)
	}
	if got := Merge(Params{"tools_count": 2}, Params{"tools_count": 0})["tools_count"]; got != 2 {
		t.Errorf("tools_count 0 must not override 2, got %v", got)
	}
	// base 为 nil 时以 default_request_params("") 为底。
	fresh := Merge(nil, Params{"requested_thinking": map[string]any{"enabled": false, "raw_field": "enable_thinking"}, "protocol": "Chat"})
	if len(fresh) != len(schemaKeys) || fresh["thinking_label"] != "关闭" {
		t.Errorf("nil base should use defaults: %v", fresh)
	}
	// updates 为空时仅重算 thinking_label，其余保持。
	unchanged := Merge(base, nil)
	if unchanged["thinking_label"] != "模型默认" || len(unchanged) != len(base) {
		t.Errorf("empty updates changed params: %v", unchanged)
	}
}

func TestNormalizeOrderingAndSchema(t *testing.T) {
	p := Params{
		"tools_count":        2,
		"temperature":        0.5,
		"zeta_extra":         "x",
		"alpha_extra":        "y",
		"requested_thinking": map[string]any{"level": "high", "mode": "level", "enabled": true, "source": "模型指定覆盖"},
		"effective_thinking": map[string]any{"level": "high", "mode": "level", "enabled": true, "source": "模型指定覆盖"},
	}
	normalized := Normalize(p)
	if len(normalized) != len(schemaKeys)+2 {
		t.Fatalf("normalized has %d keys", len(normalized))
	}
	if normalized["protocol"] != "Chat" || normalized["thinking_label"] != "等级 high" {
		t.Errorf("normalize defaults wrong: %v", normalized)
	}
	if normalized["zeta_extra"] != "x" || normalized["alpha_extra"] != "y" {
		t.Errorf("extra keys must survive normalization")
	}

	// 序列化顺序：schema 键序在前，其余键按字典序在后。
	wantOrder := append(append([]string{}, schemaKeys...), "alpha_extra", "zeta_extra")
	got := string(mustMarshal(t, normalized))
	keyIdx := 0
	for _, key := range wantOrder {
		idx := strings.Index(got[keyIdx:], `"`+key+`":`)
		if idx < 0 {
			t.Fatalf("key %q missing or out of order in %s", key, got)
		}
		keyIdx += idx + 1
	}

	if string(mustMarshal(t, Params(nil))) != "{}" {
		t.Errorf("nil Params must marshal to {}")
	}

	// 嵌套在普通结构里（RequestReport.snapshot 的形状）同样保持键序。
	type wrapper struct {
		Protocol string `json:"protocol"`
		Params   Params `json:"params"`
	}
	b, err := json.Marshal(wrapper{Protocol: "Claude", Params: Params{"temperature": 1.0, "protocol": "Claude", "x": nil}})
	if err != nil {
		t.Fatalf("marshal wrapper: %v", err)
	}
	// None 值与 Python json.dumps 一致输出为 null。
	if want := `{"protocol":"Claude","params":{"protocol":"Claude","temperature":1,"x":null}}`; string(b) != want {
		t.Errorf("nested marshal = %s, want %s", b, want)
	}

	schema := Schema()
	if len(schema) != len(schemaKeys) || len(schema) != 26 {
		t.Fatalf("schema has %d entries (schemaKeys %d)", len(schema), len(schemaKeys))
	}
	if schema[0]["key"] != "protocol" || schema[0]["default"] != "Chat" ||
		schema[25]["key"] != "prefill_fixed" || schema[25]["default"] != false {
		t.Fatalf("schema head/tail wrong: %v / %v", schema[0], schema[25])
	}
	if schema[11]["key"] != "thinking_label" || schema[11]["default"] != "" {
		t.Errorf("schema thinking_label entry wrong: %v", schema[10])
	}
	if _, ok := schema[3]["label"]; ok {
		t.Errorf("schema entries should only carry key/default (Python has no label table)")
	}
}

func TestExtractFromClientByProtocolName(t *testing.T) {
	chat := ExtractFromClient("openai", mustJSON(t, `{"model": "gpt-x", "messages": [{"role": "user", "content": "hi"}]}`), nil)
	if chat["protocol"] != ProtocolChat || chat["message_count"] != 1 {
		t.Errorf("openai protocol: %v", chat)
	}
	claude := ExtractFromClient("claude", mustJSON(t, `{"model": "m", "system": "s", "messages": []}`), map[string]string{"x": "y"})
	if claude["protocol"] != ProtocolClaude || claude["has_system_prompt"] != true {
		t.Errorf("claude protocol: %v", claude)
	}
	responses := ExtractFromClient("responses", mustJSON(t, `{"model": "m", "input": "hi"}`), nil)
	if responses["protocol"] != ProtocolResponses || responses["message_count"] != 1 {
		t.Errorf("responses protocol: %v", responses)
	}
	embedding := ExtractFromClient("embedding", mustJSON(t, `{"input": "hi"}`), nil)
	if embedding["protocol"] != ProtocolEmbedding || embedding["message_count"] != 1 {
		t.Errorf("embedding protocol: %v", embedding)
	}
	gemini := ExtractFromClient("gemini", mustJSON(t, `{"model": "gemini-2.5-pro", "contents": [{"parts": [{"text": "hi"}]}]}`), nil)
	if gemini["protocol"] != ProtocolGemini || gemini["api_version"] != "v1beta" || gemini["stream_requested"] != false || gemini["message_count"] != 1 {
		t.Errorf("gemini protocol: %v", gemini)
	}
	stream := ExtractFromClient("gemini", mustJSON(t, `{"model": "gemini-2.5-pro", "stream": true, "contents": []}`), nil)
	if stream["stream_requested"] != true {
		t.Errorf("gemini stream: %v", stream)
	}
	if got := ExtractFromClient("/custom", nil, nil); got["protocol"] != ProtocolChat || len(got) != 1 {
		t.Errorf("nil payload: %v", got)
	}
	if got := ExtractFromClient("/v1/messages", nil, nil); got["protocol"] != ProtocolClaude || len(got) != 1 {
		t.Errorf("nil payload claude: %v", got)
	}
}

func TestExtractFromUpstreamDefaults(t *testing.T) {
	assertJSON(t, ExtractFromUpstream(mustJSON(t, `{
		"generationConfig": {
			"maxOutputTokens": 100, "topK": 5, "candidateCount": 2, "seed": 7,
			"stopSequences": ["x"], "responseMimeType": "application/json", "responseSchema": {"type": "OBJECT"}
		}
	}`)), `{"max_output_tokens": 100, "top_k": 5, "candidate_count": 2, "seed": 7, "stop_count": 1, "response_format": "json_schema"}`)
	assertJSON(t, ExtractFromUpstream(nil), `{}`)
	assertJSON(t, ExtractFromUpstream(map[string]any{"generationConfig": []any{}}), `{}`)
	// 仅 snake_case 的 generation_config 也识别；response_json_schema 非空 → json_schema，
	// 空字典在 Python 的 or 链里为假值 → 退回 mime 类型。
	assertJSON(t, ExtractFromUpstream(map[string]any{"generation_config": map[string]any{
		"top_p": 0.9, "presence_penalty": -0.25, "response_mime_type": "application/json", "response_json_schema": map[string]any{"type": "OBJECT"},
	}}), `{"top_p": 0.9, "presence_penalty": -0.25, "response_format": "json_schema"}`)
	assertJSON(t, ExtractFromUpstream(map[string]any{"generation_config": map[string]any{
		"response_mime_type": "application/json", "response_json_schema": map[string]any{},
	}}), `{"response_format": "application/json"}`)
	// 有 thinking_source 但没有 thinkingConfig → 模型默认 / 不支持思考。
	assertJSON(t, ExtractGeminiUpstreamParams(map[string]any{}, UpstreamOptions{ThinkingSource: "模型默认"}),
		`{"effective_thinking": {"mode": "default", "source": "模型默认"}}`)
	assertJSON(t, ExtractGeminiUpstreamParams(map[string]any{"generationConfig": map[string]any{}}, UpstreamOptions{ThinkingSource: "不支持思考"}),
		`{"effective_thinking": {"mode": "unsupported", "source": "不支持思考"}}`)
	// 动态预算 -1。
	assertJSON(t, ExtractVertexUpstreamParams(map[string]any{"thinking_config": map[string]any{"thinking_budget": -1.0}}, UpstreamOptions{PrefillFixed: true}),
		`{"prefill_fixed": true, "effective_thinking": {"budget": -1, "mode": "dynamic", "enabled": true}}`)
	assertJSON(t, ExtractVertexUpstreamParams(nil, UpstreamOptions{}), `{}`)
	assertJSON(t, ExtractOpenAIDirectUpstreamParams(nil), `{}`)
}

func TestExtractClientEdgeCases(t *testing.T) {
	// stop 字符串；tool_choice 的 function 形式；developer 角色；image / image_url / fileData 图片。
	chat := ExtractClientRequestParams(mustJSON(t, `{
		"model": "m",
		"stop": "END",
		"tool_choice": {"type": "function", "function": {"name": "search_docs"}},
		"messages": [{"role": "developer", "content": "x"}, "not-a-dict", {"role": "user", "content": [
			{"type": "image", "source": {"type": "base64"}},
			{"type": "image_url", "image_url": {"url": "data:image/png;base64,AAA"}},
			{"type": "file_data", "fileData": {"mimeType": "image/png", "fileUri": "gs://x"}},
			{"type": "text", "text": "t"}
		]}]
	}`), "/v1/chat/completions")
	assertJSON(t, chat, `{
		"protocol": "Chat",
		"message_count": 3,
		"has_system_prompt": true,
		"image_count": 3,
		"stop_count": 1,
		"tool_choice": "function:search_docs"
	}`)

	// Claude：disable_parallel_tool_use；thinking disabled / 仅 enabled。
	claude := ExtractClientRequestParams(mustJSON(t, `{"model": "m", "tool_choice": {"type": "auto", "disable_parallel_tool_use": true}, "thinking": {"type": "disabled"}}`), "/v1/messages")
	assertJSON(t, claude, `{"protocol": "Claude", "tool_choice": "auto", "parallel_tool_calls": false, "requested_thinking": {"raw_field": "thinking", "enabled": false, "budget": 0}}`)
	claude = ExtractClientRequestParams(mustJSON(t, `{"model": "m", "thinking": {"type": "enabled"}}`), "/v1/messages")
	assertJSON(t, claude, `{"protocol": "Claude", "requested_thinking": {"raw_field": "thinking", "enabled": true}}`)
	claude = ExtractClientRequestParams(mustJSON(t, `{"model": "m", "thinking": {}}`), "/v1/messages")
	assertJSON(t, claude, `{"protocol": "Claude"}`)

	// Gemini：toolConfig 归一；snake_case 的 thinking 字段；system_instruction；contents 内非字典项。
	gemini := ExtractClientRequestParams(mustJSON(t, `{
		"toolConfig": {"functionCallingConfig": {"mode": "AUTO", "allowedFunctionNames": ["a", "b"]}},
		"system_instruction": {"parts": []},
		"contents": ["x", {"parts": [{"text": "a"}]}, {"parts": [{"inline_data": {"mime_type": "image/png"}}]}],
		"generationConfig": {"thinkingConfig": {"thinking_level": "HIGH", "thinkingBudget": 0, "include_thoughts": false}}
	}`), "/v1beta/models/m:generateContent")
	assertJSON(t, gemini, `{
		"protocol": "Gemini",
		"api_version": "v1beta",
		"stream_requested": false,
		"message_count": 3,
		"image_count": 1,
		"has_system_prompt": true,
		"requested_thinking": {"raw_field": "thinkingConfig", "level": "high", "enabled": false, "budget": 0, "include_thoughts": false},
		"tool_choice": "auto(2)"
	}`)
	gemini = ExtractClientRequestParams(mustJSON(t, `{"systemInstruction": {}, "tools": [{"functionDeclarations": []}]}`), "/v1beta/models/m:generateContent")
	assertJSON(t, gemini, `{"protocol": "Gemini", "api_version": "v1beta", "stream_requested": false}`)

	// 模型后缀：-nothinking / -max / -search；显式 reasoning_effort 优先于后缀。
	assertJSON(t, ExtractClientRequestParams(mustJSON(t, `{"model": "gemini-2.5-pro-nothinking"}`), "/v1/chat/completions"),
		`{"protocol": "Chat", "requested_thinking": {"enabled": false, "budget": 0, "raw_field": "suffix"}}`)
	assertJSON(t, ExtractClientRequestParams(mustJSON(t, `{"model": "gemini-2.5-pro-MAX"}`), "/v1/chat/completions"),
		`{"protocol": "Chat", "requested_thinking": {"enabled": true, "level": "high", "raw_field": "suffix"}}`)
	assertJSON(t, ExtractClientRequestParams(mustJSON(t, `{"model": "gemini-2.5-pro-max", "reasoning_effort": "low"}`), "/v1/chat/completions"),
		`{"protocol": "Chat", "requested_thinking": {"level": "low", "enabled": true, "raw_field": "reasoning_effort"}}`)
	assertJSON(t, ExtractClientRequestParams(mustJSON(t, `{"model": "m-search", "stream": false}`), "/v1/chat/completions"),
		`{"protocol": "Chat", "stream_requested": false, "search_enabled": true}`)

	// reasoning_effort=none → enabled=false；expose_reasoning=false → include_thoughts=false；
	// 单独的 enable_thinking；thinking_budget=0 覆盖 effort 的 enabled。
	thinking := ExtractClientRequestParams(mustJSON(t, `{"model": "m", "reasoning_effort": " NONE ", "expose_reasoning": false}`), "/v1/chat/completions")
	assertJSON(t, core.AsMap(thinking["requested_thinking"]), `{"level": "none", "enabled": false, "raw_field": "reasoning_effort", "include_thoughts": false}`)
	thinking = ExtractClientRequestParams(mustJSON(t, `{"model": "m", "enable_thinking": false}`), "/v1/chat/completions")
	assertJSON(t, core.AsMap(thinking["requested_thinking"]), `{"enabled": false, "raw_field": "enable_thinking"}`)
	thinking = ExtractClientRequestParams(mustJSON(t, `{"model": "m", "reasoning_effort": "high", "thinking_budget": 0, "enable_thinking": true}`), "/v1/chat/completions")
	assertJSON(t, core.AsMap(thinking["requested_thinking"]), `{"level": "high", "enabled": false, "raw_field": "thinking_budget", "budget": 0}`)

	// Responses：effort=none → enabled=false；summary 非空 → include_thoughts；developer 输入项；图片计数。
	responses := ExtractClientRequestParams(mustJSON(t, `{
		"reasoning": {"effort": "none", "summary": "auto"},
		"input": [{"role": "developer", "content": "x"}, {"type": "input_image", "image_url": "u"}, {"role": "user", "content": [{"type": "input_image"}]}, "plain"],
		"text": {"format": {"type": "json_object"}},
		"max_tokens": 256
	}`), "/v1/responses")
	assertJSON(t, responses, `{
		"protocol": "Responses",
		"has_system_prompt": true,
		"message_count": 4,
		"image_count": 2,
		"requested_max_output_tokens": 256,
		"max_output_tokens": 256,
		"response_format": "json_object",
		"requested_thinking": {"raw_field": "reasoning.effort", "level": "none", "enabled": false, "include_thoughts": true}
	}`)
	responses = ExtractClientRequestParams(mustJSON(t, `{"reasoning": {}}`), "/v1/responses")
	assertJSON(t, responses, `{"protocol": "Responses"}`)

	// 非布尔 stream 与路径动作的回退；非正 / 非整数上限忽略；temperature 四舍五入到 4 位。
	if got := ExtractClientRequestParams(mustJSON(t, `{"stream": "yes"}`), "/v1beta/models/m:generateContent")["stream_requested"]; got != false {
		t.Errorf("non-bool stream fallback: %v", got)
	}
	if got := ExtractClientRequestParams(mustJSON(t, `{"stream": "yes"}`), "/v1/chat/completions")["stream_requested"]; got != nil {
		t.Errorf("non-bool stream on chat: %v", got)
	}
	for _, bad := range []string{`{"max_tokens": 0}`, `{"max_tokens": -5}`, `{"max_tokens": 10.5}`, `{"max_tokens": "9"}`} {
		if p := ExtractClientRequestParams(mustJSON(t, bad), "/v1/chat/completions"); p["max_output_tokens"] != nil {
			t.Errorf("%s: max_output_tokens must be ignored, got %v", bad, p["max_output_tokens"])
		}
	}
	rounded := ExtractClientRequestParams(mustJSON(t, `{"temperature": 0.123456, "top_p": 1.00001, "top_k": 3, "presence_penalty": true, "frequency_penalty": -2.5, "n": 2, "seed": -1}`), "/v1/chat/completions")
	assertJSON(t, rounded, `{"protocol": "Chat", "temperature": 0.1235, "top_p": 1.0, "top_k": 3, "frequency_penalty": -2.5, "candidate_count": 2, "seed": -1}`)

	// response_format 归一（_normalize_response_format）。
	for body, want := range map[string]string{
		`{"response_format": {"type": "json_schema", "json_schema": {"name": "x"}}}`: "json_schema",
		`{"response_format": {"type": "text"}}`:                                      "text",
		`{"response_format": {"format": {"type": "json_object"}}}`:                   "json_object",
		`{"response_format": " JSON "}`:                                              "JSON",
		`{"response_format": {"type": ""}}`:                                          "",
		`{"response_format": {"foo": 1}}`:                                            "",
		`{"response_format": {}}`:                                                    "",
		`{"response_format": "   "}`:                                                 "",
	} {
		p := ExtractClientRequestParams(mustJSON(t, body), "/v1/chat/completions")
		if want == "" {
			if _, ok := p["response_format"]; ok {
				t.Errorf("%s: response_format must be absent, got %v", body, p["response_format"])
			}
		} else if p["response_format"] != want {
			t.Errorf("%s: response_format = %v, want %q", body, p["response_format"], want)
		}
	}

	// Embedding：items / 空 encoding_format。
	assertJSON(t, ExtractClientRequestParams(mustJSON(t, `{"items": [1, 2], "encoding_format": ""}`), "/v1/embeddings"),
		`{"protocol": "Embedding", "message_count": 2}`)
	assertJSON(t, ExtractClientRequestParams(nil, "/v1/chat/completions"), `{}`)
	assertJSON(t, ExtractClientRequestParams(map[string]any{"model": 5}, "/v1beta/models/gemini-2.5-pro:streamGenerateContent"),
		`{"protocol": "Gemini", "api_version": "v1beta", "stream_requested": true}`)
}
