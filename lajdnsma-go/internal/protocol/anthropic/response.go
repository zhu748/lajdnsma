package anthropic

import (
	"context"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/protocol/openai"
)

// FromGemini 对应 handle_claude_messages_request 的非流式路径：
// Gemini 响应 → OpenAI ChatCompletion → Anthropic Messages 响应
// （app/utils/protocol_nonstream.openai_chat_to_claude_response）。
func FromGemini(rc *core.GeminiResponse, model string) map[string]any {
	chat := openai.FromGemini(rc, model, false)
	return openai.OpenAIChatToClaudeResponse(chat)
}

// FromGeminiWithOptions 允许调用方控制 include_reasoning（thinking → thinking 块）。
func FromGeminiWithOptions(rc *core.GeminiResponse, model string, includeReasoning bool) map[string]any {
	chat := openai.FromGeminiWithOptions(context.Background(), rc, model, openai.ConvertOptions{IncludeReasoning: &includeReasoning})
	return openai.OpenAIChatToClaudeResponse(chat)
}
