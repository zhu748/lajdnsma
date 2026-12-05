package orchestrator

import (
	"crypto/sha256"
	"encoding/hex"

	"lajdnsma-go/internal/core"
)

// buildRequestCacheKey hashes the full request used to generate a response.
// Stream framing is selected when the response is served, so it can share the cache.
func buildRequestCacheKey(req *core.Request, isGemini bool) string {
	var input any
	if isGemini {
		input = struct {
			Model      string
			APIVersion string
			Payload    map[string]any
		}{req.Model, req.APIVersion, req.Payload}
	} else if req.OpenAI != nil {
		chat := *req.OpenAI
		chat.Stream = false
		input = struct {
			Chat                   core.ChatCompletionRequest
			ExposeReasoningPresent bool
		}{chat, chat.ExposeReasoningProvided}
	}
	body, err := core.MarshalJSON(input)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
