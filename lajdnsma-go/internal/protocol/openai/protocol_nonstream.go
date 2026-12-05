// 对应 app/utils/protocol_nonstream.py：非流式协议转换——chat 响应 → Responses / Claude 响应。
package openai

import (
	"strings"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

// ErrorStatus 对应 _error_status(error)：优先取 error.code，否则按 type 是否含 rate_limit 取 429 / 502。
func ErrorStatus(errMap map[string]any) int {
	// 对应 int(error.get("code", 502))：code 缺失 → 502；code 存在但无法转整数 → 按 type 判断。
	code, present := errMap["code"]
	if !present {
		return 502
	}
	if n, ok := pyInt(code); ok {
		return n
	}
	if strings.Contains(pyStr(errMap["type"]), "rate_limit") {
		return 429
	}
	return 502
}

// OpenAIChatToResponseAPI 对应 openai_chat_to_response_api(chat_response, request_payload=None)：
// 把内部 chat.completion 字典转换为 Responses API 的 response 对象。
func OpenAIChatToResponseAPI(chatResponse, requestPayload map[string]any) map[string]any {
	if requestPayload == nil {
		requestPayload = map[string]any{}
	}
	if pyTruthy(chatResponse["error"]) {
		errMap := core.AsMap(chatResponse["error"])
		if errMap == nil {
			errMap = map[string]any{}
		}
		message, has := errMap["message"]
		if !has {
			message = "Upstream service error"
		}
		code := "upstream_error"
		if pyTruthy(errMap["code"]) {
			code = pyStr(errMap["code"])
		}
		return upstreamerr.ResponsesErrorResponse(pyStr(message), ErrorStatus(errMap), code)
	}
	choice := firstChoice(chatResponse)
	status, incompleteDetails := ResponsesCompletionStatus(choice["finish_reason"])
	message := core.GetMap(choice, "message")
	usage := core.GetMap(chatResponse, "usage")
	outputItems := []any{}

	if reasoning := message["reasoning_content"]; pyTruthy(reasoning) {
		outputItems = append(outputItems, map[string]any{
			"id":     stealth.GenResponsesReasoningID(),
			"type":   "reasoning",
			"status": status,
			"summary": []any{
				map[string]any{"type": "summary_text", "text": reasoning},
			},
		})
	}

	if textContent := message["content"]; pyTruthy(textContent) {
		outputItems = append(outputItems, map[string]any{
			"type":   "message",
			"id":     stealth.GenOpenAIMessageID(),
			"status": status,
			"role":   "assistant",
			"content": []any{
				map[string]any{"type": "output_text", "text": textContent, "annotations": []any{}},
			},
		})
	}

	for _, raw := range EnsureList(message["tool_calls"]) {
		toolCall, isMap := raw.(map[string]any)
		if !isMap {
			continue
		}
		functionData := core.GetMap(toolCall, "function")
		callID := toolCall["id"]
		if !pyTruthy(callID) {
			callID = stealth.GenResponsesFunctionCallID()
		}
		arguments, has := functionData["arguments"]
		if !has {
			arguments = "{}"
		}
		item := map[string]any{
			"type":      "function_call",
			"id":        stealth.GenResponsesFunctionCallID(),
			"call_id":   callID,
			"name":      functionData["name"],
			"arguments": arguments,
			"status":    status,
		}
		if pyTruthy(toolCall["extra_content"]) {
			item["extra_content"] = toolCall["extra_content"]
		}
		outputItems = append(outputItems, item)
	}

	// Echo `parallel_tool_calls` exactly as the client sent it (None
	// means "client didn't send the field" — don't echo True by
	// default, which previously diverged from real OpenAI Responses
	// behaviour and was a fingerprint).
	return map[string]any{
		// Protocol: 官方 Responses API 的响应 id 形态是 resp_ + 30 位随机
		// 字符；旧实现的 f"resp_{chat_response['id']}" 会产生
		// "resp_chatcmpl-xxx" 双前缀，形态与官方不符且是可检测指纹。
		"id":                   stealth.GenOpenAIResponseID(),
		"object":               "response",
		"created_at":           valueOr(chatResponse, "created", NowTS()),
		"status":               status,
		"error":                nil,
		"incomplete_details":   nilIfNilMap(incompleteDetails),
		"instructions":         requestPayload["instructions"],
		"metadata":             orEmptyMap(requestPayload["metadata"]),
		"model":                chatResponse["model"],
		"output":               outputItems,
		"parallel_tool_calls":  requestPayload["parallel_tool_calls"],
		"previous_response_id": requestPayload["previous_response_id"],
		"reasoning":            requestPayload["reasoning"],
		"store":                valueOr(requestPayload, "store", false),
		"temperature":          requestPayload["temperature"],
		"text":                 orDefault(requestPayload["text"], map[string]any{"format": map[string]any{"type": "text"}}),
		"tool_choice":          valueOr(requestPayload, "tool_choice", "auto"),
		"tools":                orDefault(requestPayload["tools"], []any{}),
		"top_p":                requestPayload["top_p"],
		"truncation":           valueOr(requestPayload, "truncation", "disabled"),
		"usage":                ExtractOpenAIUsage(usage),
	}
}

// OpenAIChatToClaudeResponse 对应 openai_chat_to_claude_response(chat_response)。
func OpenAIChatToClaudeResponse(chatResponse map[string]any) map[string]any {
	if pyTruthy(chatResponse["error"]) {
		errMap := core.AsMap(chatResponse["error"])
		if errMap == nil {
			errMap = map[string]any{}
		}
		message, has := errMap["message"]
		if !has {
			message = "Upstream service error"
		}
		return upstreamerr.AnthropicErrorResponse(pyStr(message), "", ErrorStatus(errMap))
	}
	choice := firstChoice(chatResponse)
	message := core.GetMap(choice, "message")
	usageCounts := ExtractOpenAIUsage(core.GetMap(chatResponse, "usage"))
	content := []any{}

	if reasoning := message["reasoning_content"]; pyTruthy(reasoning) {
		// Preserve available provider signatures. Never manufacture signatures.
		signaturePayload := ""
		if extraContent := message["extra_content"]; pyTruthy(extraContent) {
			if googleExtra := core.GetMap(core.AsMap(extraContent), "google"); googleExtra != nil {
				signaturePayload = firstTruthyString(googleExtra["thought_signature"], googleExtra["thoughtSignature"])
			}
		}
		content = append(content, map[string]any{
			"type":      "thinking",
			"thinking":  reasoning,
			"signature": signaturePayload,
		})
	}

	if textContent := message["content"]; pyTruthy(textContent) {
		content = append(content, map[string]any{"type": "text", "text": textContent})
	}

	for _, raw := range EnsureList(message["tool_calls"]) {
		toolCall, isMap := raw.(map[string]any)
		if !isMap {
			continue
		}
		functionData := core.GetMap(toolCall, "function")
		arguments, has := functionData["arguments"]
		if !has {
			arguments = "{}"
		}
		toolInput, err := core.Unmarshal([]byte(core.AsString(arguments)))
		if err != nil {
			toolInput = map[string]any{"raw_arguments": arguments}
		}
		item := map[string]any{
			"type":  "tool_use",
			"id":    orDefault(toolCall["id"], stealth.GenAnthropicToolUseID()),
			"name":  functionData["name"],
			"input": toolInput,
		}
		if extraContent := toolCall["extra_content"]; pyTruthy(extraContent) {
			if googleExtra := core.GetMap(core.AsMap(extraContent), "google"); googleExtra != nil {
				if signature := firstTruthyString(googleExtra["thought_signature"], googleExtra["thoughtSignature"]); signature != "" {
					item["thought_signature"] = signature
				}
			}
		}
		content = append(content, item)
	}

	stopReason := OpenAIFinishReasonToClaudeStopReason(choice["finish_reason"])

	return map[string]any{
		// Protocol: 官方 Anthropic 消息 id 形态是 msg_01 + 24 位随机字符；
		// 旧实现的 f"msg_{chat_response['id']}" 会产生 "msg_chatcmpl-xxx"
		// 双前缀，形态与官方不符。
		"id":            stealth.GenAnthropicMessageID(),
		"type":          "message",
		"role":          "assistant",
		"model":         chatResponse["model"],
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage": map[string]any{
			"input_tokens":  usageCounts["input_tokens"],
			"output_tokens": usageCounts["output_tokens"],
		},
	}
}

