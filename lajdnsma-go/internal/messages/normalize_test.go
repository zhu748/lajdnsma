package messages

import (
	"reflect"
	"testing"
)

func toolCall(id, name string, args any) map[string]any {
	call := map[string]any{
		"id":       id,
		"type":     "function",
		"function": map[string]any{"name": name, "arguments": args},
	}
	return call
}

func TestNormalizeChatMessages(t *testing.T) {
	tests := []struct {
		name    string
		in      []map[string]any
		want    []map[string]any
		wantErr string
	}{
		{
			name: "empty list",
			in:   []map[string]any{},
			want: []map[string]any{},
		},
		{
			name: "tool null content becomes empty string with resolved name",
			in: []map[string]any{
				{"role": "assistant", "content": nil, "tool_calls": []any{toolCall("c1", "get_weather", "{}")}},
				{"role": "tool", "tool_call_id": "c1", "content": nil},
			},
			want: []map[string]any{
				{"role": "assistant", "content": nil, "tool_calls": []any{toolCall("c1", "get_weather", "{}")}},
				{"role": "tool", "tool_call_id": "c1", "content": "", "name": "get_weather"},
			},
		},
		{
			name: "user null content stays null",
			in:   []map[string]any{{"role": "user", "content": nil}},
			want: []map[string]any{{"role": "user", "content": nil}},
		},
		{
			name: "assistant null content stays null",
			in:   []map[string]any{{"role": "assistant", "content": nil}},
			want: []map[string]any{{"role": "assistant", "content": nil}},
		},
		{
			name: "tool text blocks folded with newline",
			in: []map[string]any{
				{"role": "assistant", "content": "", "tool_calls": []any{toolCall("c1", "f", "{}")}},
				{"role": "tool", "tool_call_id": "c1", "content": []any{
					map[string]any{"type": "text", "text": "a"},
					map[string]any{"type": "text", "text": "b"},
				}},
			},
			want: []map[string]any{
				{"role": "assistant", "content": "", "tool_calls": []any{toolCall("c1", "f", "{}")}},
				{"role": "tool", "tool_call_id": "c1", "content": "a\nb", "name": "f"},
			},
		},
		{
			name: "user text blocks stay blocks",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "a"},
			}}},
			want: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "a"},
			}}},
		},
		{
			name: "image url block accepted",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "look"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
			}}},
			want: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "look"},
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
			}}},
		},
		{
			name: "image url rejected inside tool content",
			in: []map[string]any{
				{"role": "assistant", "content": "", "tool_calls": []any{toolCall("c1", "f", "{}")}},
				{"role": "tool", "tool_call_id": "c1", "content": []any{
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.com/a.png"}},
				}},
			},
			wantErr: "Unsupported Chat content type",
		},
		{
			name: "tool_calls without type default to function",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"id": "c1", "function": map[string]any{"name": "f", "arguments": "{}"}},
			}}},
			want: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"id": "c1", "function": map[string]any{"name": "f", "arguments": "{}"}},
			}}},
		},
		{
			name: "tool_calls null type rejected",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"id": "c1", "type": nil, "function": map[string]any{"name": "f", "arguments": "{}"}},
			}}},
			wantErr: "Only function tool calls are supported",
		},
		{
			name: "tool_calls other type rejected",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"id": "c1", "type": "custom", "function": map[string]any{"name": "f", "arguments": "{}"}},
			}}},
			wantErr: "Only function tool calls are supported",
		},
		{
			name: "arguments string is validated and kept verbatim",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", `{"a": 1}`),
			}}},
			want: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", `{"a": 1}`),
			}}},
		},
		{
			name: "arguments object is serialized",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", map[string]any{"city": "Paris"}),
			}}},
			want: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", `{"city":"Paris"}`),
			}}},
		},
		{
			name: "arguments default to empty object",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": "f"}},
			}}},
			want: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", "{}"),
			}}},
		},
		{
			name: "arguments invalid json",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", "{oops"),
			}}},
			wantErr: "Function arguments must be valid JSON",
		},
		{
			name: "arguments array rejected",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", "[1,2]"),
			}}},
			wantErr: "Function arguments must be an object",
		},
		{
			name: "arguments number rejected",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				toolCall("c1", "f", 5),
			}}},
			wantErr: "Function arguments must be an object",
		},
		{
			name: "missing tool call id",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"type": "function", "function": map[string]any{"name": "f", "arguments": "{}"}},
			}}},
			wantErr: "Tool call ID must be a non-empty string",
		},
		{
			name: "missing function name",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"id": "c1", "type": "function", "function": map[string]any{"arguments": "{}"}},
			}}},
			wantErr: "Function name must be a non-empty string",
		},
		{
			name: "duplicate tool call ids",
			in: []map[string]any{
				{"role": "assistant", "content": "hi", "tool_calls": []any{toolCall("c1", "f", "{}")}},
				{"role": "assistant", "content": "ho", "tool_calls": []any{toolCall("c1", "g", "{}")}},
			},
			wantErr: "Tool call IDs must be unique within the conversation",
		},
		{
			name: "tool result without preceding call",
			in: []map[string]any{
				{"role": "tool", "tool_call_id": "nope", "content": "x"},
			},
			wantErr: "Tool result must reference a preceding function call; send the complete history",
		},
		{
			name: "tool result without call id",
			in: []map[string]any{
				{"role": "tool", "content": "x"},
			},
			wantErr: "Tool result call ID must be a non-empty string",
		},
		{
			name:    "unsupported role",
			in:      []map[string]any{{"role": "wizard", "content": "hi"}},
			wantErr: "Unsupported Chat message role",
		},
		{
			name:    "missing role",
			in:      []map[string]any{{"content": "hi"}},
			wantErr: "Unsupported Chat message role",
		},
		{
			name:    "content must be array when not string",
			in:      []map[string]any{{"role": "user", "content": 5}},
			wantErr: "Message content must be an array",
		},
		{
			name: "content block must be object",
			in: []map[string]any{{"role": "user", "content": []any{
				"x",
			}}},
			wantErr: "Content block must be an object",
		},
		{
			name: "text must be string",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": 5},
			}}},
			wantErr: "Content text must be a string",
		},
		{
			name: "unknown content type",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "audio"},
			}}},
			wantErr: "Unsupported Chat content type",
		},
		{
			name: "image url must be non-empty",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "image_url", "image_url": map[string]any{"url": "  "}},
			}}},
			wantErr: "Image URL must be a non-empty string",
		},
		{
			name: "image_url must be object",
			in: []map[string]any{{"role": "user", "content": []any{
				map[string]any{"type": "image_url", "image_url": "https://example.com/a.png"},
			}}},
			wantErr: "image_url must be an object",
		},
		{
			name:    "tool_calls must be array",
			in:      []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": map[string]any{"a": 1}}},
			wantErr: "tool_calls must be an array",
		},
		{
			name:    "tool_calls only in assistant messages",
			in:      []map[string]any{{"role": "user", "content": "hi", "tool_calls": []any{toolCall("c1", "f", "{}")}}},
			wantErr: "tool_calls must be in assistant messages",
		},
		{
			name: "empty tool_calls allowed on user",
			in:   []map[string]any{{"role": "user", "content": "hi", "tool_calls": []any{}}},
			want: []map[string]any{{"role": "user", "content": "hi", "tool_calls": []any{}}},
		},
		{
			name:    "tool call must be object",
			in:      []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{"x"}}},
			wantErr: "Tool call must be an object",
		},
		{
			name: "tool function must be object",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{"id": "c1", "type": "function", "function": "x"},
			}}},
			wantErr: "Tool function must be an object",
		},
		{
			name: "extra_content thought_signature must be string",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{
					"id": "c1", "type": "function",
					"function":      map[string]any{"name": "f", "arguments": "{}"},
					"extra_content": map[string]any{"google": map[string]any{"thought_signature": 5}},
				},
			}}},
			wantErr: "thought_signature must be a string",
		},
		{
			name: "extra_content google must be object",
			in: []map[string]any{{"role": "assistant", "content": "hi", "tool_calls": []any{
				map[string]any{
					"id": "c1", "type": "function",
					"function":      map[string]any{"name": "f", "arguments": "{}"},
					"extra_content": map[string]any{"google": "x"},
				},
			}}},
			wantErr: "extra_content.google must be an object",
		},
		{
			name: "developer role accepted",
			in:   []map[string]any{{"role": "developer", "content": "hi"}},
			want: []map[string]any{{"role": "developer", "content": "hi"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeChatMessagesCopy(tc.in)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error %q, got result %#v", tc.wantErr, got)
				}
				if err.Error() != tc.wantErr {
					t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
				}
				var ve *ValidationError
				if !asValidationError(err, &ve) {
					t.Fatalf("error type = %T, want *ValidationError", err)
				}
				if ve.Status != 400 {
					t.Fatalf("status = %d, want 400", ve.Status)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("result mismatch\ngot:  %#v\nwant: %#v", got, tc.want)
			}
		})
	}
}

func asValidationError(err error, target **ValidationError) bool {
	ve, ok := err.(*ValidationError)
	if !ok {
		return false
	}
	*target = ve
	return true
}

func TestNormalizeChatMessagesWritesBack(t *testing.T) {
	messages := []map[string]any{
		{"role": "assistant", "content": nil, "tool_calls": []any{toolCall("c1", "f", "{}")}},
		{"role": "tool", "tool_call_id": "c1", "content": nil},
	}
	if err := NormalizeChatMessages(messages); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if messages[1]["content"] != "" || messages[1]["name"] != "f" {
		t.Fatalf("write-back failed: %#v", messages[1])
	}
	if messages[0]["content"] != nil {
		t.Fatalf("assistant null content must stay nil, got %#v", messages[0]["content"])
	}
}

func TestNormalizeChatMessagesLeavesInputOnError(t *testing.T) {
	messages := []map[string]any{{"role": "user", "content": 5}}
	if err := NormalizeChatMessages(messages); err == nil {
		t.Fatal("expected error")
	}
	if messages[0]["content"] != 5 {
		t.Fatalf("input mutated on error: %#v", messages[0])
	}
}
