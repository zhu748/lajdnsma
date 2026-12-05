package responses

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/protocol/openai"
)

// ---------- helpers ----------

type sseEvent struct {
	name string
	data map[string]any
}

// parseSSE 解析 StreamEncoder 输出的 SSE 文本，并校验每帧的 type 与 event 名一致。
func parseSSE(t *testing.T, text string) []sseEvent {
	t.Helper()
	var events []sseEvent
	for _, block := range strings.Split(text, "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var ev sseEvent
		var data string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				data = strings.TrimPrefix(line, "data: ")
			default:
				t.Fatalf("unexpected SSE line %q in block %q", line, block)
			}
		}
		if ev.name == "" || data == "" {
			t.Fatalf("incomplete SSE block %q", block)
		}
		if err := json.Unmarshal([]byte(data), &ev.data); err != nil {
			t.Fatalf("bad SSE data %q: %v", data, err)
		}
		if ev.data["type"] != ev.name {
			t.Fatalf("event %s carries type %v", ev.name, ev.data["type"])
		}
		events = append(events, ev)
	}
	return events
}

func eventNames(events []sseEvent) []string {
	names := make([]string, len(events))
	for i, ev := range events {
		names[i] = ev.name
	}
	return names
}

func checkSequence(t *testing.T, events []sseEvent) {
	t.Helper()
	for i, ev := range events {
		if got, _ := ev.data["sequence_number"].(float64); int(got) != i+1 {
			t.Fatalf("event %d (%s) has sequence_number %v", i, ev.name, ev.data["sequence_number"])
		}
	}
}

func sub(t *testing.T, value any, path ...string) any {
	t.Helper()
	for _, key := range path {
		switch node := value.(type) {
		case map[string]any:
			value = node[key]
		case []any:
			if key == "0" && len(node) > 0 {
				value = node[0]
				continue
			}
			t.Fatalf("cannot index list with %q", key)
		default:
			t.Fatalf("value at %v is %T, want map/list", path, value)
		}
	}
	return value
}

func wantString(t *testing.T, got any, want string, what string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s = %#v, want %q", what, got, want)
	}
}

// wantJSON 按语义比较 JSON：键顺序无关（Go 的 map 编码按字典序，Python 按插入序）。
func wantJSON(t *testing.T, got any, wantText string, what string) {
	t.Helper()
	var want any
	if err := json.Unmarshal([]byte(wantText), &want); err != nil {
		t.Fatalf("%s: bad want JSON %q: %v", what, wantText, err)
	}
	gotCanon := canonicalJSON(t, got)
	wantCanon := canonicalJSON(t, want)
	if gotCanon != wantCanon {
		t.Fatalf("%s = %s, want %s", what, gotCanon, wantCanon)
	}
}

func canonicalJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := core.MarshalJSON(value)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(raw)
}

func wantNumber(t *testing.T, got any, want float64, what string) {
	t.Helper()
	num, ok := got.(float64)
	if !ok || num != want {
		t.Fatalf("%s = %#v, want %v", what, got, want)
	}
}

func wantPrefix(t *testing.T, got any, prefix string, what string) string {
	t.Helper()
	s, ok := got.(string)
	if !ok || !strings.HasPrefix(s, prefix) {
		t.Fatalf("%s = %#v, want prefix %q", what, got, prefix)
	}
	return s
}

func withSettings(t *testing.T, fn func(s *config.Settings)) {
	t.Helper()
	prev := config.Get()
	config.Update(fn)
	t.Cleanup(func() { config.Set(prev) })
}

func withAvailableModels(t *testing.T, models ...string) {
	t.Helper()
	prev := gemini.GetAvailableModels()
	gemini.SetAvailableModels(models)
	t.Cleanup(func() { gemini.SetAvailableModels(prev) })
}

// geminiResponse 构造一个 Gemini 流式分片 / 完整响应。
func geminiResponse(parts []any, finish string, usage map[string]any) *core.GeminiResponse {
	data := map[string]any{}
	if len(parts) > 0 || finish != "" {
		candidate := map[string]any{}
		if parts != nil {
			candidate["content"] = map[string]any{"parts": parts}
		}
		if finish != "" {
			candidate["finishReason"] = finish
		}
		data["candidates"] = []any{candidate}
	}
	if usage != nil {
		data["usageMetadata"] = usage
	}
	return core.WrapGemini(data)
}

