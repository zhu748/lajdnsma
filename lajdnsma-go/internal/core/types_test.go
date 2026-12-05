package core

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type badJSON struct{}

func (badJSON) MarshalJSON() ([]byte, error) { return nil, errors.New("boom") }

func TestMarshalJSON(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{name: "compact", in: map[string]any{"a": 1, "b": "x"}, want: `{"a":1,"b":"x"}`},
		{name: "no html escaping", in: map[string]any{"html": "<b>&</b>"}, want: `{"html":"<b>&</b>"}`},
		{name: "raw non ascii", in: map[string]any{"zh": "你好"}, want: `{"zh":"你好"}`},
		{name: "raw line separators", in: map[string]any{"u": "a\u2028b\u2029c"}, want: `{"u":"a` + "\u2028" + `b` + "\u2029" + `c"}`},
		{name: "array", in: []any{1, "二", nil, true}, want: `[1,"二",null,true]`},
		{name: "empty map", in: map[string]any{}, want: `{}`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MarshalJSON(tc.in)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if string(got) != tc.want {
				t.Fatalf("MarshalJSON = %q, want %q", got, tc.want)
			}
			if strings.HasSuffix(string(got), "\n") {
				t.Fatalf("output must not end with newline: %q", got)
			}
		})
	}
}

func TestMarshalJSONErrors(t *testing.T) {
	if _, err := MarshalJSON(make(chan int)); err == nil {
		t.Fatal("channel must fail to marshal")
	}
}

func TestMarshalIndent(t *testing.T) {
	got := MarshalIndent(map[string]any{"a": 1, "b": []any{1, 2}, "html": "<x>"})
	want := "{\n    \"a\": 1,\n    \"b\": [\n        1,\n        2\n    ],\n    \"html\": \"<x>\"\n}"
	if got != want {
		t.Fatalf("MarshalIndent = %q, want %q", got, want)
	}
	if strings.HasSuffix(got, "\n") {
		t.Fatal("output must not end with newline")
	}
	if MarshalIndent(badJSON{}) != "{}" {
		t.Fatalf("error fallback = %q", MarshalIndent(badJSON{}))
	}
}

func TestUnmarshal(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want any
	}{
		{name: "integer becomes float64", in: "1", want: float64(1)},
		{name: "float", in: "1.5", want: 1.5},
		{name: "exponent", in: "1e3", want: float64(1000)},
		{name: "big integer preserves exact value", in: "9007199254740993", want: json.Number("9007199254740993")},
		{name: "nested", in: `{"a":1,"b":[2,3.5],"c":"x","d":null,"e":true}`, want: map[string]any{
			"a": float64(1),
			"b": []any{float64(2), 3.5},
			"c": "x",
			"d": nil,
			"e": true,
		}},
		{name: "empty object", in: `{}`, want: map[string]any{}},
		{name: "string", in: `"你好"`, want: "你好"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Unmarshal([]byte(tc.in))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Unmarshal(%s) = %#v, want %#v", tc.in, got, tc.want)
			}
		})
	}
}

func TestUnmarshalInvalid(t *testing.T) {
	if _, err := Unmarshal([]byte("{oops")); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}

