package observability

import (
	"strings"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/requestparams"
)

// 本文件是 Go 侧的便捷概要（Python 中由 request_params 的 extract_* 与 inspect_payload 分别承担）：
// InspectRequest 概要客户端请求体，InspectResponse 概要上游响应，便于服务层填充报告字段。

// RequestParamsSummary 是客户端请求体的概要。
type RequestParamsSummary struct {
	Model           string         `json:"model"`
	Protocol        string         `json:"protocol"`
	Stream          bool           `json:"stream"`
	MessageCount    int            `json:"message_count"`
	HasSystemPrompt bool           `json:"has_system_prompt"`
	ImageCount      int            `json:"image_count"`
	ToolsCount      int            `json:"tools_count"`
	ToolChoice      string         `json:"tool_choice"`
	MaxOutputTokens *int           `json:"max_output_tokens"`
	Temperature     *float64       `json:"temperature"`
	TopP            *float64       `json:"top_p"`
	TopK            *int           `json:"top_k"`
	Thinking        map[string]any `json:"thinking"`
	ThinkingLabel   string         `json:"thinking_label"`
	SearchEnabled   bool           `json:"search_enabled"`
	StopCount       int            `json:"stop_count"`
	Params          map[string]any `json:"params"`
}

// InspectRequest 概要客户端请求体：识别协议（gemini / claude / responses / chat / embedding / unknown），
// 统计消息、图片、工具数量并提取思考与采样参数。Params 为 extract_client_request_params 的完整结果（未接线时为 nil）。
func InspectRequest(payload map[string]any) RequestParamsSummary {
	summary := RequestParamsSummary{}
	if payload == nil {
		return summary
	}
	summary.Protocol = guessRequestProtocol(payload)
	summary.Model = core.AsString(payload["model"])
	summary.Stream, _ = payload["stream"].(bool)
	switch summary.Protocol {
	case "gemini":
		contents := core.GetSlice(payload, "contents")
		summary.MessageCount = len(contents)
		for _, item := range contents {
			summary.ImageCount += countImageParts(core.GetSlice(core.AsMap(item), "parts"))
		}
		summary.HasSystemPrompt = hasAnyKey(payload, "systemInstruction", "system_instruction")
		genConfig := firstMap(payload, "generationConfig", "generation_config")
		summary.MaxOutputTokens = firstIntPtr(genConfig, "maxOutputTokens", "max_output_tokens")
		summary.Temperature = firstFloatPtr(genConfig, "temperature")
		summary.TopP = firstFloatPtr(genConfig, "topP", "top_p")
		summary.TopK = firstIntPtr(genConfig, "topK", "top_k")
		summary.Thinking = firstMap(genConfig, "thinkingConfig", "thinking_config")
		tools := core.GetSlice(payload, "tools")
		summary.ToolsCount = len(tools)
		for _, tool := range tools {
			m := core.AsMap(tool)
			if truthy(core.GetMap(m, "googleSearch")) || truthy(core.GetMap(m, "googleSearchRetrieval")) || truthy(core.GetMap(m, "urlContext")) {
				summary.SearchEnabled = true
			}
		}
		if toolConfig := firstMap(payload, "toolConfig", "tool_config"); toolConfig != nil {
			summary.ToolChoice = core.AsString(core.GetMap(toolConfig, "functionCallingConfig")["mode"])
		}
		summary.StopCount = len(core.GetSlice(genConfig, "stopSequences"))
	case "claude":
		messages := core.GetSlice(payload, "messages")
		summary.MessageCount = len(messages)
		summary.HasSystemPrompt = truthy(payload["system"])
		for _, message := range messages {
			summary.ImageCount += countContentImages(core.AsMap(message)["content"], "image")
		}
		summary.ToolsCount = len(core.GetSlice(payload, "tools"))
		summary.ToolChoice = toolChoiceString(payload["tool_choice"])
		summary.MaxOutputTokens = firstIntPtr(payload, "max_tokens")
		summary.Temperature = firstFloatPtr(payload, "temperature")
		summary.TopP = firstFloatPtr(payload, "top_p")
		summary.TopK = firstIntPtr(payload, "top_k")
		summary.Thinking = core.GetMap(payload, "thinking")
		summary.StopCount = len(core.GetSlice(payload, "stop_sequences"))
	case "responses":
		summary.MessageCount = inputItemCount(payload["input"])
		summary.ImageCount = countResponsesImages(payload["input"])
		summary.HasSystemPrompt = responsesHasSystem(payload["input"]) || truthy(payload["instructions"])
		tools := core.GetSlice(payload, "tools")
		summary.ToolsCount = len(tools)
		summary.SearchEnabled = responsesHasWebSearch(tools)
		summary.ToolChoice = toolChoiceString(payload["tool_choice"])
		summary.MaxOutputTokens = firstIntPtr(payload, "max_output_tokens")
		summary.Temperature = firstFloatPtr(payload, "temperature")
		summary.TopP = firstFloatPtr(payload, "top_p")
		summary.Thinking = core.GetMap(payload, "reasoning")
	case "chat":
		messages := core.GetSlice(payload, "messages")
		summary.MessageCount = len(messages)
		if len(messages) > 0 {
			role := core.GetString(core.AsMap(messages[0]), "role")
			summary.HasSystemPrompt = role == "system" || role == "developer"
		}
		for _, message := range messages {
			summary.ImageCount += countContentImages(core.AsMap(message)["content"], "image_url")
		}
		summary.ToolsCount = len(core.GetSlice(payload, "tools"))
		summary.ToolChoice = toolChoiceString(payload["tool_choice"])
		summary.MaxOutputTokens = firstIntPtr(payload, "max_output_tokens", "max_completion_tokens", "max_tokens")
		summary.Temperature = firstFloatPtr(payload, "temperature")
		summary.TopP = firstFloatPtr(payload, "top_p")
		if thinking := core.GetMap(payload, "thinking"); len(thinking) > 0 {
			summary.Thinking = thinking
		} else if effort, ok := payload["reasoning_effort"]; ok {
			summary.Thinking = map[string]any{"effort": effort}
		}
		summary.StopCount = stopCount(payload["stop"])
	case "embedding":
		summary.MessageCount = inputItemCount(payload["input"])
	default:
		summary.MessageCount = len(core.GetSlice(payload, "messages"))
		summary.ToolsCount = len(core.GetSlice(payload, "tools"))
	}
	if len(summary.Thinking) > 0 {
		summary.ThinkingLabel = requestparams.FormatThinkingLabel(summary.Thinking)
	}
	summary.Params = extractClientRequestParams(payload, protocolPath(summary.Protocol))
	return summary
}

