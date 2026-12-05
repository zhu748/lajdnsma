package anthropic

import (
	"context"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/protocol/openai"
)

// FromGeminiWithOptions 允许调用方控制 include_reasoning（thinking → thinking 块）。
func FromGeminiWithOptions(rc *core.GeminiResponse, model string, includeReasoning bool) map[string]any {
	chat := openai.FromGeminiWithOptions(context.Background(), rc, model, openai.ConvertOptions{IncludeReasoning: &includeReasoning})
	return openai.OpenAIChatToClaudeResponse(chat)
}