func TestAsAccessors(t *testing.T) {
	m := map[string]any{"k": "v"}
	if got := AsMap(m); !reflect.DeepEqual(got, m) {
		t.Fatalf("AsMap = %#v", got)
	}
	if AsMap("x") != nil || AsMap(nil) != nil {
		t.Fatal("AsMap must be nil for non-map")
	}
	s := []any{1}
	if got := AsSlice(s); !reflect.DeepEqual(got, s) {
		t.Fatalf("AsSlice = %#v", got)
	}
	if AsSlice("x") != nil || AsSlice(nil) != nil {
		t.Fatal("AsSlice must be nil for non-slice")
	}
	if AsString("x") != "x" || AsString(5) != "" || AsString(nil) != "" {
		t.Fatal("AsString mismatch")
	}

	floatCases := []struct {
		name string
		in   any
		want float64
		ok   bool
	}{
		{name: "float64", in: float64(1.5), want: 1.5, ok: true},
		{name: "int", in: 2, want: 2, ok: true},
		{name: "int64", in: int64(3), want: 3, ok: true},
		{name: "json number", in: json.Number("4.5"), want: 4.5, ok: true},
		{name: "bad json number", in: json.Number("x"), ok: false},
		{name: "string", in: "1", ok: false},
		{name: "nil", in: nil, ok: false},
	}
	for _, tc := range floatCases {
		got, ok := AsFloat(tc.in)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("AsFloat(%v) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	intCases := []struct {
		name string
		in   any
		want int
		ok   bool
	}{
		{name: "positive", in: 3.9, want: 3, ok: true},
		{name: "negative truncates", in: -3.9, want: -3, ok: true},
		{name: "int", in: 7, want: 7, ok: true},
		{name: "string", in: "7", ok: false},
	}
	for _, tc := range intCases {
		got, ok := AsInt(tc.in)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Fatalf("AsInt(%v) = (%v, %v), want (%v, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}

	if !AsBool(true) || AsBool("true") || AsBool(nil) {
		t.Fatal("AsBool mismatch")
	}
}

func TestGetHelpers(t *testing.T) {
	m := map[string]any{
		"map":    map[string]any{"a": 1},
		"slice":  []any{1},
		"string": "s",
		"other":  5,
	}
	if got := GetMap(m, "map"); !reflect.DeepEqual(got, map[string]any{"a": 1}) {
		t.Fatalf("GetMap = %#v", got)
	}
	if GetMap(m, "missing") != nil || GetMap(m, "other") != nil || GetMap(nil, "map") != nil {
		t.Fatal("GetMap must be nil for missing/wrong/nil map")
	}
	if got := GetSlice(m, "slice"); !reflect.DeepEqual(got, []any{1}) {
		t.Fatalf("GetSlice = %#v", got)
	}
	if GetSlice(m, "missing") != nil || GetSlice(m, "other") != nil || GetSlice(nil, "slice") != nil {
		t.Fatal("GetSlice must be nil for missing/wrong/nil map")
	}
	if GetString(m, "string") != "s" {
		t.Fatal("GetString mismatch")
	}
	if GetString(m, "missing") != "" || GetString(m, "other") != "" || GetString(nil, "string") != "" {
		t.Fatal("GetString must be empty for missing/wrong/nil map")
	}
}

func TestSSEHelpers(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "data", got: SSEData(map[string]any{"a": 1}), want: "data: {\"a\":1}\n\n"},
		{name: "data no html escape", got: SSEData(map[string]any{"a": "<"}), want: "data: {\"a\":\"<\"}\n\n"},
		{name: "data marshal error", got: SSEData(make(chan int)), want: ""},
		{name: "text", got: SSEText("x"), want: "data: x\n\n"},
		{name: "done", got: SSEDone(), want: "data: [DONE]\n\n"},
		{name: "event", got: SSEEvent("ping", map[string]any{"a": 1}), want: "event: ping\ndata: {\"a\":1}\n\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("got %q, want %q", tc.got, tc.want)
			}
		})
	}
}