// jsonOf 用 core.MarshalJSON 序列化任意值，便于逐字段比对。
func jsonOf(t *testing.T, value any) string {
	t.Helper()
	raw, err := core.MarshalJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func wantRequestError(t *testing.T, err error, status int, detail string) {
	t.Helper()
	re, ok := err.(*RequestError)
	if !ok {
		t.Fatalf("error = %#v, want *RequestError", err)
	}
	if re.StatusCode != status || re.Detail != detail {
		t.Fatalf("RequestError = {%d, %q}, want {%d, %q}", re.StatusCode, re.Detail, status, detail)
	}
}

// ---------- ConvertRequest ----------

func testFromGemini(rc *core.GeminiResponse, model string) map[string]any {
	chat := openai.FromGeminiContext(context.Background(), rc, model, false)
	return openai.OpenAIChatToResponseAPI(chat, nil)
}

func testFromGeminiWithRequest(rc *core.GeminiResponse, model string, payload map[string]any) map[string]any {
	chat := openai.FromGeminiContext(context.Background(), rc, model, false)
	return openai.OpenAIChatToResponseAPI(chat, payload)
}

func TestConvertRequestInputString(t *testing.T) {
	withAvailableModels(t)
	req, err := ConvertRequest(context.Background(), map[string]any{"model": "gpt-4.1", "input": "Hello"})
	if err != nil {
		t.Fatal(err)
	}
	wantString(t, req.Model, "gpt-4.1", "model")
	wantString(t, req.SourceProtocol, "responses", "source_protocol")
	wantJSON(t, req.Messages, `[{"content":"Hello","role":"user"}]`, "messages")
	// pydantic 默认值：temperature 0.7、stream false、enable_thinking True、tool_choice "auto"。
	if req.Temperature == nil || *req.Temperature != 0.7 {
		t.Fatalf("temperature = %v, want 0.7", req.Temperature)
	}
	if req.Stream {
		t.Fatal("stream should default to false")
	}
	if req.EnableThinking == nil || !*req.EnableThinking {
		t.Fatal("enable_thinking should default to true")
	}
	if req.ExposeReasoning {
		t.Fatal("expose_reasoning must stay unset")
	}
	wantString(t, req.ToolChoice, "auto", "tool_choice")
	if req.MaxTokens != nil || req.TopP != nil || req.ParallelToolCalls != nil || req.Tools != nil || req.ResponseFormat != nil {
		t.Fatalf("optional fields should be unset: %+v", req)
	}
	wantString(t, req.ReasoningEffort, "", "reasoning_effort")
}

func TestConvertRequestInstructionsAndParameters(t *testing.T) {
	withAvailableModels(t)
	payload := map[string]any{
		"model":               "gpt-4.1",
		"instructions":        "Be brief.",
		"input":               "Hi",
		"max_output_tokens":   256,
		"temperature":         0.2,
		"top_p":               0.9,
		"stream":              true,
		"parallel_tool_calls": false,
		"reasoning":           map[string]any{"effort": "High"},
		"text":                map[string]any{"format": map[string]any{"type": "json_object"}},
	}
	req, err := ConvertRequest(context.Background(), payload)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, req.Messages, `[{"content":"Be brief.","role":"system"},{"content":"Hi","role":"user"}]`, "messages")
	if req.MaxTokens == nil || *req.MaxTokens != 256 {
		t.Fatalf("max_tokens = %v, want 256", req.MaxTokens)
	}
	if req.Temperature == nil || *req.Temperature != 0.2 {
		t.Fatalf("temperature = %v, want 0.2", req.Temperature)
	}
	if req.TopP == nil || *req.TopP != 0.9 {
		t.Fatalf("top_p = %v, want 0.9", req.TopP)
	}
	if !req.Stream {
		t.Fatal("stream should be true")
	}
	if req.ParallelToolCalls == nil || *req.ParallelToolCalls {
		t.Fatalf("parallel_tool_calls = %v, want false", req.ParallelToolCalls)
	}
	wantString(t, req.ReasoningEffort, "high", "reasoning_effort")
	wantJSON(t, req.ResponseFormat, `{"type":"json_object"}`, "response_format")

	// json_schema 格式：去掉 type 后整体放进 json_schema。
	payload["text"] = map[string]any{"format": map[string]any{"type": "json_schema", "name": "out", "schema": map[string]any{"type": "object"}, "strict": true}}
	req, err = ConvertRequest(context.Background(), payload)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, req.ResponseFormat, `{"json_schema":{"name":"out","schema":{"type":"object"},"strict":true},"type":"json_schema"}`, "response_format")

	// 空 instructions 不产生 system 消息；max_completion_tokens 也可以提供 max_tokens。
	req, err = ConvertRequest(context.Background(), map[string]any{"model": "m", "instructions": "", "input": "Hi", "max_completion_tokens": 5})
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, req.Messages, `[{"content":"Hi","role":"user"}]`, "messages")
	if req.MaxTokens == nil || *req.MaxTokens != 5 {
		t.Fatalf("max_tokens = %v, want 5", req.MaxTokens)
	}
}

func TestConvertRequestInputArray(t *testing.T) {
	withAvailableModels(t)
	input := []any{
		"hi",
		map[string]any{"role": "user", "content": "yo"},
		map[string]any{"type": "message", "role": "developer", "content": []any{
			map[string]any{"type": "input_text", "text": "A"},
			map[string]any{"type": "output_text", "text": "B"},
		}},
		map[string]any{"type": "message", "role": "assistant", "content": []any{
			map[string]any{"type": "output_text", "text": "  "},
		}},
		map[string]any{"type": "reasoning", "summary": []any{}},
		map[string]any{"type": "input_text", "text": "T"},
		map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_image", "image_url": "data:image/png;base64,AAA", "detail": "low"},
			map[string]any{"type": "input_text", "text": "see image"},
		}},
	}
	req, err := ConvertRequest(context.Background(), map[string]any{"model": "m", "input": input})
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, req.Messages, `[{"content":"hi","role":"user"},{"content":"yo","role":"user"},{"content":"A\nB","role":"system"},{"content":"T","role":"user"},{"content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AAA","detail":"low"}},{"text":"see image","type":"text"}],"role":"user"}]`, "messages")
}

func TestConvertRequestFunctionCalls(t *testing.T) {
	withAvailableModels(t)
	input := []any{
		map[string]any{"type": "message", "role": "user", "content": "Weather in Paris?"},
		map[string]any{"type": "function_call", "call_id": "call_a", "name": "get_weather", "arguments": "{\"city\": \"Paris\"}"},
		map[string]any{"type": "function_call", "call_id": "call_b", "name": "get_time", "arguments": map[string]any{}},
		map[string]any{"type": "function_call_output", "call_id": "call_a", "output": map[string]any{"temp": 20}},
		map[string]any{"type": "function_call_output", "call_id": "call_b", "output": "12:00"},
		map[string]any{"type": "message", "role": "user", "content": "thanks"},
	}
	req, err := ConvertRequest(context.Background(), map[string]any{"model": "m", "input": input})
	if err != nil {
		t.Fatal(err)
	}
	wantJSON(t, req.Messages, `[{"content":"Weather in Paris?","role":"user"},{"content":null,"role":"assistant","tool_calls":[{"function":{"arguments":"{\"city\": \"Paris\"}","name":"get_weather"},"id":"call_a","type":"function"},{"function":{"arguments":"{}","name":"get_time"},"id":"call_b","type":"function"}]},{"content":"{\"temp\": 20}","name":"get_weather","role":"tool","tool_call_id":"call_a"},{"content":"12:00","name":"get_time","role":"tool","tool_call_id":"call_b"},{"content":"thanks","role":"user"}]`, "messages")

	// 工具结果引用了前面的调用，但没有 function_call 项 → 400。
	_, err = ConvertRequest(context.Background(), map[string]any{"model": "m", "input": []any{
		map[string]any{"type": "function_call_output", "call_id": "call_x", "output": "x"},
	}})
	wantRequestError(t, err, 400, "Tool result must reference a preceding function call; send the complete history")

	// arguments 必须是 JSON 对象。
	_, err = ConvertRequest(context.Background(), map[string]any{"model": "m", "input": []any{
		map[string]any{"type": "function_call", "call_id": "call_x", "name": "f", "arguments": "[1]"},
	}})
	wantRequestError(t, err, 400, "Function arguments must be an object")
}

