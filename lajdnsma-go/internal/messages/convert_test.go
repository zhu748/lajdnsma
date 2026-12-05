package messages

import (
	"reflect"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
)

func textTurn(role, text string) map[string]any {
	return map[string]any{"role": role, "parts": []any{map[string]any{"text": text}}}
}

func withConfig(t *testing.T, s *config.Settings) {
	t.Helper()
	old := config.Get()
	config.Set(s)
	t.Cleanup(func() { config.Set(old) })
}

func TestConvertOpenAIMessages(t *testing.T) {
	tests := []struct {
		name        string
		in          []map[string]any
		opt         ConvertOptions
		want        []map[string]any
		wantSystem  map[string]any
		wantEcho    string
		wantErr     string
		wantLogMsgs []string
	}{
		{
			name:       "empty messages",
			in:         nil,
			opt:        ConvertOptions{UseSystemPrompt: true},
			want:       []map[string]any{},
			wantSystem: nil,
		},
		{
			name: "leading system messages become systemInstruction",
			in: []map[string]any{
				{"role": "system", "content": "S1"},
				{"role": "system", "content": "S2"},
				{"role": "user", "content": "hi"},
			},
			opt:        ConvertOptions{UseSystemPrompt: true},
			want:       []map[string]any{textTurn("user", "hi")},
			wantSystem: map[string]any{"parts": []any{map[string]any{"text": "S1\nS2"}}},
		},
		{
			name: "system kept as user turn when use_system_prompt is false",
			in: []map[string]any{
				{"role": "system", "content": "S1"},
				{"role": "user", "content": "hi"},
			},
			opt:  ConvertOptions{UseSystemPrompt: false},
			want: []map[string]any{{"role": "user", "parts": []any{map[string]any{"text": "S1"}, map[string]any{"text": "hi"}}}},
		},
		{
			name: "assistant becomes model",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": "yo"},
			},
			opt:  ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{textTurn("user", "hi"), textTurn("model", "yo")},
		},
		{
			name: "consecutive turns merge",
			in: []map[string]any{
				{"role": "user", "content": "a"},
				{"role": "user", "content": "b"},
				{"role": "assistant", "content": "c"},
				{"role": "assistant", "content": "d"},
			},
			opt: ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{
				{"role": "user", "parts": []any{map[string]any{"text": "a"}, map[string]any{"text": "b"}}},
				{"role": "model", "parts": []any{map[string]any{"text": "c"}, map[string]any{"text": "d"}}},
			},
		},
		{
			name: "tool call and tool result",
			in: []map[string]any{
				{"role": "user", "content": "weather?"},
				{"role": "assistant", "content": nil, "tool_calls": []any{
					toolCall("call_1", "get_weather", `{"city":"Paris"}`),
				}},
				{"role": "tool", "tool_call_id": "call_1", "content": "sunny"},
			},
			opt: ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{
				textTurn("user", "weather?"),
				{"role": "model", "parts": []any{map[string]any{
					"functionCall": map[string]any{
						"name": "get_weather",
						"args": map[string]any{"city": "Paris"},
						"id":   "call_1",
					},
					"thoughtSignature": "skip_thought_signature_validator",
				}}},
				{"role": "function", "parts": []any{map[string]any{
					"functionResponse": map[string]any{
						"name":     "get_weather",
						"response": map[string]any{"content": "sunny"},
						"id":       "call_1",
					},
				}}},
			},
		},
		{
			name: "tool call keeps google thought signature on the part",
			in: []map[string]any{
				{"role": "user", "content": "weather?"},
				{"role": "assistant", "content": "let me check", "tool_calls": []any{
					map[string]any{
						"id": "call_1", "type": "function",
						"function":      map[string]any{"name": "get_weather", "arguments": `{"city":"Paris"}`},
						"extra_content": map[string]any{"google": map[string]any{"thought_signature": "SIG"}},
					},
				}},
				{"role": "tool", "tool_call_id": "call_1", "content": "sunny"},
			},
			opt: ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{
				textTurn("user", "weather?"),
				{"role": "model", "parts": []any{
					map[string]any{"text": "let me check"},
					map[string]any{
						"functionCall": map[string]any{
							"name": "get_weather",
							"args": map[string]any{"city": "Paris"},
							"id":   "call_1",
						},
						"thoughtSignature": "SIG",
					},
				}},
				{"role": "function", "parts": []any{map[string]any{
					"functionResponse": map[string]any{
						"name":     "get_weather",
						"response": map[string]any{"content": "sunny"},
						"id":       "call_1",
					},
				}}},
			},
		},
		{
			name: "tool result with unknown call id is dropped",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "tool", "tool_call_id": "nope", "content": "x"},
			},
			opt:  ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{textTurn("user", "hi")},
		},
		{
			name: "tool result without name uses call id map",
			in: []map[string]any{
				{"role": "assistant", "content": nil, "tool_calls": []any{toolCall("call_1", "f", "{}")}},
				{"role": "tool", "tool_call_id": "call_1", "content": "x"},
			},
			opt: ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{
				{"role": "model", "parts": []any{map[string]any{
					"functionCall":     map[string]any{"name": "f", "args": map[string]any{}, "id": "call_1"},
					"thoughtSignature": "skip_thought_signature_validator",
				}}},
				{"role": "function", "parts": []any{map[string]any{
					"functionResponse": map[string]any{"name": "f", "response": map[string]any{"content": "x"}, "id": "call_1"},
				}}},
			},
		},
		{
			name: "multimodal image parts",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "look"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,QUJD"}},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://ex.com/pic.JPEG?x=1"}},
			}}},
			opt: ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{{"role": "user", "parts": []any{
				map[string]any{"text": "look"},
				map[string]any{"inline_data": map[string]any{"mime_type": "image/png", "data": "QUJD"}},
				map[string]any{"file_data": map[string]any{"file_uri": "https://ex.com/pic.JPEG?x=1", "mime_type": "image/jpeg"}},
			}}},
		},
		{
			name: "bad image url",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "ftp://x/y.png"}},
			}}},
			opt: ConvertOptions{UseSystemPrompt: true},
			// Go 的 map 无插入序，pyRepr 按字典序输出（Python 按插入序，见 pycompat.pyRepr 注释）。
			wantErr: "Invalid image URL format for item: {'image_url': {'url': 'ftp://x/y.png'}, 'type': 'image_url'}",
		},
		{
			name:    "invalid role",
			in:      []map[string]any{{"role": "wizard", "content": "hi"}},
			opt:     ConvertOptions{UseSystemPrompt: true},
			wantErr: "Invalid role: wizard",
		},
		{
			name: "search prompt inserted before the last turn",
			in: []map[string]any{
				{"role": "user", "content": "q"},
				{"role": "assistant", "content": "a"},
				{"role": "user", "content": "q2"},
			},
			opt: ConvertOptions{UseSystemPrompt: true, Model: "gemini-2.5-flash-search", SearchMode: true, SearchPrompt: "SP"},
			want: []map[string]any{
				textTurn("user", "q"),
				textTurn("user", "SP"),
				textTurn("model", "a"),
				textTurn("user", "q2"),
			},
		},
		{
			name: "search prompt ignored without -search model",
			in: []map[string]any{
				{"role": "user", "content": "q"},
			},
			opt:  ConvertOptions{UseSystemPrompt: true, Model: "gemini-2.5-flash", SearchMode: true, SearchPrompt: "SP"},
			want: []map[string]any{textTurn("user", "q")},
		},
		{
			name: "assistant tool call without function name keeps text only",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": "x", "tool_calls": []any{
					map[string]any{"id": "c1", "type": "function", "function": map[string]any{"arguments": "{}"}},
				}},
			},
			opt:  ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{textTurn("user", "hi"), textTurn("model", "x")},
		},
		{
			name: "assistant list content plus tool call",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": []any{
					map[string]any{"type": "text", "text": "t1"},
					map[string]any{"type": "text", "text": ""},
				}, "tool_calls": []any{toolCall("c1", "f", "{}")}},
			},
			opt: ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{
				textTurn("user", "hi"),
				{"role": "model", "parts": []any{
					map[string]any{"text": "t1"},
					map[string]any{
						"functionCall":     map[string]any{"name": "f", "args": map[string]any{}, "id": "c1"},
						"thoughtSignature": "skip_thought_signature_validator",
					},
				}},
			},
		},
		{
			name: "unparsable arguments fall back to raw_arguments",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": nil, "tool_calls": []any{toolCall("c1", "f", "{oops")}},
			},
			opt: ConvertOptions{UseSystemPrompt: true},
			want: []map[string]any{
				textTurn("user", "hi"),
				{"role": "model", "parts": []any{map[string]any{
					"functionCall": map[string]any{
						"name": "f",
						"args": map[string]any{"raw_arguments": "{oops"},
						"id":   "c1",
					},
					"thoughtSignature": "skip_thought_signature_validator",
				}}},
			},
		},
		{
			name: "prefill fix appends user turn after assistant prefill",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": "Once upon"},
			},
			opt: ConvertOptions{
				UseSystemPrompt:   true,
				Model:             "gemini-3.6-flash",
				PrefillFixEnabled: true,
				PrefillFixPrompt:  "KEEP GOING",
				LogFn:             func(level, msg string) {},
			},
			want: []map[string]any{
				textTurn("user", "hi"),
				textTurn("model", "Once upon"),
				textTurn("user", "KEEP GOING"),
			},
			wantEcho: "Once upon",
		},
		{
			name: "prefill fix after function turn appends user turn",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": nil, "tool_calls": []any{toolCall("c1", "f", "{}")}},
				{"role": "tool", "tool_call_id": "c1", "content": "r"},
				{"role": "assistant", "content": "tail"},
			},
			opt: ConvertOptions{
				UseSystemPrompt:   true,
				Model:             "gemini-3.6-flash",
				PrefillFixEnabled: true,
				PrefillFixPrompt:  "GO",
			},
			want: []map[string]any{
				textTurn("user", "hi"),
				{"role": "model", "parts": []any{map[string]any{
					"functionCall":     map[string]any{"name": "f", "args": map[string]any{}, "id": "c1"},
					"thoughtSignature": "skip_thought_signature_validator",
				}}},
				{"role": "function", "parts": []any{map[string]any{
					"functionResponse": map[string]any{"name": "f", "response": map[string]any{"content": "r"}, "id": "c1"},
				}}},
				textTurn("model", "tail"),
				textTurn("user", "GO"),
			},
			wantEcho: "tail",
		},
		{
			name: "prefill fix model only history uses fallback instruction",
			in: []map[string]any{
				{"role": "assistant", "content": "Once upon"},
			},
			opt: ConvertOptions{
				UseSystemPrompt:   true,
				Model:             "gemini-3.6-flash",
				PrefillFixEnabled: true,
			},
			want: []map[string]any{
				textTurn("user", BuildPrefillFallbackInstruction("Once upon")),
			},
			wantEcho: "Once upon",
		},
		{
			name: "prefill fix disabled for unsupported model",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": "Once upon"},
			},
			opt: ConvertOptions{UseSystemPrompt: true, Model: "gemini-2.5-pro", PrefillFixEnabled: true},
			want: []map[string]any{
				textTurn("user", "hi"),
				textTurn("model", "Once upon"),
			},
		},
		{
			name: "prefill fix can be disabled",
			in: []map[string]any{
				{"role": "user", "content": "hi"},
				{"role": "assistant", "content": "Once upon"},
			},
			opt: ConvertOptions{UseSystemPrompt: true, Model: "gemini-3.6-flash", PrefillFixEnabled: false},
			want: []map[string]any{
				textTurn("user", "hi"),
				textTurn("model", "Once upon"),
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, system, echo, err := ConvertOpenAIMessagesWithOptions(tc.in, tc.opt)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error %q, got %#v", tc.wantErr, got)
				}
				if err.Error() != tc.wantErr {
					t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("contents mismatch\ngot:  %#v\nwant: %#v", got, tc.want)
			}
			if !reflect.DeepEqual(system, tc.wantSystem) {
				t.Fatalf("systemInstruction = %#v, want %#v", system, tc.wantSystem)
			}
			if echo != tc.wantEcho {
				t.Fatalf("prefillEcho = %q, want %q", echo, tc.wantEcho)
			}
		})
	}
}

