package gemini

import (
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/messages"
)

func applyNativePrefill(payload map[string]any, model, prompt string, logFn func(string, string)) string {
	raw := core.GetSlice(payload, "contents")
	if len(raw) == 0 {
		return ""
	}
	turns := make([]map[string]any, len(raw))
	for i, item := range raw {
		turns[i] = core.AsMap(item)
		if turns[i] == nil {
			return ""
		}
	}
	fixed, echo := messages.ApplyPrefillFix(turns, model, prompt, logFn)
	if echo != "" {
		result := make([]any, len(fixed))
		for i, turn := range fixed {
			result[i] = turn
		}
		payload["contents"] = result
	}
	return echo
}

type prefillEchoFilter interface {
	FilterGeminiChunk(map[string]any)
	FilterCompleteResponse(map[string]any)
	FinalizeGemini() []messages.PrefillTail
}