func TestConvertRequestToolsAndToolChoice(t *testing.T) {
	withAvailableModels(t)
	tools := []any{
		map[string]any{"type": "function", "name": "get_weather", "description": "Get weather", "strict": true,
			"parameters": map[string]any{"type": "object", "properties": map[string]any{"city": map[string]any{"type": "string"}}}},
		map[string]any{"type": "function", "function": map[string]any{"name": "f2"}},
	}
	wantTools := `[{"function":{"description":"Get weather","name":"get_weather","parameters":{"properties":{"city":{"type":"string"}},"type":"object"},"strict":true},"type":"function"},{"function":{"name":"f2"},"type":"function"}]`

	req, err := ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "tools": tools,
		"tool_choice": map[string]any{"type": "function", "name": "get_weather"}})
	if err != nil {
		t.Fatal(err)
	}
	wantString(t, jsonOf(t, req.Tools), wantTools, "tools")
	wantString(t, jsonOf(t, req.ToolChoice), `{"function":{"name":"get_weather"},"type":"function"}`, "tool_choice")

	for choice, want := range map[any]string{"auto": "auto", "none": "none", "required": "required", nil: "auto"} {
		req, err = ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "tool_choice": choice})
		if err != nil {
			t.Fatal(err)
		}
		wantString(t, req.ToolChoice, want, "tool_choice")
	}

	// 空 tools 列表等价于未提供。
	req, err = ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "tools": []any{}})
	if err != nil {
		t.Fatal(err)
	}
	if req.Tools != nil {
		t.Fatalf("tools = %v, want nil", req.Tools)
	}

	for _, bad := range []struct {
		payload map[string]any
		detail  string
	}{
		{map[string]any{"model": "m", "input": "hi", "tools": map[string]any{"type": "function"}}, "tools must be an array"},
		{map[string]any{"model": "m", "input": "hi", "tools": []any{map[string]any{"type": "web_search"}}}, "Only function tools are supported by the Responses adapter"},
		{map[string]any{"model": "m", "input": "hi", "tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "f", "async": true}}}}, "Async function tools are not supported by this adapter"},
		{map[string]any{"model": "m", "input": "hi", "tools": []any{map[string]any{"type": "function"}}}, "Function tools require a name"},
		{map[string]any{"model": "m", "input": "hi", "tools": []any{map[string]any{"type": "function", "name": "f", "parameters": "x"}}}, "Function parameters must be a JSON Schema object"},
		{map[string]any{"model": "m", "input": "hi", "tool_choice": map[string]any{"type": "function"}}, "tool_choice.name must be a non-empty string"},
		{map[string]any{"model": "m", "input": "hi", "tool_choice": map[string]any{"type": "web_search"}}, "Unsupported Responses tool_choice"},
		{map[string]any{"model": "m", "input": "hi", "tool_choice": 5}, "tool_choice must be an object"},
		{map[string]any{"model": "m", "input": "hi", "text": "plain"}, "text must be an object"},
		{map[string]any{"model": "m", "input": "hi", "text": map[string]any{"format": map[string]any{"type": "xml"}}}, "Unsupported text.format"},
		{map[string]any{"model": "m", "input": "hi", "text": map[string]any{"format": map[string]any{"type": "json_schema"}}}, "text.format.schema must be a JSON Schema object"},
		{map[string]any{"model": "m", "input": "hi", "store": true}, "store is not supported by this stateless adapter"},
		{map[string]any{"model": "m", "input": "hi", "background": true}, "background is not supported by this stateless adapter"},
		{map[string]any{"model": "m", "input": "hi", "conversation": "c"}, "conversation is not supported by this stateless adapter"},
		{map[string]any{"model": "m", "input": "hi", "truncation": "auto"}, "Automatic truncation is not supported"},
		{map[string]any{"model": "m", "input": "hi", "previous_response_id": "resp_abc"}, "previous_response_id is not supported; send the complete conversation in input"},
		{map[string]any{"model": "m", "input": []any{map[string]any{"type": "item_reference", "id": "x"}}}, "Unsupported Responses input type: item_reference"},
		{map[string]any{"model": "m", "input": []any{map[string]any{"type": "message", "role": "tool", "content": "x"}}}, "Unsupported message role"},
		{map[string]any{"model": "m", "input": []any{map[string]any{"type": "message", "content": []any{map[string]any{"type": "input_file", "file_id": "f"}}}}}, "Unsupported Responses content type: input_file"},
		{map[string]any{"model": "m", "input": "hi", "instructions": 5}, "instructions must be a string"},
	} {
		_, err := ConvertRequest(context.Background(), bad.payload)
		wantRequestError(t, err, 400, bad.detail)
	}

	// truncation = "disabled" / null 是允许的。
	if _, err := ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "truncation": "disabled"}); err != nil {
		t.Fatal(err)
	}
}