func TestConvertOpenAIMessagesRandomString(t *testing.T) {
	in := []map[string]any{{"role": "user", "content": "hi"}}
	var logs []string
	got, _, _, err := ConvertOpenAIMessagesWithOptions(in, ConvertOptions{
		UseSystemPrompt:     true,
		RandomStringEnabled: true,
		RandomStringLength:  8,
		LogFn:               func(level, msg string) { logs = append(logs, level+" "+msg) },
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 turns, got %#v", got)
	}
	if text := got[0]["parts"].([]any)[0].(map[string]any)["text"]; text != "hi" {
		t.Fatalf("first turn = %#v, want hi", text)
	}
	for i, turn := range got[1:] {
		parts := turn["parts"].([]any)
		if len(parts) != 1 {
			t.Fatalf("turn %d parts = %#v", i+1, parts)
		}
		text, _ := parts[0].(map[string]any)["text"].(string)
		if len(text) != 8 {
			t.Fatalf("random text %q length = %d, want 8", text, len(text))
		}
		for _, r := range text {
			if !strings.ContainsRune(randomStringAlphabet, r) {
				t.Fatalf("random text %q contains %q outside alphabet", text, r)
			}
		}
	}
	if len(logs) != 1 || logs[0] != "INFO 伪装消息成功" {
		t.Fatalf("logs = %#v", logs)
	}
}

func TestConvertOpenAIMessagesRandomStringSkipped(t *testing.T) {
	base := []map[string]any{
		{"role": "user", "content": "hi"},
		{"role": "assistant", "content": nil, "tool_calls": []any{toolCall("c1", "f", "{}")}},
		{"role": "tool", "tool_call_id": "c1", "content": "r"},
	}
	got, _, _, err := ConvertOpenAIMessagesWithOptions(base, ConvertOptions{
		UseSystemPrompt:     true,
		RandomStringEnabled: true,
		RandomStringLength:  8,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("tool history must suppress fake turns, got %#v", got)
	}

	plain := []map[string]any{{"role": "user", "content": "hi"}}
	got, _, _, err = ConvertOpenAIMessagesWithOptions(plain, ConvertOptions{
		UseSystemPrompt:     true,
		RandomStringEnabled: true,
		SkipRandomString:    true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("skip_random_string must suppress fake turns, got %#v", got)
	}
}

func TestConvertOpenAIMessagesUsesConfigAndSetsEcho(t *testing.T) {
	withConfig(t, &config.Settings{RandomString: false, PrefillFix: false})
	SetCurrentPrefillEcho("stale")

	contents, system, err := ConvertOpenAIMessages([]map[string]any{
		{"role": "system", "content": "S"},
		{"role": "user", "content": "hi"},
	}, true, "gemini-2.5-flash", false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(system, map[string]any{"parts": []any{map[string]any{"text": "S"}}}) {
		t.Fatalf("systemInstruction = %#v", system)
	}
	if !reflect.DeepEqual(contents, []map[string]any{textTurn("user", "hi")}) {
		t.Fatalf("contents = %#v", contents)
	}
	if echo := CurrentPrefillEcho(); echo != "" {
		t.Fatalf("current echo = %q, want empty", echo)
	}
}

func TestConvertOpenAIMessagesValidationError(t *testing.T) {
	_, _, err := ConvertOpenAIMessages([]map[string]any{{"role": "wizard", "content": "hi"}}, true, "", false)
	if err == nil {
		t.Fatal("expected error")
	}
	ve, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("error type = %T", err)
	}
	if ve.Status != 400 || ve.Msg != "Invalid role: wizard" {
		t.Fatalf("validation error = %#v", ve)
	}
}

// Python 的 thought_signature 回退链不要求 extra_content 存在：
// 客户端把签名直接放在 tool_calls[].thought_signature 时必须透传
// （gemini_messages.py:133-139），而不是退化为 skip 占位符。
func TestConvertToolCallThoughtSignatureWithoutExtraContent(t *testing.T) {
	got := convertAssistantToolCalls(map[string]any{
		"role": "assistant",
		"tool_calls": []any{
			map[string]any{
				"id": "call_9", "type": "function",
				"function":          map[string]any{"name": "fn", "arguments": "{}"},
				"thought_signature": "DIRECT-SIG",
			},
		},
	})
	part, ok := got[0].(map[string]any)
	if !ok {
		t.Fatalf("part type %T", got[0])
	}
	if part["thoughtSignature"] != "DIRECT-SIG" {
		t.Fatalf("thoughtSignature = %v, want DIRECT-SIG", part["thoughtSignature"])
	}
	// 驼峰别名同样生效。
	got = convertAssistantToolCalls(map[string]any{
		"role": "assistant",
		"tool_calls": []any{
			map[string]any{
				"id": "call_9", "type": "function",
				"function":         map[string]any{"name": "fn", "arguments": "{}"},
				"thoughtSignature": "CAMEL-SIG",
			},
		},
	})
	if part, _ := got[0].(map[string]any); part["thoughtSignature"] != "CAMEL-SIG" {
		t.Fatalf("thoughtSignature = %v, want CAMEL-SIG", part["thoughtSignature"])
	}
}
