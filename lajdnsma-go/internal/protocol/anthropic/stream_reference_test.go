package anthropic

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

type sseFrame struct {
	Event string
	Data  map[string]any
}

// TestStreamEncoderMatchesPythonReference 对照 app/utils/anthropic_stream.py：
// 同一串 OpenAI 分块必须产出同样的事件序列（JSON 语义比较，忽略键顺序）。
func TestStreamEncoderMatchesPythonReference(t *testing.T) {
	chunks := []string{
		`{"id":"chatcmpl-x","object":"chat.completion.chunk","created":1700000000,"model":"m","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"思考"},"finish_reason":null}]}`,
		`{"id":"chatcmpl-x","object":"chat.completion.chunk","created":1700000000,"model":"m","choices":[{"index":0,"delta":{"content":"你好"},"finish_reason":null}]}`,
		`{"id":"chatcmpl-x","object":"chat.completion.chunk","created":1700000000,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]},"finish_reason":null}]}`,
		`{"id":"chatcmpl-x","object":"chat.completion.chunk","created":1700000000,"model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"北京\"}"}}]},"finish_reason":null}]}`,
		`{"id":"chatcmpl-x","object":"chat.completion.chunk","created":1700000000,"model":"m","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":7,"total_tokens":12}}`,
	}

	encoder := NewStreamEncoder("claude-3-5-sonnet-20241022")
	var sb strings.Builder
	sb.WriteString(encoder.Start())
	for _, raw := range chunks {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			t.Fatalf("unmarshal chunk: %v", err)
		}
		sb.WriteString(encoder.Push(parsed))
	}
	// 上游迭代结束：Python 在 finish_reason 之后即收尾，Go 由 End() 补齐终止事件。
	sb.WriteString(encoder.End())

	wantRaw, err := os.ReadFile("testdata/claude_stream_want.txt")
	if err != nil {
		t.Fatalf("read want: %v", err)
	}

	gotFrames := parseSSEFrames(t, sb.String())
	wantFrames := parseSSEFrames(t, string(wantRaw))
	if len(gotFrames) != len(wantFrames) {
		t.Fatalf("frame count = %d, want %d\ngot=%v", len(gotFrames), len(wantFrames), gotFrames)
	}
	for i := range wantFrames {
		if gotFrames[i].Event != wantFrames[i].Event {
			t.Fatalf("frame %d event = %q, want %q", i, gotFrames[i].Event, wantFrames[i].Event)
		}
		if !reflect.DeepEqual(gotFrames[i].Data, wantFrames[i].Data) {
			gotJSON, _ := json.MarshalIndent(gotFrames[i].Data, "", "  ")
			wantJSON, _ := json.MarshalIndent(wantFrames[i].Data, "", "  ")
			t.Fatalf("frame %d (%s) mismatch\n--- got ---\n%s\n--- want ---\n%s", i, gotFrames[i].Event, gotJSON, wantJSON)
		}
	}
}

// parseSSEFrames 解析 "event: x\ndata: {...}\n\n" 序列，并把随机字段归一化。
func parseSSEFrames(t *testing.T, text string) []sseFrame {
	t.Helper()
	var frames []sseFrame
	var event string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "event:"):
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			raw := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			var data map[string]any
			if err := json.Unmarshal([]byte(raw), &data); err != nil {
				t.Fatalf("unmarshal frame data %q: %v", raw, err)
			}
			normalizeFrame(data)
			frames = append(frames, sseFrame{Event: event, Data: data})
			event = ""
		}
	}
	return frames
}

// normalizeFrame 把随机的消息 ID 与 ping 时间戳替换成占位符。
func normalizeFrame(data map[string]any) {
	if msg, ok := data["message"].(map[string]any); ok {
		if id, _ := msg["id"].(string); strings.HasPrefix(id, "msg_01") {
			msg["id"] = "MSG_ID"
		}
	}
	if _, ok := data["timestamp"]; ok {
		data["timestamp"] = "TS"
	}
}
