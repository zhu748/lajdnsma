package stealth

import (
	"os"
	"strings"
	"testing"
)

func unsetEnv(t *testing.T, key string) {
	t.Helper()
	previous, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, previous)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func TestClientID(t *testing.T) {
	tests := []struct {
		name string
		env  string
		set  bool
		want string
	}{
		{name: "default", want: "google-genai-sdk/1.52.0 gl-python/3.12"},
		{name: "empty falls back", env: "", set: true, want: "google-genai-sdk/1.52.0 gl-python/3.12"},
		{name: "override", env: "my-client/1.0", set: true, want: "my-client/1.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetEnv(t, "GOOGLE_CLIENT_ID")
			if tt.set {
				t.Setenv("GOOGLE_CLIENT_ID", tt.env)
			}
			if got := ClientID(); got != tt.want {
				t.Fatalf("ClientID() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGeminiHeaders(t *testing.T) {
	tests := []struct {
		name       string
		streaming  bool
		wantAccept string
	}{
		{name: "streaming", streaming: true, wantAccept: "text/event-stream"},
		{name: "non streaming", streaming: false, wantAccept: "application/json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			unsetEnv(t, "GOOGLE_CLIENT_ID")
			headers := GeminiHeaders(tt.streaming)
			if len(headers) != 5 {
				t.Fatalf("GeminiHeaders(%v) 返回 %d 个头: %#v", tt.streaming, len(headers), headers)
			}
			checks := map[string]string{
				"User-Agent":        ClientID(),
				"x-goog-api-client": ClientID(),
				"Accept":            tt.wantAccept,
				"Accept-Encoding":   "gzip, deflate",
				"Content-Type":      "application/json",
			}
			for key, want := range checks {
				if got := headers[key]; got != want {
					t.Errorf("%s = %q, want %q", key, got, want)
				}
			}
			// 模拟真实 SDK：User-Agent 与 x-goog-api-client 必须完全一致。
			if headers["User-Agent"] != headers["x-goog-api-client"] {
				t.Errorf("User-Agent 与 x-goog-api-client 不一致: %q vs %q", headers["User-Agent"], headers["x-goog-api-client"])
			}
		})
	}
}

func TestGeminiHeadersHonorsClientIDOverride(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", "custom-client/9.9")
	headers := GeminiHeaders(true)
	if headers["User-Agent"] != "custom-client/9.9" || headers["x-goog-api-client"] != "custom-client/9.9" {
		t.Fatalf("GOOGLE_CLIENT_ID 未生效: %#v", headers)
	}
}

func TestKeyProbeHeaders(t *testing.T) {
	unsetEnv(t, "GOOGLE_CLIENT_ID")
	headers := KeyProbeHeaders()
	if _, ok := headers["Content-Type"]; ok {
		t.Fatalf("KeyProbeHeaders 不应带 Content-Type: %#v", headers)
	}
	if len(headers) != 4 {
		t.Fatalf("KeyProbeHeaders 返回 %d 个头: %#v", len(headers), headers)
	}
	want := map[string]string{
		"User-Agent":        ClientID(),
		"x-goog-api-client": ClientID(),
		"Accept":            "application/json",
		"Accept-Encoding":   "gzip, deflate",
	}
	for key, value := range want {
		if got := headers[key]; got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
}

func TestHeaderAliases(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		got := OpenAICompatHeaders(streaming)
		want := GeminiHeaders(streaming)
		if len(got) != len(want) {
			t.Fatalf("OpenAICompatHeaders(%v) 头数量 = %d, want %d", streaming, len(got), len(want))
		}
		for key, value := range want {
			if got[key] != value {
				t.Errorf("OpenAICompatHeaders(%v)[%q] = %q, want %q", streaming, key, got[key], value)
			}
		}
	}
	got := EmbeddingHeaders()
	want := GeminiHeaders(false)
	for key, value := range want {
		if got[key] != value {
			t.Errorf("EmbeddingHeaders()[%q] = %q, want %q", key, got[key], value)
		}
	}
}

func TestIDGenerators(t *testing.T) {
	tests := []struct {
		name    string
		gen     func() string
		prefix  string
		length  int
		charset string
	}{
		{name: "openai chunk", gen: GenOpenAIChunkID, prefix: "chatcmpl-", length: len("chatcmpl-") + 29, charset: oaChars},
		{name: "openai tool call", gen: func() string { return GenOpenAIToolCallID("get_weather") }, prefix: "call_", length: len("call_") + 24, charset: lowerDigits},
		{name: "openai response", gen: GenOpenAIResponseID, prefix: "resp_", length: len("resp_") + 30, charset: oaChars},
		{name: "openai message", gen: GenOpenAIMessageID, prefix: "msg_", length: len("msg_") + 28, charset: oaChars},
		{name: "anthropic message", gen: GenAnthropicMessageID, prefix: "msg_01", length: len("msg_01") + 24, charset: oaChars},
		{name: "anthropic tool use", gen: GenAnthropicToolUseID, prefix: "toolu_01", length: len("toolu_01") + 24, charset: oaChars},
		{name: "responses function call", gen: GenResponsesFunctionCallID, prefix: "fc_", length: len("fc_") + 24, charset: oaChars},
		{name: "responses reasoning", gen: GenResponsesReasoningID, prefix: "rs_", length: len("rs_") + 30, charset: oaChars},
		{name: "gemini response", gen: GenGeminiResponseID, prefix: "", length: 24, charset: oaChars},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seen := make(map[string]struct{}, 200)
			for i := 0; i < 200; i++ {
				id := tt.gen()
				if !strings.HasPrefix(id, tt.prefix) {
					t.Fatalf("id %q 缺少前缀 %q", id, tt.prefix)
				}
				if len(id) != tt.length {
					t.Fatalf("id %q 长度 = %d, want %d", id, len(id), tt.length)
				}
				for _, c := range id[len(tt.prefix):] {
					if !strings.ContainsRune(tt.charset, c) {
						t.Fatalf("id %q 含字符集外字符 %q", id, c)
					}
				}
				if _, dup := seen[id]; dup {
					t.Fatalf("200 次生成出现重复 id %q", id)
				}
				seen[id] = struct{}{}
			}
		})
	}
}

func TestOpenAIToolCallIDIgnoresName(t *testing.T) {
	a := GenOpenAIToolCallID("")
	b := GenOpenAIToolCallID("some_tool_name")
	if !strings.HasPrefix(a, "call_") || !strings.HasPrefix(b, "call_") {
		t.Fatalf("工具调用 ID 前缀错误: %q, %q", a, b)
	}
	if len(a) != len(b) {
		t.Fatalf("工具调用 ID 长度受 name 影响: %d vs %d", len(a), len(b))
	}
	if a == b {
		t.Fatal("两次生成得到相同 ID")
	}
}

// maxBackoff 复算 full_jitter_backoff 的上界：min(base*2^attempt, cap)。
func maxBackoff(attempt int, base, limit float64) float64 {
	if attempt < 0 {
		attempt = 0
	}
	bound := base
	for i := 0; i < attempt; i++ {
		bound *= 2
		if bound > limit {
			return limit
		}
	}
	if bound > limit {
		return limit
	}
	if bound <= 0 {
		return 0
	}
	return bound
}

func TestFullJitterBackoffWithinBounds(t *testing.T) {
	tests := []struct {
		name    string
		attempt int
		base    float64
		cap     float64
		wantMax float64
	}{
		{name: "attempt 0 uses base", attempt: 0, base: 1, cap: 30, wantMax: 1},
		{name: "attempt 1 doubles", attempt: 1, base: 1, cap: 30, wantMax: 2},
		{name: "attempt 3", attempt: 3, base: 1, cap: 30, wantMax: 8},
		{name: "attempt 5 hits cap", attempt: 5, base: 1, cap: 30, wantMax: 30},
		{name: "attempt 10 stays at cap", attempt: 10, base: 1, cap: 30, wantMax: 30},
		{name: "negative attempt clamps to 0", attempt: -5, base: 2, cap: 30, wantMax: 2},
		{name: "zero base", attempt: 4, base: 0, cap: 30, wantMax: 0},
		{name: "negative base", attempt: 4, base: -1, cap: 30, wantMax: 0},
		{name: "zero cap", attempt: 2, base: 1, cap: 0, wantMax: 0},
		{name: "cap below base", attempt: 0, base: 10, cap: 3, wantMax: 3},
		{name: "huge attempt overflow", attempt: 2000, base: 1, cap: 30, wantMax: 30},
		{name: "fractional base", attempt: 2, base: 0.5, cap: 100, wantMax: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := maxBackoff(tt.attempt, tt.base, tt.cap); got != tt.wantMax {
				t.Fatalf("测试自身的上界计算错误: %v, want %v", got, tt.wantMax)
			}
			for i := 0; i < 200; i++ {
				got := FullJitterBackoff(tt.attempt, tt.base, tt.cap)
				if got < 0 {
					t.Fatalf("FullJitterBackoff(%d, %v, %v) = %v < 0", tt.attempt, tt.base, tt.cap, got)
				}
				if tt.wantMax == 0 {
					if got != 0 {
						t.Fatalf("上界为 0 时应返回 0，实际 %v", got)
					}
					continue
				}
				if got >= tt.wantMax {
					t.Fatalf("FullJitterBackoff(%d, %v, %v) = %v，应小于上界 %v", tt.attempt, tt.base, tt.cap, got, tt.wantMax)
				}
			}
		})
	}
}

// TestFullJitterBackoffUpperBoundGrows 用足够多的样本确认上界随 attempt 递增；
// 每次采样的失败概率约为 2^-64，实践中不会抖动。
func TestFullJitterBackoffUpperBoundGrows(t *testing.T) {
	const base, limit = 1.0, 64.0
	previousMax := 0.0
	for attempt := 0; attempt <= 5; attempt++ {
		bound := maxBackoff(attempt, base, limit)
		observed := 0.0
		for i := 0; i < 64; i++ {
			if v := FullJitterBackoff(attempt, base, limit); v > observed {
				observed = v
			}
		}
		if observed <= bound/2 {
			t.Fatalf("attempt %d 的 64 次采样最大值 %v 未超过上界一半 %v，分布异常", attempt, observed, bound/2)
		}
		if observed <= previousMax {
			t.Fatalf("attempt %d 的采样最大值 %v 未超过 attempt %d 的 %v", attempt, observed, attempt-1, previousMax)
		}
		previousMax = observed
	}
}