func TestConvertRequestValidationErrors(t *testing.T) {
	withAvailableModels(t)

	_, err := ConvertRequest(context.Background(), map[string]any{"input": "hi"})
	wantRequestError(t, err, 422, "['body', 'model']: Field required")
	re := err.(*RequestError)
	if len(re.ValidationErrors) != 1 {
		t.Fatalf("validation errors = %v", re.ValidationErrors)
	}
	wantJSON(t, re.ValidationErrors, `[{"input":null,"loc":["body","model"],"msg":"Field required","type":"missing"}]`, "detail")
	status, body := ErrorResponse(err)
	if status != 422 {
		t.Fatalf("status = %d, want 422", status)
	}
	wantJSON(t, body, `{"detail":[{"input":null,"loc":["body","model"],"msg":"Field required","type":"missing"}]}`, "422 body")

	// 所有校验错误一起收集（pydantic 不在第一个错误处停止）。
	// stream: "yes" 在 pydantic lax 模式下合法（等价 True），不产生错误。
	_, err = ConvertRequest(context.Background(), map[string]any{"model": 7, "input": "hi", "temperature": "hot", "stream": "yes", "max_output_tokens": 0})
	re, ok := err.(*RequestError)
	if !ok || len(re.ValidationErrors) != 3 {
		t.Fatalf("error = %#v, want 3 validation errors", err)
	}
	wantJSON(t, re.ValidationErrors, `[`+
		`{"input":7,"loc":["body","model"],"msg":"Input should be a valid string","type":"string_type"},`+
		`{"input":"hot","loc":["body","temperature"],"msg":"Input should be a valid number, unable to parse string as a number","type":"float_parsing"},`+
		`{"input":0,"loc":["body","max_tokens"],"msg":"Input should be greater than 0","type":"greater_than"}]`, "detail")

	for _, bad := range []struct {
		value any
		msg   string
		kind  string
	}{
		{nil, "Input should be a valid number", "float_type"},
	} {
		_, err = ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "temperature": bad.value})
		re, ok := err.(*RequestError)
		if !ok || len(re.ValidationErrors) != 1 {
			t.Fatalf("temperature %v: error = %#v", bad.value, err)
		}
		wantString(t, re.ValidationErrors[0]["msg"], bad.msg, "msg")
		wantString(t, re.ValidationErrors[0]["type"], bad.kind, "type")
	}

	// 数值字符串走 pydantic lax 模式：可解析（"0.5" 合法）。
	if parsed, err := ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "temperature": "0.5"}); err != nil || parsed.Temperature == nil || *parsed.Temperature != 0.5 {
		t.Fatalf("temperature \"0.5\" should parse: %v %+v", err, parsed)
	}

	// 数值字符串走 pydantic lax 模式：可解析。
	req, err := ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "temperature": "0.1", "top_p": 1, "stream": false, "max_output_tokens": 12.0})
	if err != nil {
		t.Fatal(err)
	}
	if req.Temperature == nil || *req.Temperature != 0.1 || req.TopP == nil || *req.TopP != 1 || req.MaxTokens == nil || *req.MaxTokens != 12 {
		t.Fatalf("lax coercion failed: %+v", req)
	}

	// ValueError → Responses 形状的 400。
	_, err = ConvertRequest(context.Background(), map[string]any{"model": "m", "input": "hi", "store": true})
	status, body = ErrorResponse(err)
	if status != 400 {
		t.Fatalf("status = %d, want 400", status)
	}
	errObj, _ := body["error"].(map[string]any)
	wantString(t, body["status"], "failed", "status")
	wantString(t, body["object"], "response", "object")
	wantString(t, errObj["type"], "invalid_request_error", "error.type")
	wantString(t, errObj["code"], "400", "error.code")
	wantString(t, errObj["message"], "store is not supported by this stateless adapter", "error.message")
	wantPrefix(t, body["id"], "resp_", "id")

	// 直接拿到 protocol_validation 的 ValueError 时同样是 400。
	status, body = ErrorResponse(&openai.ValueError{Message: "boom"})
	errObj, _ = body["error"].(map[string]any)
	if status != 400 {
		t.Fatalf("status = %d, want 400", status)
	}
	wantString(t, errObj["code"], "400", "error.code")
	wantString(t, errObj["message"], "boom", "error.message")
}

func TestResolveModelAlias(t *testing.T) {
	withSettings(t, func(s *config.Settings) {
		s.EnableVertex = false
		s.ResponsesModelAliases = map[string]any{"gpt-5": "gemini-2.5-pro", "gpt-*": "gemini-2.5-flash"}
		s.ResponsesDefaultModel = "gemini-2.5-flash-lite"
		s.WhitelistModels = nil
	})
	withAvailableModels(t, "gemini-2.5-pro", "gemini-2.5-flash-lite")
	cases := map[string]string{
		"gemini-2.5-pro": "gemini-2.5-pro",        // 已在可用列表：原样返回
		"gpt-5":          "gemini-2.5-pro",        // 精确别名且目标可用
		"gpt-4o":         "gemini-2.5-flash-lite", // 通配别名目标不可用 → 默认模型
		"o3":             "gemini-2.5-flash-lite", // 无别名 → 默认模型
	}
	for model, want := range cases {
		if got := ResolveModelAlias(context.Background(), model); got != want {
			t.Errorf("ResolveModelAlias(%q) = %q, want %q", model, got, want)
		}
	}

	// 默认模型也不可用 → 白名单内首个可用模型；全部失败则不改写。
	withSettings(t, func(s *config.Settings) {
		s.EnableVertex = false
		s.ResponsesModelAliases = nil
		s.ResponsesDefaultModel = ""
		s.WhitelistModels = []string{"gemini-2.5-flash-lite", "gemini-2.5-pro"}
	})
	if got := ResolveModelAlias(context.Background(), "o3"); got != "gemini-2.5-pro" {
		t.Errorf("whitelist fallback = %q, want gemini-2.5-pro", got)
	}
	withAvailableModels(t)
	if got := ResolveModelAlias(context.Background(), "o3"); got != "o3" {
		t.Errorf("no available model: got %q, want unchanged", got)
	}

	// Vertex 模式：别名优先；非 gemini-* 的模型回落到默认模型，gemini-* 原样保留。
	withSettings(t, func(s *config.Settings) {
		s.EnableVertex = true
		s.ResponsesModelAliases = map[string]any{"gpt-5": "gemini-2.5-pro", "gpt-*": "gemini-2.5-flash"}
		s.ResponsesDefaultModel = "gemini-default"
	})
	vertex := map[string]string{
		"gpt-5":            "gemini-2.5-pro",
		"gpt-4o":           "gemini-2.5-flash",
		"claude-3":         "gemini-default",
		"gemini-2.5-flash": "gemini-2.5-flash",
	}
	for model, want := range vertex {
		if got := ResolveModelAlias(context.Background(), model); got != want {
			t.Errorf("vertex ResolveModelAlias(%q) = %q, want %q", model, got, want)
		}
	}

	// ConvertRequest 的最终模型名经过映射。
	withSettings(t, func(s *config.Settings) {
		s.EnableVertex = false
		s.ResponsesModelAliases = map[string]any{"gpt-5": "gemini-2.5-pro"}
		s.ResponsesDefaultModel = ""
		s.WhitelistModels = nil
	})
	withAvailableModels(t, "gemini-2.5-pro")
	req, err := ConvertRequest(context.Background(), map[string]any{"model": "gpt-5", "input": "hi"})
	if err != nil {
		t.Fatal(err)
	}
	wantString(t, req.Model, "gemini-2.5-pro", "mapped model")
}

func TestResponsesAliasUsesDeclaredOrder(t *testing.T) {
	t.Setenv("RESPONSES_MODEL_ALIASES", `{"gpt-*":"gemini-2.5-flash","gpt-4*":"gemini-2.5-pro","gpt-4o":"gemini-3-pro"}`)
	previous := config.Get()
	t.Cleanup(func() { config.Set(previous) })
	config.Set(config.Load())
	withAvailableModels(t, "gemini-2.5-flash", "gemini-2.5-pro", "gemini-3-pro")

	for _, vertexEnabled := range []bool{false, true} {
		config.Update(func(s *config.Settings) { s.EnableVertex = vertexEnabled })
		for model, want := range map[string]string{"gpt-4-mini": "gemini-2.5-flash", "gpt-4o": "gemini-3-pro"} {
			req, err := ConvertRequest(t.Context(), map[string]any{"model": model, "input": "hello"})
			if err != nil || req.Model != want {
				t.Errorf("Vertex=%t model=%s: request = %+v, error = %v, want %s", vertexEnabled, model, req, err, want)
			}
		}
	}
}

