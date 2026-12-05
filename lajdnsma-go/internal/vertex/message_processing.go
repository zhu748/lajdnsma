// 对应 app/vertex/message_processing.py：纯转换层，OpenAI 消息 → Gemini prompt，
// Gemini 响应 → OpenAI 格式。加密 / 混淆逻辑位于 obfuscation.go。

package vertex

import (
	"encoding/base64"
	"regexp"
	"strings"
	"time"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/messages"
	openai "lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/stealth"
)

// supportedRoles 对应 message_processing.SUPPORTED_ROLES（Gemini API 支持的角色）。
var supportedRoles = []string{"user", "model"}

// dataURLPattern 对应 re.compile(r"data:([^;]+);base64,(.+)", re.DOTALL) 的 fullmatch。
var dataURLPattern = regexp.MustCompile(`(?s)^data:([^;]+);base64,(.+)$`)

// promptResult 对应 create_gemini_prompt 的返回类型 Union[Content, List[Content]]。
type promptResult struct {
	// Single 为 true 时表示单个 Content（Python 返回 gemini_messages[0]）。
	Single bool
	Items  []map[string]any
}

// Value 返回可直接放入 REST 请求体的形态（对象或数组）。
func (p promptResult) Value() any {
	if p.Single && len(p.Items) > 0 {
		return p.Items[0]
	}
	return p.Items
}

// Len 返回内容条数。
func (p promptResult) Len() int { return len(p.Items) }

// createGeminiPrompt 对应 create_gemini_prompt：
// 转换文本、图片与工具历史，保留 call id 与签名。
func createGeminiPrompt(chatMessages []map[string]any) (promptResult, error) {
	callNames := map[string]string{}
	geminiMessages := make([]map[string]any, 0, len(chatMessages))
	for _, message := range chatMessages {
		calls := core.GetSlice(message, "tool_calls")
		role := ""
		var parts []any
		if core.GetString(message, "role") == "tool" {
			part, err := functionResponsePart(message, callNames)
			if err != nil {
				return promptResult{}, err
			}
			parts = []any{part}
			role = "user"
		} else {
			role = "user"
			if core.GetString(message, "role") == "assistant" {
				role = "model"
			}
			switch core.GetString(message, "role") {
			case "system", "developer", "user", "assistant":
			default:
				return promptResult{}, nativeError("Unsupported message role: %s", core.GetString(message, "role"))
			}
			content := message["content"]
			if text, ok := content.(string); ok && text != "" {
				parts = append(parts, map[string]any{"text": text})
			} else if list, ok := content.([]any); ok {
				for _, rawItem := range list {
					item := core.AsMap(rawItem)
					if item == nil {
						item = map[string]any{}
					}
					switch core.GetString(item, "type") {
					case "text":
						parts = append(parts, map[string]any{"text": item["text"]})
					case "image_url":
						image := core.GetMap(item, "image_url")
						url := core.GetString(image, "url")
						match := dataURLPattern.FindStringSubmatch(url)
						if match == nil {
							return promptResult{}, nativeError("Native Vertex images require a base64 data URL")
						}
						data, err := base64.StdEncoding.DecodeString(match[2])
						if err != nil {
							return promptResult{}, nativeError("Invalid base64 image")
						}
						parts = append(parts, map[string]any{
							"inlineData": map[string]any{
								"mimeType": match[1],
								"data":     base64.StdEncoding.EncodeToString(data),
							},
						})
					default:
						return promptResult{}, nativeError("Unsupported message content type")
					}
				}
			}
			if len(calls) > 0 {
				callObjects := make([]map[string]any, 0, len(calls))
				for _, rawCall := range calls {
					call := core.AsMap(rawCall)
					if call == nil {
						call = map[string]any{}
					}
					callObjects = append(callObjects, call)
				}
				callParts, err := functionCallParts(callObjects)
				if err != nil {
					return promptResult{}, err
				}
				for _, callPart := range callParts {
					parts = append(parts, callPart)
				}
				for _, call := range callObjects {
					if id := core.GetString(call, "id"); id != "" {
						callNames[id] = core.GetString(core.GetMap(call, "function"), "name")
					}
				}
			}
		}
		if len(parts) == 0 {
			continue
		}
		// 相邻的 model 调用与并行结果必须留在同一轮次。
		if n := len(geminiMessages); n > 0 && core.GetString(geminiMessages[n-1], "role") == role {
			existing := core.GetSlice(geminiMessages[n-1], "parts")
			existing = append(existing, parts...)
			geminiMessages[n-1]["parts"] = existing
		} else {
			geminiMessages = append(geminiMessages, map[string]any{"role": role, "parts": parts})
		}
	}
	return promptResult{Single: len(geminiMessages) == 1, Items: geminiMessages}, nil
}