// protocolPath 返回协议对应的标准路径（供 extract_client_request_params 使用）。
func protocolPath(protocol string) string {
	switch protocol {
	case "gemini":
		return "/v1beta/models/" + "model" + ":generateContent"
	case "claude":
		return "/v1/messages"
	case "responses":
		return "/v1/responses"
	case "embedding":
		return "/v1/embeddings"
	case "chat":
		return "/v1/chat/completions"
	}
	return ""
}

// guessRequestProtocol 按请求体形状推断协议。
func guessRequestProtocol(payload map[string]any) string {
	if hasAnyKey(payload, "contents", "generationConfig", "generation_config", "systemInstruction", "system_instruction") {
		return "gemini"
	}
	if hasAnyKey(payload, "anthropic_version", "metadata") {
		return "claude"
	}
	if _, ok := payload["input"]; ok {
		if strings.Contains(strings.ToLower(core.AsString(payload["model"])), "embed") || hasAnyKey(payload, "encoding_format", "dimensions") {
			return "embedding"
		}
		return "responses"
	}
	if _, ok := payload["messages"]; ok {
		if _, hasSystem := payload["system"]; hasSystem {
			return "claude"
		}
		if thinking := core.GetMap(payload, "thinking"); thinking != nil {
			if _, budget := thinking["budget_tokens"]; budget {
				return "claude"
			}
		}
		return "chat"
	}
	return "unknown"
}

func hasAnyKey(m map[string]any, keys ...string) bool {
	for _, key := range keys {
		if _, ok := m[key]; ok {
			return true
		}
	}
	return false
}

// firstMap 返回第一个存在的键对应的子映射。
func firstMap(m map[string]any, keys ...string) map[string]any {
	for _, key := range keys {
		if _, ok := m[key]; ok {
			return core.GetMap(m, key)
		}
	}
	return nil
}

// firstIntPtr 返回第一个存在的键对应的整数值（非整数视为未设置）。
func firstIntPtr(m map[string]any, keys ...string) *int {
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			if n, ok := intOrNone(v); ok {
				return &n
			}
			return nil
		}
	}
	return nil
}

// firstFloatPtr 返回第一个存在的键对应的数值。
func firstFloatPtr(m map[string]any, keys ...string) *float64 {
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			if f, ok := v.(float64); ok {
				return &f
			}
			if n, ok := intOrNone(v); ok {
				f := float64(n)
				return &f
			}
			return nil
		}
	}
	return nil
}

