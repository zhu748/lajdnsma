package orchestrator

import (
	"context"
	"strings"
	"testing"

	"lajdnsma-go/internal/protocol/anthropic"
	"lajdnsma-go/internal/protocol/responses"
)

// TestPrologueEmitsOpeningEvents 对应 responses_stream.py:63-64 与
// anthropic_stream.py 的开场事件：必须在读到任何上游分片之前就写出。
func TestPrologueEmitsOpeningEvents(t *testing.T) {
	resp := &streamEncoder{responses: responses.NewStreamEncoderContext(context.Background(), "gemini-2.5-flash")}
	prologue := resp.prologue()
	if !strings.Contains(prologue, "event: response.created") {
		t.Errorf("Responses 开场缺少 response.created: %q", prologue)
	}
	if !strings.Contains(prologue, "event: response.in_progress") {
		t.Errorf("Responses 开场缺少 response.in_progress: %q", prologue)
	}
	// 幂等：Encode 内部再次调用 Start() 不应重复写出开场事件。
	if again := resp.prologue(); again != "" {
		t.Errorf("prologue 重复调用应返回空串, got %q", again)
	}
	if first := resp.responses.Start(); first != "" {
		t.Errorf("Start() 应已幂等, got %q", first)
	}

	claude := &streamEncoder{anthropic: anthropic.NewStreamEncoder("gemini-2.5-flash")}
	if got := claude.prologue(); !strings.Contains(got, "event: message_start") {
		t.Errorf("Claude 开场缺少 message_start: %q", got)
	}

	if got := (&streamEncoder{}).prologue(); got != "" {
		t.Errorf("空编码器的开场应为空, got %q", got)
	}
}