func TestChatCompletionRequestUnmarshalJSON(t *testing.T) {
	tests := []struct {
		name         string
		body         string
		wantMax      int
		wantMaxSet   bool
		wantExpose   bool
		wantProvided bool
	}{
		{name: "max_tokens", body: `{"max_tokens":10}`, wantMax: 10, wantMaxSet: true},
		{name: "max_completion_tokens alias", body: `{"max_completion_tokens":20}`, wantMax: 20, wantMaxSet: true},
		// AliasChoices：max_completion_tokens 优先（pydantic 取第一个命中别名）。
		{name: "max_completion_tokens wins", body: `{"max_tokens":10,"max_completion_tokens":20}`, wantMax: 20, wantMaxSet: true},
		{name: "ignored alias can be malformed", body: `{"max_tokens":[],"max_completion_tokens":20}`, wantMax: 20, wantMaxSet: true},
		{name: "explicit null wins", body: `{"max_tokens":10,"max_completion_tokens":null}`},
		{name: "neither", body: `{}`},
		{name: "expose true", body: `{"expose_reasoning":true}`, wantExpose: true, wantProvided: true},
		{name: "expose false is provided", body: `{"expose_reasoning":false}`, wantExpose: false, wantProvided: true},
		{name: "expose null is not provided", body: `{"expose_reasoning":null}`, wantProvided: false},
		{name: "expose absent", body: `{}`, wantProvided: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var req ChatCompletionRequest
			if err := json.Unmarshal([]byte(tc.body), &req); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantMaxSet {
				if req.MaxTokens == nil || *req.MaxTokens != tc.wantMax {
					t.Fatalf("MaxTokens = %v, want %d", req.MaxTokens, tc.wantMax)
				}
			} else if req.MaxTokens != nil {
				t.Fatalf("MaxTokens = %v, want nil", *req.MaxTokens)
			}
			if req.ExposeReasoning != tc.wantExpose {
				t.Fatalf("ExposeReasoning = %v, want %v", req.ExposeReasoning, tc.wantExpose)
			}
			if req.ExposeReasoningProvided != tc.wantProvided {
				t.Fatalf("ExposeReasoningProvided = %v, want %v", req.ExposeReasoningProvided, tc.wantProvided)
			}
		})
	}

	var req ChatCompletionRequest
	if err := json.Unmarshal([]byte(`{"temperature":0.2,"n":3,"enable_thinking":false,"tool_choice":"none"}`), &req); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if req.TemperatureOrDefault() != 0.2 || req.NOrDefault() != 3 || req.EnableThinkingOrDefault() || req.ToolChoiceOrDefault() != "none" {
		t.Fatalf("explicit defaults mismatch: %#v", req)
	}
	var empty ChatCompletionRequest
	if empty.TemperatureOrDefault() != 0.7 || empty.NOrDefault() != 1 || !empty.EnableThinkingOrDefault() || empty.ToolChoiceOrDefault() != "auto" {
		t.Fatal("fallback defaults mismatch")
	}
	if err := json.Unmarshal([]byte("{oops"), &ChatCompletionRequest{}); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}

func TestWrapGemini(t *testing.T) {
	data := map[string]any{
		"candidates": []any{
			map[string]any{
				"finishReason": "STOP",
				"content": map[string]any{"parts": []any{
					map[string]any{"text": "Hello"},
					map[string]any{"text": " world"},
					map[string]any{"text": "think", "thought": true},
					map[string]any{
						"functionCall":     map[string]any{"name": "f", "args": map[string]any{"a": 1}},
						"thoughtSignature": "SIG",
					},
				}},
			},
		},
		"usageMetadata": map[string]any{
			"promptTokenCount":     1,
			"candidatesTokenCount": 2,
			"totalTokenCount":      3,
			"thoughtsTokenCount":   4,
		},
	}
	resp := WrapGemini(data)
	if resp.Model() != "gemini" {
		t.Fatalf("default model = %q", resp.Model())
	}
	if resp.Text() != "Hello world" {
		t.Fatalf("text = %q", resp.Text())
	}
	if resp.Thoughts() == nil || *resp.Thoughts() != "think" {
		t.Fatalf("thoughts = %v", resp.Thoughts())
	}
	if resp.FinishReason() != "STOP" {
		t.Fatalf("finishReason = %q", resp.FinishReason())
	}
	calls := resp.FunctionCalls()
	if len(calls) != 1 || calls[0]["name"] != "f" {
		t.Fatalf("functionCalls = %#v", calls)
	}
	google := GetMap(GetMap(calls[0], "extra_content"), "google")
	if GetString(google, "thought_signature") != "SIG" {
		t.Fatalf("signature = %#v", calls[0])
	}
	if args := GetMap(calls[0], "args"); !reflect.DeepEqual(args, map[string]any{"a": 1}) {
		t.Fatalf("args = %#v", args)
	}
	if resp.PromptTokenCount() == nil || *resp.PromptTokenCount() != 1 ||
		resp.CandidatesTokenCount() == nil || *resp.CandidatesTokenCount() != 2 ||
		resp.TotalTokenCount() == nil || *resp.TotalTokenCount() != 3 ||
		resp.ThoughtsTokenCount() == nil || *resp.ThoughtsTokenCount() != 4 {
		t.Fatal("usage tokens mismatch")
	}
	if resp.IsEmpty() {
		t.Fatal("response with text must not be empty")
	}
	resp.SetModel("gemini-3.6-flash")
	if resp.Model() != "gemini-3.6-flash" {
		t.Fatalf("model = %q", resp.Model())
	}
	if !strings.Contains(resp.JSONDumps(), "\n    \"candidates\"") {
		t.Fatalf("JSONDumps = %q", resp.JSONDumps())
	}
}

