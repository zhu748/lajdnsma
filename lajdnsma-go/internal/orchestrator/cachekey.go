package orchestrator

import (
	"lajdnsma-go/internal/cache"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

// defaultLastNMessages 对应 generate_cache_key 的默认 last_n_messages=65536。
const defaultLastNMessages = 65536

// buildRequestCacheKey 对应 request_helpers.build_request_cache_key：
// Gemini 格式用 CACHE_EXPIRY_TIME 作为 last_n_messages，OpenAI 格式用 MAX_CACHE_ENTRIES（与 Python 一致）。
func buildRequestCacheKey(req *core.Request, isGemini bool) string {
	settings := config.Get()
	if isGemini {
		return generateCacheKey(req, settings.CacheExpiryTime, true)
	}
	return generateCacheKey(req, settings.MaxCacheEntries, false)
}

// generateCacheKey 对应 utils/cache.py generate_cache_key：
// 依次哈希 protocol / model / 生成参数 / tools / （系统指令）/ 消息列表。
func generateCacheKey(req *core.Request, lastNMessages int, isGemini bool) string {
	hasher := cache.NewHasher()
	protocol := "openai"
	if isGemini {
		protocol = "gemini"
	}
	hasher.HashField("protocol", protocol)
	hasher.HashField("model", req.Model)
	hashGenerationParams(hasher, req, isGemini)
	if isGemini {
		hasher.HashField("tools", core.GetSlice(req.Payload, "tools"))
	} else if req.OpenAI != nil {
		hasher.HashField("tools", anySlice(req.OpenAI.Tools))
	} else {
		hasher.HashField("tools", nil)
	}
	if lastNMessages <= 0 {
		return hasher.SumHex()
	}
	messages := cacheMessages(req, isGemini)
	start := len(messages) - lastNMessages
	if start < 0 {
		start = 0
	}
	if !isGemini {
		for _, message := range messages[:start] {
			entry, ok := message.(map[string]any)
			if !ok {
				continue
			}
			role := core.GetString(entry, "role")
			if role == "system" || role == "developer" {
				hasher.HashField("instruction", entry)
			}
		}
	}
	for _, message := range messages[start:] {
		hasher.HashField("message", message)
	}
	return hasher.SumHex()
}

// cacheMessages 返回参与哈希的消息列表（Gemini 用 payload.contents，OpenAI 用 messages）。
func cacheMessages(req *core.Request, isGemini bool) []any {
	if isGemini {
		return core.GetSlice(req.Payload, "contents")
	}
	if req.OpenAI == nil {
		return nil
	}
	messages := make([]any, 0, len(req.OpenAI.Messages))
	for _, message := range req.OpenAI.Messages {
		messages = append(messages, message)
	}
	return messages
}

// hashGenerationParams 对应 _hash_generation_params。
func hashGenerationParams(hasher *cache.Hasher, req *core.Request, isGemini bool) {
	if isGemini {
		payload := req.Payload
		for _, name := range []string{"generationConfig", "safetySettings", "tool_config"} {
			value, ok := payload[name]
			if !ok && name == "tool_config" {
				value, ok = payload["toolConfig"]
			}
			if ok && value != nil {
				hasher.HashField(name, value)
			}
		}
		if value, ok := payload["system_instruction"]; ok {
			hasher.HashField("system_instruction", value)
		} else if value, ok := payload["systemInstruction"]; ok {
			hasher.HashField("system_instruction", value)
		} else {
			hasher.HashField("system_instruction", nil)
		}
		hasher.HashField("api_version", req.APIVersion)
		return
	}
	request := req.OpenAI
	if request == nil {
		return
	}
	type param struct {
		name    string
		value   any
		present bool
	}
	params := []param{
		{"temperature", nil, request.Temperature != nil},
		{"top_p", nil, request.TopP != nil},
		{"top_k", nil, request.TopK != nil},
		{"n", nil, request.N != nil},
		{"max_tokens", nil, request.MaxTokens != nil},
		{"presence_penalty", nil, request.PresencePenalty != nil},
		{"frequency_penalty", nil, request.FrequencyPenalty != nil},
		{"seed", nil, request.Seed != nil},
		{"logprobs", nil, request.Logprobs},
		{"response_logprobs", nil, request.ResponseLogprobs},
		{"stop", request.Stop, request.Stop != nil},
		{"tool_choice", request.ToolChoice, request.ToolChoice != nil},
		{"parallel_tool_calls", nil, request.ParallelToolCalls != nil},
		{"thinking_budget", nil, request.ThinkingBudget != nil},
		{"enable_thinking", nil, request.EnableThinking != nil},
		{"reasoning_effort", nil, request.ReasoningEffort != ""},
		{"expose_reasoning", nil, request.ExposeReasoningProvided},
		{"source_protocol", nil, request.SourceProtocol != ""},
		{"response_format", request.ResponseFormat, request.ResponseFormat != nil},
	}
	if request.Temperature != nil {
		params[0].value = *request.Temperature
	}
	if request.TopP != nil {
		params[1].value = *request.TopP
	}
	if request.TopK != nil {
		params[2].value = *request.TopK
	}
	if request.N != nil {
		params[3].value = *request.N
	}
	if request.MaxTokens != nil {
		params[4].value = *request.MaxTokens
	}
	if request.PresencePenalty != nil {
		params[5].value = *request.PresencePenalty
	}
	if request.FrequencyPenalty != nil {
		params[6].value = *request.FrequencyPenalty
	}
	if request.Seed != nil {
		params[7].value = *request.Seed
	}
	if request.Logprobs {
		params[8].value = true
	}
	if request.ResponseLogprobs {
		params[9].value = true
	}
	if request.ParallelToolCalls != nil {
		params[12].value = *request.ParallelToolCalls
	}
	if request.ThinkingBudget != nil {
		params[13].value = *request.ThinkingBudget
	}
	if request.EnableThinking != nil {
		params[14].value = *request.EnableThinking
	}
	if request.ReasoningEffort != "" {
		params[15].value = request.ReasoningEffort
	}
	if request.ExposeReasoningProvided {
		params[16].value = request.ExposeReasoning
	}
	if request.SourceProtocol != "" {
		params[17].value = request.SourceProtocol
	}
	for _, item := range params {
		if item.present {
			hasher.HashField(item.name, item.value)
		}
	}
}