// firstChoice 对应 (chat_response.get("choices") or [{}])[0]：无 choices 时返回空对象。
func firstChoice(chatResponse map[string]any) map[string]any {
	if choices, ok := chatResponse["choices"].([]any); ok && len(choices) > 0 {
		if choice, isMap := choices[0].(map[string]any); isMap {
			return choice
		}
	}
	return map[string]any{}
}

// valueOr 对应 dict.get(key, default)：键不存在时取默认值，存在时即使为 null 也原样返回。
func valueOr(m map[string]any, key string, fallback any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return fallback
}

// orDefault 对应 dict.get(key) or default：值缺失或为假值时取默认值。
func orDefault(v, fallback any) any {
	if pyTruthy(v) {
		return v
	}
	return fallback
}

// orEmptyMap 对应 dict.get(key) or {}。
func orEmptyMap(v any) any {
	if m, ok := v.(map[string]any); ok && len(m) > 0 {
		return m
	}
	if pyTruthy(v) {
		return v
	}
	return map[string]any{}
}

func firstTruthyString(values ...any) string {
	for _, v := range values {
		if pyTruthy(v) {
			return pyStr(v)
		}
	}
	return ""
}

// nilIfNilMap 把“类型化的 nil map”转成真正的 nil，避免 JSON 里出现 {}。
func nilIfNilMap(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}