func TestFromGeminiTextAndThinking(t *testing.T) {
	rc := geminiResponse([]any{
		map[string]any{"text": "Let me think", "thought": true},
		map[string]any{"text": "Hello"},
	}, "STOP", map[string]any{"promptTokenCount": 3, "candidatesTokenCount": 4, "totalTokenCount": 7, "thoughtsTokenCount": 2})
	out := testFromGemini(rc, "gemini-2.5-pro")

	wantPrefix(t, out["id"], "resp_", "id")
	if len(out["id"].(string)) != len("resp_")+30 {
		t.Fatalf("id = %q, want resp_ + 30 chars", out["id"])
	}
	wantString(t, out["object"], "response", "object")
	wantString(t, out["status"], "completed", "status")
	wantString(t, out["model"], "gemini-2.5-pro", "model")
	if out["error"] != nil || out["incomplete_details"] != nil {
		t.Fatalf("error/incomplete_details should be nil: %v / %v", out["error"], out["incomplete_details"])
	}
	if _, ok := out["created_at"].(int64); !ok {
		t.Fatalf("created_at = %T, want int64", out["created_at"])
	}

	output, _ := out["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("output = %v, want 2 items", output)
	}
	reasoning, _ := output[0].(map[string]any)
	wantString(t, reasoning["type"], "reasoning", "reasoning.type")
	wantString(t, reasoning["status"], "completed", "reasoning.status")
	wantPrefix(t, reasoning["id"], "rs_", "reasoning.id")
	if len(reasoning["id"].(string)) != len("rs_")+30 {
		t.Fatalf("reasoning id = %q, want rs_ + 30 chars", reasoning["id"])
	}
	wantString(t, jsonOf(t, reasoning["summary"]), `[{"text":"Let me think","type":"summary_text"}]`, "summary")

	message, _ := output[1].(map[string]any)
	wantString(t, message["type"], "message", "message.type")
	wantString(t, message["status"], "completed", "message.status")
	wantString(t, message["role"], "assistant", "message.role")
	wantPrefix(t, message["id"], "msg_", "message.id")
	wantString(t, jsonOf(t, message["content"]), `[{"annotations":[],"text":"Hello","type":"output_text"}]`, "content")

	// output_tokens 包含思考 token。
	wantString(t, jsonOf(t, out["usage"]), `{"input_tokens":3,"output_tokens":6,"output_tokens_details":{"reasoning_tokens":2},"total_tokens":7}`, "usage")

	// 未提供请求载荷时的默认回显字段。
	wantString(t, jsonOf(t, out["tool_choice"]), `"auto"`, "tool_choice")
	wantString(t, jsonOf(t, out["tools"]), `[]`, "tools")
	wantString(t, jsonOf(t, out["text"]), `{"format":{"type":"text"}}`, "text")
	wantString(t, jsonOf(t, out["store"]), `false`, "store")
	wantString(t, jsonOf(t, out["truncation"]), `"disabled"`, "truncation")
	for _, key := range []string{"instructions", "metadata", "parallel_tool_calls", "previous_response_id", "reasoning", "temperature", "top_p"} {
		if _, ok := out[key]; !ok {
			t.Errorf("missing echo field %q", key)
		}
	}
	if out["instructions"] != nil || out["temperature"] != nil || out["parallel_tool_calls"] != nil {
		t.Errorf("unsent request fields should be nil: %v", out)
	}
	if meta, _ := out["metadata"].(map[string]any); len(meta) != 0 {
		t.Errorf("metadata = %v, want {}", out["metadata"])
	}
}

func TestFromGeminiFunctionCallAndEcho(t *testing.T) {
	rc := geminiResponse([]any{map[string]any{"functionCall": map[string]any{"name": "get_weather", "args": map[string]any{"city": "Paris"}}}}, "STOP", nil)
	payload := map[string]any{
		"instructions":         "Be brief",
		"metadata":             map[string]any{"a": "b"},
		"reasoning":            map[string]any{"effort": "low"},
		"store":                false,
		"temperature":          0.2,
		"text":                 map[string]any{"format": map[string]any{"type": "text"}},
		"tool_choice":          "required",
		"tools":                []any{map[string]any{"type": "function", "name": "get_weather"}},
		"top_p":                0.9,
		"truncation":           "auto",
		"parallel_tool_calls":  true,
		"previous_response_id": nil,
	}
	out := testFromGeminiWithRequest(rc, "gemini-2.5-flash", payload)
	wantString(t, out["status"], "completed", "status")
	wantString(t, out["model"], "gemini-2.5-flash", "model")

	output, _ := out["output"].([]any)
	if len(output) != 1 {
		t.Fatalf("output = %v, want 1 item", output)
	}
	call, _ := output[0].(map[string]any)
	wantString(t, call["type"], "function_call", "call.type")
	wantString(t, call["status"], "completed", "call.status")
	wantPrefix(t, call["id"], "fc_", "call.id")
	callID := wantPrefix(t, call["call_id"], "", "call_id")
	if callID == "" || callID == call["id"] {
		t.Fatalf("call_id = %q, want the chat tool_call id", callID)
	}
	wantString(t, call["name"], "get_weather", "call.name")
	if args, _ := call["arguments"].(string); !strings.Contains(args, `"city"`) || !strings.Contains(args, "Paris") {
		t.Fatalf("arguments = %q", call["arguments"])
	}
	if len(jsonOf(t, call)) == 0 {
		t.Fatal("arguments must be a JSON object string")
	}

	// 回显客户端请求字段。
	wantString(t, out["instructions"], "Be brief", "instructions")
	wantString(t, jsonOf(t, out["metadata"]), `{"a":"b"}`, "metadata")
	wantString(t, jsonOf(t, out["reasoning"]), `{"effort":"low"}`, "reasoning")
	wantString(t, jsonOf(t, out["store"]), `false`, "store")
	wantString(t, jsonOf(t, out["temperature"]), `0.2`, "temperature")
	wantString(t, jsonOf(t, out["tool_choice"]), `"required"`, "tool_choice")
	wantString(t, jsonOf(t, out["tools"]), `[{"name":"get_weather","type":"function"}]`, "tools")
	wantString(t, jsonOf(t, out["top_p"]), `0.9`, "top_p")
	wantString(t, jsonOf(t, out["truncation"]), `"auto"`, "truncation")
	wantString(t, jsonOf(t, out["parallel_tool_calls"]), `true`, "parallel_tool_calls")
	wantString(t, jsonOf(t, out["text"]), `{"format":{"type":"text"}}`, "text")
	// 没有正文时 usage 全零。
	wantString(t, jsonOf(t, out["usage"]), `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`, "usage")
}