// countImageParts 统计 Gemini content 中的图片 part（inline_data / file_data，mime 为 image/* 或缺省）。
func countImageParts(parts []any) int {
	count := 0
	for _, part := range parts {
		m := core.AsMap(part)
		for _, kind := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
			data, ok := m[kind]
			if !ok || data == nil {
				continue
			}
			mime := strings.ToLower(core.GetString(core.AsMap(data), "mimeType"))
			if mime == "" {
				mime = strings.ToLower(core.GetString(core.AsMap(data), "mime_type"))
			}
			if mime == "" || strings.HasPrefix(mime, "image/") {
				count++
			}
			break
		}
	}
	return count
}

// countContentImages 统计 chat / claude 消息 content 数组中指定类型的块数量。
func countContentImages(content any, blockType string) int {
	count := 0
	for _, block := range core.AsSlice(content) {
		if core.GetString(core.AsMap(block), "type") == blockType {
			count++
		}
	}
	return count
}

// countResponsesImages 统计 Responses API input 中的 input_image（条目级或内容块级）。
func countResponsesImages(input any) int {
	count := 0
	for _, item := range core.AsSlice(input) {
		m := core.AsMap(item)
		if core.GetString(m, "type") == "input_image" {
			count++
		}
		count += countContentImages(m["content"], "input_image")
	}
	return count
}

// responsesHasSystem 判断 Responses API input 是否含 system / developer 角色消息。
func responsesHasSystem(input any) bool {
	for _, item := range core.AsSlice(input) {
		role := core.GetString(core.AsMap(item), "role")
		if role == "system" || role == "developer" {
			return true
		}
	}
	return false
}

// responsesHasWebSearch 判断工具声明中是否含联网搜索工具。
func responsesHasWebSearch(tools []any) bool {
	for _, tool := range tools {
		if strings.HasPrefix(core.GetString(core.AsMap(tool), "type"), "web_search") {
			return true
		}
	}
	return false
}

// inputItemCount 统计 input 字段的条目数（字符串视为 1 条）。
func inputItemCount(input any) int {
	switch v := input.(type) {
	case string:
		if v == "" {
			return 0
		}
		return 1
	case nil:
		return 0
	}
	return len(core.AsSlice(input))
}

// stopCount 统计 stop 参数的条目数。
func stopCount(stop any) int {
	switch v := stop.(type) {
	case nil:
		return 0
	case string:
		return 1
	case []any:
		return len(v)
	case []string:
		return len(v)
	}
	return 0
}

// toolChoiceString 把 tool_choice 压成一个短字符串（自动/必需/指定工具等），脱敏并截断。
func toolChoiceString(v any) string {
	switch t := v.(type) {
	case string:
		return runePrefix(redact.RedactLogText(t), 120)
	case map[string]any:
		if name := core.GetString(t, "type"); name != "" {
			if fn := core.GetMap(t, "function"); fn != nil {
				if fname := core.GetString(fn, "name"); fname != "" {
					return name + ":" + fname
				}
			}
			return name
		}
	case bool:
		return "required"
	}
	return ""
}

// ResponseSummary 是上游响应的概要。
type ResponseSummary struct {
	Model           string         `json:"model"`
	FinishReason    string         `json:"finish_reason"`
	TextChars       int            `json:"text_chars"`
	ReasoningChars  int            `json:"reasoning_chars"`
	ToolCalls       int            `json:"tool_calls"`
	TerminalFailure bool           `json:"terminal_failure"`
	Tokens          map[string]int `json:"tokens"`
}

// InspectResponse 概要一条 Gemini 响应（非流式）。
func InspectResponse(resp *core.GeminiResponse) ResponseSummary {
	if resp == nil {
		return ResponseSummary{}
	}
	return InspectResponsePayload(resp.Data, false)
}

// InspectResponsePayload 概要任意上游载荷（stream=true 时按流式分片解析）。
func InspectResponsePayload(payload any, stream bool) ResponseSummary {
	obs := InspectPayload(payload, stream)
	return ResponseSummary{
		Model:           obs.Model,
		FinishReason:    obs.FinishReason,
		TextChars:       textCharsOf(obs, false),
		ReasoningChars:  textCharsOf(obs, true),
		ToolCalls:       len(obs.ToolIDs),
		TerminalFailure: obs.TerminalFailure,
		Tokens:          obs.Tokens,
	}
}

// textCharsOf 按报告的累计/替换规则计算正文或思考的字符数。
func textCharsOf(obs *PayloadObservation, thinking bool) int {
	chars := 0
	for _, op := range obs.TextOps {
		if op.IsThinking != thinking {
			continue
		}
		if op.Replace {
			chars = runeLen(op.Text)
		} else {
			chars += runeLen(op.Text)
		}
	}
	return chars
}
