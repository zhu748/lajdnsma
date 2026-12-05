package orchestrator

import (
	"crypto/sha256"
	"encoding/hex"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

// buildRequestCacheKey hashes the full request used to generate a response.
// Stream framing is selected when the response is served, so it can share the cache.
func buildRequestCacheKey(req *core.Request, isGemini bool, generation config.GenerationSettings) string {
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
	s := generation.Settings
	body, err := core.MarshalJSON(struct {
		Request                any
		Search                 config.SearchConfig
		EnableThinking         bool
		MaxThinking            bool
		MaxThinkingModelLevels map[string]any `json:",omitempty"`
		PrefillFix             bool
		PrefillFixPrompt       string
		PrefillFixStripEcho    bool
		PrefillFixModels       []string `json:",omitempty"`
		PrefillFixExclude      []string `json:",omitempty"`
		RandomString           bool
		RandomStringLength     int
		SafetyMode             string
	}{
		Request: input, Search: s.Search,
		EnableThinking: s.EnableThinking, MaxThinking: s.MaxThinking,
		MaxThinkingModelLevels: s.MaxThinkingModelLevels,
		PrefillFix:             s.PrefillFix, PrefillFixPrompt: s.PrefillFixPrompt, PrefillFixStripEcho: s.PrefillFixStripEcho,
		PrefillFixModels: s.PrefillFixModels, PrefillFixExclude: s.PrefillFixExcludeModels,
		RandomString: s.RandomString, RandomStringLength: s.RandomStringLength,
		SafetyMode: generation.SafetyMode,
	})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}