func TestFromGeminiIncompleteAndEmpty(t *testing.T) {
	out := testFromGemini(geminiResponse([]any{map[string]any{"text": "Truncated"}}, "MAX_TOKENS", nil), "m")
	wantString(t, out["status"], "incomplete", "status")
	wantString(t, jsonOf(t, out["incomplete_details"]), `{"reason":"max_output_tokens"}`, "incomplete_details")
	wantString(t, sub(t, out, "output", "0", "status"), "incomplete", "output[0].status")

	out = testFromGemini(geminiResponse([]any{map[string]any{"text": "x"}}, "SAFETY", nil), "m")
	wantString(t, out["status"], "incomplete", "status")
	wantString(t, jsonOf(t, out["incomplete_details"]), `{"reason":"content_filter"}`, "incomplete_details")

	// 空响应：没有 message 项，输出为空列表。
	out = testFromGemini(geminiResponse(nil, "", nil), "m")
	wantString(t, jsonOf(t, out["output"]), `[]`, "output")
	wantString(t, out["status"], "completed", "status")

	// model 为空时沿用响应自身的模型名。
	out = testFromGemini(geminiResponse([]any{map[string]any{"text": "x"}}, "STOP", nil), "")
	wantString(t, out["model"], "gemini", "model")
}

func TestFromChatResponseErrors(t *testing.T) {
	// _adapt_json_response：上游错误 JSON 的 error.code 先被改写为 HTTP 状态码。
	out := AdaptErrorResponse(map[string]any{"error": map[string]any{"message": "Quota exceeded", "type": "rate_limit_exceeded", "code": "rate_limit"}}, 429, nil)
	wantString(t, out["object"], "response", "object")
	wantString(t, out["status"], "failed", "status")
	errObj, _ := out["error"].(map[string]any)
	wantString(t, errObj["message"], "Quota exceeded", "error.message")
	wantString(t, errObj["type"], "rate_limit_exceeded", "error.type")
	wantString(t, errObj["code"], "429", "error.code")
	if errObj["param"] != nil {
		t.Fatalf("error.param = %v, want nil", errObj["param"])
	}
	wantString(t, jsonOf(t, out["output"]), `[]`, "output")

	// 错误对象没有 code 时按 type 推断状态码；message 缺失时有默认文案。
	out = FromChatResponse(map[string]any{"error": map[string]any{"type": "server_error"}}, nil)
	errObj, _ = out["error"].(map[string]any)
	wantString(t, errObj["message"], "Upstream service error", "error.message")
	wantString(t, errObj["code"], "upstream_error", "error.code")
	wantString(t, errObj["type"], "server_error", "error.type")

	out = FromChatResponse(map[string]any{"error": map[string]any{"message": "slow down"}}, nil)
	errObj, _ = out["error"].(map[string]any)
	wantString(t, errObj["code"], "upstream_error", "error.code")
	wantString(t, errObj["type"], "server_error", "error.type")
}

// ---------- StreamEncoder ----------