// pyStr 对应 Python 的 str(value)（文本字段几乎总是字符串）。
func pyStr(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case bool:
		return pyBool(typed)
	case float64:
		return pyFloat(typed)
	case int:
		return pyFloat(float64(typed))
	case int64:
		return pyFloat(float64(typed))
	}
	return marshalJSON(value)
}

// parseGeminiResponseForReasoningAndContent 对应
// parse_gemini_response_for_reasoning_and_content：将候选中的思考段（thought=true）与正文分离。
func parseGeminiResponseForReasoningAndContent(candidate map[string]any) (string, string) {
	reasoningTextParts := make([]string, 0, 2)
	normalTextParts := make([]string, 0, 2)

	candidatePartText := ""
	if text, ok := candidate["text"]; ok && text != nil {
		candidatePartText = pyStr(text)
	}
	isCandidateItselfThought := false
	if thought, ok := candidate["thought"].(bool); ok && thought {
		isCandidateItselfThought = true
	}
	content := core.AsMap(candidate["content"])

	if content != nil {
		if parts := core.GetSlice(content, "parts"); len(parts) > 0 {
			for _, rawPart := range parts {
				part := core.AsMap(rawPart)
				partText := ""
				if part != nil {
					if text, ok := part["text"]; ok && text != nil {
						partText = pyStr(text)
					}
				}
				thought := false
				if part != nil {
					if value, ok := part["thought"].(bool); ok && value {
						thought = true
					}
				}
				if thought {
					reasoningTextParts = append(reasoningTextParts, partText)
				} else {
					normalTextParts = append(normalTextParts, partText)
				}
			}
			return strings.Join(reasoningTextParts, ""), strings.Join(normalTextParts, "")
		}
	}
	switch {
	case isCandidateItselfThought:
		reasoningTextParts = append(reasoningTextParts, candidatePartText)
	case candidatePartText != "":
		normalTextParts = append(normalTextParts, candidatePartText)
	case content != nil && content["text"] != nil:
		normalTextParts = append(normalTextParts, pyStr(content["text"]))
	}
	return strings.Join(reasoningTextParts, ""), strings.Join(normalTextParts, "")
}

// usageInt 读取 usageMetadata 的整数字段（同时兼容 SDK 的 snake_case 命名）。
func usageInt(usageMeta map[string]any, camelKey, snakeKey string) int {
	if usageMeta == nil {
		return 0
	}
	if value, ok := usageMeta[camelKey]; ok && value != nil {
		return int(asFloat(value))
	}
	if value, ok := usageMeta[snakeKey]; ok && value != nil {
		return int(asFloat(value))
	}
	return 0
}

// openAIUsage 对应 _openai_usage。
func openAIUsage(usageMeta map[string]any) map[string]any {
	promptTokens := 0
	completionTokens := 0
	totalTokens := 0
	var reasoningTokens *int
	if usageMeta != nil {
		promptTokens = usageInt(usageMeta, "promptTokenCount", "prompt_token_count")
		completionTokens = usageInt(usageMeta, "candidatesTokenCount", "candidates_token_count")
		totalTokens = usageInt(usageMeta, "totalTokenCount", "total_token_count")
		rawReasoning, hasReasoning := usageMeta["thoughtsTokenCount"]
		if !hasReasoning {
			rawReasoning, hasReasoning = usageMeta["thoughts_token_count"]
		}
		if hasReasoning && rawReasoning != nil {
			reasoning := int(asFloat(rawReasoning))
			reasoningTokens = &reasoning
			completionTokens += reasoning
		}
	}
	if totalTokens == 0 {
		totalTokens = promptTokens + completionTokens
	}
	usage := map[string]any{
		"prompt_tokens":     promptTokens,
		"completion_tokens": completionTokens,
		"total_tokens":      totalTokens,
	}
	if reasoningTokens != nil {
		usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": *reasoningTokens}
	}
	return usage
}

// openAIFinishReason 对应 _openai_finish_reason（default="stop"）。
func openAIFinishReason(reason string) string {
	return openai.NormalizeFinishReasonOrDefault(reason, "stop")
}