func TestWrapGeminiThoughtSignatureAlias(t *testing.T) {
	resp := WrapGemini(map[string]any{"candidates": []any{
		map[string]any{"content": map[string]any{"parts": []any{
			map[string]any{
				"functionCall":      map[string]any{"name": "f"},
				"thought_signature": "SIG2",
			},
		}}},
	}})
	calls := resp.FunctionCalls()
	if len(calls) != 1 {
		t.Fatalf("calls = %#v", calls)
	}
	google := GetMap(GetMap(calls[0], "extra_content"), "google")
	if GetString(google, "thought_signature") != "SIG2" {
		t.Fatalf("signature = %#v", calls[0])
	}
}

func TestWrapGeminiEdgeCases(t *testing.T) {
	if resp := WrapGemini(nil); resp == nil || !resp.IsEmpty() || resp.Text() != "" {
		t.Fatal("nil data must produce an empty wrapper")
	}
	if resp := WrapGemini(map[string]any{}); !resp.IsEmpty() || resp.Thoughts() != nil || resp.FunctionCalls() != nil {
		t.Fatal("empty data must produce an empty wrapper")
	}
	if resp := WrapGemini(map[string]any{}); resp.PromptTokenCount() != nil || resp.TotalTokenCount() != nil {
		t.Fatal("missing usage must yield nil token counts")
	}
	resp := WrapGemini(map[string]any{"candidates": []any{
		map[string]any{"content": map[string]any{"parts": []any{
			map[string]any{"functionCall": map[string]any{"name": "f"}},
		}}},
	}})
	if resp.IsEmpty() {
		t.Fatal("function call only must not be empty")
	}
	var nilResp *GeminiResponse
	if !nilResp.IsEmpty() {
		t.Fatal("nil response must be empty")
	}
}

// TestMarshalJSONLineSeparators：Python json.dumps(ensure_ascii=False) 不转义
// U+2028/U+2029，Go 需要还原；但载荷里“字面文本 \u2028”必须保持转义状态，
// 否则会拼出非法 JSON（回归：曾经把 \\u2028 误还原成反斜杠+裸 U+2028）。
func TestMarshalJSONLineSeparators(t *testing.T) {
	// 真实的行分隔符：还原为原始 UTF-8 字节。
	got, err := MarshalJSON(map[string]any{"s": "a\u2028b\u2029c"})
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if want := "{\"s\":\"a\u2028b\u2029c\"}"; string(got) != want {
		t.Fatalf("real separators = %q, want %q", string(got), want)
	}

	// 字面文本：保持编码器输出，且必须是合法 JSON。
	for _, literal := range []string{`\u2028`, `\u2029`, `\\u2028`, `x\u2028`} {
		got, err := MarshalJSON(map[string]any{"s": literal})
		if err != nil {
			t.Fatalf("MarshalJSON(%q): %v", literal, err)
		}
		v, err := Unmarshal(got)
		if err != nil {
			t.Fatalf("literal %q produced invalid JSON %q: %v", literal, string(got), err)
		}
		if back, _ := v.(map[string]any)["s"].(string); back != literal {
			t.Fatalf("literal %q roundtrip = %q (%s)", literal, back, string(got))
		}
	}

	// 没有行分隔符时不额外分配（结果应与编码器输出逐字节相同）。
	plain, _ := MarshalJSON(map[string]any{"a": float64(1)})
	if string(plain) != `{"a":1}` {
		t.Fatalf("plain = %q", string(plain))
	}
}