func TestStreamEncoderEventOrder(t *testing.T) {
	e := NewStreamEncoder("gemini-2.5-pro")
	var sb strings.Builder
	sb.WriteString(e.Start())
	sb.WriteString(e.Start()) // 幂等：第二次不再输出
	if e.Finished() {
		t.Fatal("stream must not be finished after Start")
	}
	sb.WriteString(e.Encode(geminiResponse([]any{map[string]any{"text": "Let me", "thought": true}}, "", nil)))
	sb.WriteString(e.Encode(geminiResponse([]any{map[string]any{"text": " think", "thought": true}}, "", nil)))
	sb.WriteString(e.Encode(geminiResponse([]any{map[string]any{"text": "Hello"}}, "", nil)))
	sb.WriteString(e.Finish(geminiResponse(nil, "STOP", map[string]any{"promptTokenCount": 3, "candidatesTokenCount": 4, "totalTokenCount": 7})))

	events := parseSSE(t, sb.String())
	want := []string{
		EventResponseCreated,
		EventResponseInProgress,
		EventOutputItemAdded,
		EventReasoningSummaryPartAdded,
		EventReasoningSummaryTextDelta,
		EventReasoningSummaryTextDelta,
		EventOutputItemAdded,
		EventContentPartAdded,
		EventOutputTextDelta,
		EventReasoningSummaryTextDone,
		EventReasoningSummaryPartDone,
		EventOutputItemDone,
		EventOutputTextDone,
		EventContentPartDone,
		EventOutputItemDone,
		EventResponseCompleted,
	}
	if got := eventNames(events); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event order =\n%v\nwant\n%v", got, want)
	}
	checkSequence(t, events)

	created := events[0].data["response"].(map[string]any)
	wantString(t, created["id"], e.ResponseID(), "response.id")
	wantString(t, created["object"], "response", "response.object")
	wantString(t, created["status"], "in_progress", "status")
	wantString(t, created["model"], "gemini-2.5-pro", "model")
	wantString(t, jsonOf(t, created["output"]), `[]`, "output at creation")
	wantString(t, jsonOf(t, created["usage"]), `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`, "initial usage")
	if events[1].data["response"].(map[string]any)["status"] != "in_progress" {
		t.Fatal("response.in_progress must carry an in_progress response")
	}

	item := events[2].data["item"].(map[string]any)
	wantString(t, item["type"], "reasoning", "item.type")
	wantString(t, item["status"], "in_progress", "item.status")
	reasoningID := wantPrefix(t, item["id"], "rs_", "item.id")
	if len(reasoningID) != 3+32 {
		t.Fatalf("stream reasoning id = %q, want rs_ + uuid4().hex", reasoningID)
	}
	wantNumber(t, events[2].data["output_index"], 0, "output_index")
	wantString(t, events[2].data["response_id"], e.ResponseID(), "response_id")

	part := events[3].data
	wantString(t, part["item_id"], reasoningID, "item_id")
	wantNumber(t, part["summary_index"], 0, "summary_index")
	wantNumber(t, part["output_index"], 0, "output_index")
	wantString(t, jsonOf(t, part["part"]), `{"text":"","type":"summary_text"}`, "summary part")
	wantString(t, events[4].data["delta"], "Let me", "delta")
	wantString(t, events[5].data["delta"], " think", "delta")

	item = events[6].data["item"].(map[string]any)
	wantString(t, item["type"], "message", "item.type")
	wantString(t, item["role"], "assistant", "item.role")
	wantString(t, jsonOf(t, item["content"]), `[]`, "content at start")
	messageID := wantPrefix(t, item["id"], "msg_", "item.id")
	wantNumber(t, events[6].data["output_index"], 1, "output_index")

	part = events[7].data
	wantString(t, part["item_id"], messageID, "item_id")
	wantNumber(t, part["content_index"], 0, "content_index")
	wantString(t, jsonOf(t, part["part"]), `{"annotations":[],"text":"","type":"output_text"}`, "content part")
	wantString(t, events[8].data["delta"], "Hello", "delta")

	done := events[9].data
	wantString(t, done["item_id"], reasoningID, "item_id")
	wantNumber(t, done["summary_index"], 0, "summary_index")
	wantString(t, done["text"], "Let me think", "summary text")
	wantString(t, jsonOf(t, events[10].data["part"]), `{"text":"Let me think","type":"summary_text"}`, "done summary part")

	item = events[11].data["item"].(map[string]any)
	wantString(t, item["type"], "reasoning", "item.type")
	wantString(t, item["status"], "completed", "item.status")
	wantString(t, jsonOf(t, item["summary"]), `[{"text":"Let me think","type":"summary_text"}]`, "done item summary")
	wantNumber(t, events[11].data["output_index"], 0, "output_index")

	wantString(t, events[12].data["text"], "Hello", "output text")
	wantString(t, jsonOf(t, events[13].data["part"]), `{"annotations":[],"text":"Hello","type":"output_text"}`, "done content part")
	item = events[14].data["item"].(map[string]any)
	wantString(t, item["type"], "message", "item.type")
	wantString(t, item["status"], "completed", "item.status")
	wantString(t, jsonOf(t, item["content"]), `[{"annotations":[],"text":"Hello","type":"output_text"}]`, "done item content")

	final := events[15].data["response"].(map[string]any)
	wantString(t, final["status"], "completed", "final status")
	if final["error"] != nil || final["incomplete_details"] != nil {
		t.Fatalf("final error/incomplete_details = %v / %v", final["error"], final["incomplete_details"])
	}
	output, _ := final["output"].([]any)
	if len(output) != 2 {
		t.Fatalf("final output = %v", output)
	}
	wantString(t, jsonOf(t, output[0]), jsonOf(t, events[11].data["item"]), "final output[0]")
	wantString(t, jsonOf(t, output[1]), jsonOf(t, events[14].data["item"]), "final output[1]")
	wantString(t, jsonOf(t, final["usage"]), `{"input_tokens":3,"output_tokens":4,"total_tokens":7}`, "final response usage")
	wantString(t, jsonOf(t, events[15].data["usage"]), `{"input_tokens":3,"output_tokens":4,"total_tokens":7}`, "completed usage")

	// 终止之后不再输出。
	if !e.Finished() || e.Encode(geminiResponse([]any{map[string]any{"text": "late"}}, "", nil)) != "" || e.Finish(nil) != "" || e.Error("x", 500) != "" {
		t.Fatal("encoder must be inert after response.completed")
	}
}

func TestStreamEncoderToolCall(t *testing.T) {
	e := NewStreamEncoderContext(context.Background(), "gemini-2.5-flash")
	var sb strings.Builder
	sb.WriteString(e.Encode(geminiResponse([]any{map[string]any{"functionCall": map[string]any{"name": "get_weather", "args": map[string]any{"city": "Paris"}}}}, "", nil)))
	sb.WriteString(e.Finish(geminiResponse(nil, "STOP", map[string]any{"promptTokenCount": 5, "candidatesTokenCount": 2, "totalTokenCount": 7})))
	events := parseSSE(t, sb.String())

	want := []string{
		EventResponseCreated,
		EventResponseInProgress,
		EventOutputItemAdded,
		EventFunctionCallArgumentsDelta,
		EventFunctionCallArgumentsDone,
		EventOutputItemDone,
		EventResponseCompleted,
	}
	if got := eventNames(events); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event order =\n%v\nwant\n%v", got, want)
	}
	checkSequence(t, events)

	item := events[2].data["item"].(map[string]any)
	wantString(t, item["type"], "function_call", "item.type")
	wantString(t, item["status"], "in_progress", "item.status")
	itemID := wantPrefix(t, item["id"], "fc_", "item.id")
	wantString(t, item["name"], "get_weather", "item.name")
	wantString(t, item["arguments"], "", "item.arguments at start")
	callID, _ := item["call_id"].(string)
	if callID == "" {
		t.Fatalf("call_id = %v, want a non-empty id", item["call_id"])
	}
	wantNumber(t, events[2].data["output_index"], 0, "output_index")

	arguments, _ := events[3].data["delta"].(string)
	if !strings.Contains(arguments, "Paris") {
		t.Fatalf("arguments delta = %q", events[3].data["delta"])
	}
	wantString(t, events[3].data["item_id"], itemID, "item_id")
	wantString(t, events[3].data["response_id"], e.ResponseID(), "response_id")

	done := events[4].data
	wantString(t, done["item_id"], itemID, "item_id")
	wantString(t, done["name"], "get_weather", "name")
	wantString(t, done["arguments"], arguments, "arguments")

	item = events[5].data["item"].(map[string]any)
	wantString(t, item["status"], "completed", "item.status")
	wantString(t, item["arguments"], arguments, "item.arguments")
	wantString(t, item["call_id"], callID, "item.call_id")

	final := events[6].data["response"].(map[string]any)
	wantString(t, final["status"], "completed", "status")
	wantString(t, jsonOf(t, final["output"]), jsonOf(t, []any{item}), "final output")
	wantString(t, jsonOf(t, events[6].data["usage"]), `{"input_tokens":5,"output_tokens":2,"total_tokens":7}`, "usage")
}