// convertToOpenAIFormat 对应 convert_to_openai_format：
// 把 Gemini 响应转成 OpenAI 格式，并应用反混淆 / prefill 剥离。
func convertToOpenAIFormat(geminiResponse map[string]any, model, prefillEcho string) map[string]any {
	isEncryptFull := strings.HasSuffix(model, "-encrypt-full")
	var echoFilter *messages.EchoStreamFilter
	if prefillEcho != "" {
		echoFilter = messages.NewEchoStreamFilter(prefillEcho)
	}
	choices := make([]any, 0, 1)

	if candidates := core.GetSlice(geminiResponse, "candidates"); len(candidates) > 0 {
		for index, rawCandidate := range candidates {
			candidate := core.AsMap(rawCandidate)
			if candidate == nil {
				candidate = map[string]any{}
			}
			reasoningContent, normalContent := parseGeminiResponseForReasoningAndContent(candidate)
			if isEncryptFull {
				reasoningContent = deobfuscateText(reasoningContent)
				normalContent = deobfuscateText(normalContent)
			}
			if echoFilter != nil {
				normalContent = echoFilter.FilterText(normalContent, true, index)
			}
			messagePayload := map[string]any{
				"role":    "assistant",
				"content": normalContent,
			}
			if reasoningContent != "" {
				messagePayload["reasoning_content"] = reasoningContent
			}
			toolCalls := candidateToolCalls(candidate, nil)
			if len(toolCalls) > 0 {
				messagePayload["tool_calls"] = toolCalls
				if normalContent == "" {
					messagePayload["content"] = nil
				}
			}
			mappedReason := openAIFinishReason(core.GetString(candidate, "finishReason"))
			finishReason := mappedReason
			if len(toolCalls) > 0 && mappedReason == "stop" {
				finishReason = "tool_calls"
			}
			choiceItem := map[string]any{
				"index":         index,
				"message":       messagePayload,
				"finish_reason": finishReason,
			}
			if logprobs, ok := candidate["logprobs"]; ok {
				choiceItem["logprobs"] = logprobs
			}
			choices = append(choices, choiceItem)
		}
	} else if text, ok := geminiResponse["text"]; ok && text != nil {
		content := pyStr(text)
		if isEncryptFull {
			content = deobfuscateText(content)
		}
		choices = append(choices, map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": content},
			"finish_reason": "stop",
		})
	} else {
		choices = append(choices, map[string]any{
			"index":         0,
			"message":       map[string]any{"role": "assistant", "content": ""},
			"finish_reason": "stop",
		})
	}

	return map[string]any{
		"id":      stealth.GenOpenAIChunkID(),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": choices,
		"usage":   openAIUsage(core.AsMap(geminiResponse["usageMetadata"])),
	}
}

// convertChunkToOpenAI 对应 convert_chunk_to_openai：把 Gemini 流式分块转成 OpenAI SSE。
func convertChunkToOpenAI(chunk map[string]any, model, responseID string, candidateIndex int, createdTS int64, echoFilter *messages.EchoStreamFilter, toolIndexOffset int) string {
	isEncryptFull := strings.HasSuffix(model, "-encrypt-full")
	deltaPayload := map[string]any{}

	candidates := core.GetSlice(chunk, "candidates")
	if len(candidates) > 0 {
		candidate := core.AsMap(candidates[0])
		if candidate == nil {
			candidate = map[string]any{}
		}
		reasoningText, normalText := parseGeminiResponseForReasoningAndContent(candidate)
		if isEncryptFull {
			reasoningText = deobfuscateText(reasoningText)
			normalText = deobfuscateText(normalText)
		}
		if echoFilter != nil && normalText != "" {
			normalText = echoFilter.FilterText(normalText, false, 0)
		}
		if reasoningText != "" {
			deltaPayload["reasoning_content"] = reasoningText
		}
		if normalText != "" {
			deltaPayload["content"] = normalText
		}
		offset := toolIndexOffset
		if toolCalls := candidateToolCalls(candidate, &offset); len(toolCalls) > 0 {
			deltaPayload["tool_calls"] = toolCalls
		}
	}

	created := createdTS
	if created == 0 {
		created = time.Now().Unix()
	}
	chunkData := map[string]any{
		"id":      responseID,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []any{
			map[string]any{
				"index":         candidateIndex,
				"delta":         deltaPayload,
				"finish_reason": nil,
			},
		},
	}
	if usageMeta := core.AsMap(chunk["usageMetadata"]); usageMeta != nil {
		chunkData["usage"] = openAIUsage(usageMeta)
	}
	if len(candidates) > 0 {
		if candidate := core.AsMap(candidates[0]); candidate != nil {
			if logprobs, ok := candidate["logprobs"]; ok {
				chunkData["choices"].([]any)[0].(map[string]any)["logprobs"] = logprobs
			}
		}
	}
	return core.SSEData(chunkData)
}

// createFinalChunk 对应 create_final_chunk。
func createFinalChunk(model, responseID string, candidateCount int, createdTS int64, usage map[string]any, finishReason string) string {
	created := createdTS
	if created == 0 {
		created = time.Now().Unix()
	}
	choices := make([]any, 0, candidateCount)
	for i := 0; i < candidateCount; i++ {
		choices = append(choices, map[string]any{
			"index":         i,
			"delta":         map[string]any{},
			"finish_reason": finishReason,
		})
	}
	finalChunk := map[string]any{
		"id":      responseID,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": choices,
	}
	if usage != nil {
		finalChunk["usage"] = usage
	}
	return core.SSEData(finalChunk)
}