func TestStreamEncoderEmptyAndIncomplete(t *testing.T) {
	// 没有任何输出项就以 finish_reason 结束：补一个空的 message 项。
	e := NewStreamEncoder("m")
	events := parseSSE(t, e.Finish(geminiResponse(nil, "STOP", nil)))
	want := []string{
		EventResponseCreated,
		EventResponseInProgress,
		EventOutputItemAdded,
		EventContentPartAdded,
		EventOutputTextDone,
		EventContentPartDone,
		EventOutputItemDone,
		EventResponseCompleted,
	}
	if got := eventNames(events); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event order = %v, want %v", got, want)
	}
	checkSequence(t, events)
	wantString(t, events[4].data["text"], "", "output_text.done text")
	output := events[7].data["response"].(map[string]any)["output"]
	wantString(t, jsonOf(t, output), `[{"content":[{"annotations":[],"text":"","type":"output_text"}],"id":`+jsonString(events[2].data["item"].(map[string]any)["id"])+`,"role":"assistant","status":"completed","type":"message"}]`, "final output")

	// MAX_TOKENS → response.incomplete。
	e = NewStreamEncoder("m")
	events = parseSSE(t, e.Finish(geminiResponse([]any{map[string]any{"text": "Trunc"}}, "MAX_TOKENS", nil)))
	if got := eventNames(events); strings.Join(got, ",") != "response.created,response.in_progress,response.output_item.added,response.content_part.added,response.output_text.delta,response.output_text.done,response.content_part.done,response.output_item.done,response.incomplete" {
		t.Fatalf("event order = %v", got)
	}
	checkSequence(t, events)
	final := events[len(events)-1].data["response"].(map[string]any)
	wantString(t, final["status"], "incomplete", "status")
	wantString(t, jsonOf(t, final["incomplete_details"]), `{"reason":"max_output_tokens"}`, "incomplete_details")
	wantString(t, sub(t, final, "output", "0", "status"), "incomplete", "output status")
}

func jsonString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestStreamEncoderFailed(t *testing.T) {
	// 上流在没有 finish_reason 的情况下结束 → incomplete_stream 错误 → response.failed。
	e := NewStreamEncoder("m")
	var sb strings.Builder
	sb.WriteString(e.Encode(geminiResponse([]any{map[string]any{"text": "Hi"}}, "", nil)))
	sb.WriteString(e.Finish(nil))
	events := parseSSE(t, sb.String())
	want := []string{
		EventResponseCreated,
		EventResponseInProgress,
		EventOutputItemAdded,
		EventContentPartAdded,
		EventOutputTextDelta,
		EventResponseFailed,
	}
	if got := eventNames(events); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event order = %v, want %v", got, want)
	}
	checkSequence(t, events)
	final := events[5].data["response"].(map[string]any)
	wantString(t, final["status"], "failed", "status")
	wantString(t, jsonOf(t, final["error"]), `{"code":"incomplete_stream","message":"Upstream stream ended without a finish reason.","type":"server_error"}`, "error")
	wantString(t, sub(t, final, "output", "0", "status"), "incomplete", "failed output item status")
	if _, ok := events[5].data["usage"]; ok {
		t.Fatal("response.failed must not carry usage")
	}
	if !e.Finished() {
		t.Fatal("stream should be finished")
	}

	// 流中途失败：error 取 responses_error_response 的形状，code 缺省为状态码字符串。
	e = NewStreamEncoder("m")
	events = parseSSE(t, e.Error("Upstream request failed", 502))
	if got := eventNames(events); strings.Join(got, ",") != "response.created,response.in_progress,response.failed" {
		t.Fatalf("event order = %v", got)
	}
	checkSequence(t, events)
	final = events[2].data["response"].(map[string]any)
	wantString(t, final["status"], "failed", "status")
	wantString(t, jsonOf(t, final["error"]), `{"code":"502","message":"Upstream request failed","type":"server_error"}`, "error")

	e = NewStreamEncoder("m")
	events = parseSSE(t, e.Error("Too many requests", 429))
	wantString(t, sub(t, events[2].data, "response", "error", "type"), "rate_limit_exceeded", "error.type")
	wantString(t, sub(t, events[2].data, "response", "error", "code"), "429", "error.code")

	// 上游在流中返回 error 分片：透传 error 对象后终止。
	e = NewStreamEncoder("m")
	sb.Reset()
	sb.WriteString(e.Encode(geminiResponse([]any{map[string]any{"text": "Hi"}}, "", nil)))
	sb.WriteString(e.Encode(core.WrapGemini(map[string]any{"error": map[string]any{"message": "Quota exceeded", "code": 429, "type": "rate_limit_exceeded"}})))
	sb.WriteString(e.Encode(geminiResponse([]any{map[string]any{"text": "late"}}, "", nil)))
	events = parseSSE(t, sb.String())
	if got := eventNames(events); strings.Join(got, ",") != "response.created,response.in_progress,response.output_item.added,response.content_part.added,response.output_text.delta,response.failed" {
		t.Fatalf("event order = %v", got)
	}
	wantString(t, jsonOf(t, sub(t, events[5].data, "response", "error")), `{"code":429,"message":"Quota exceeded","type":"rate_limit_exceeded"}`, "error")

	// 无效的上游分片 → 按流中断处理。
	e = NewStreamEncoder("m")
	events = parseSSE(t, e.Encode(core.WrapGemini(map[string]any{"error": map[string]any{"message": "boom"}})))
	if got := eventNames(events); strings.Join(got, ",") != "response.created,response.in_progress,response.failed" {
		t.Fatalf("event order = %v", got)
	}
}

func TestStreamEncoderTextAndFinishInOneChunk(t *testing.T) {
	// 常见的最后一块：正文 + finishReason + usage 一起到达。
	e := NewStreamEncoder("m")
	events := parseSSE(t, e.Finish(geminiResponse([]any{map[string]any{"text": "Hi"}}, "STOP", map[string]any{"promptTokenCount": 1, "candidatesTokenCount": 1, "totalTokenCount": 2})))
	want := []string{
		EventResponseCreated,
		EventResponseInProgress,
		EventOutputItemAdded,
		EventContentPartAdded,
		EventOutputTextDelta,
		EventOutputTextDone,
		EventContentPartDone,
		EventOutputItemDone,
		EventResponseCompleted,
	}
	if got := eventNames(events); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("event order = %v, want %v", got, want)
	}
	checkSequence(t, events)
	wantString(t, events[4].data["delta"], "Hi", "delta")
	wantString(t, jsonOf(t, events[8].data["usage"]), `{"input_tokens":1,"output_tokens":1,"total_tokens":2}`, "usage")
}
