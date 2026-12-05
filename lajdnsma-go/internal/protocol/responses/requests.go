package responses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/upstreamerr"
)

// RequestError 对应 Responses 入站请求的两种失败形态（protocol_handlers._normalize_protocol_request）：
//   - StatusCode 400：转换器抛出的 ValueError，Detail 为逐字文案；
//   - StatusCode 422：ChatCompletionRequest 的 pydantic 校验失败，ValidationErrors 为
//     FastAPI 默认 422 响应的 detail 列表（{"type","loc","msg","input"}）。
type RequestError struct {
	StatusCode       int
	Detail           string
	ValidationErrors []map[string]any
}

// summarizeValidation 生成便于日志阅读的摘要（Python 风格：['body', 'model']: Field required）。
func summarizeValidation(errors []map[string]any) string {
	parts := make([]string, 0, len(errors))
	for _, ve := range errors {
		loc := "[]"
		if items, ok := ve["loc"].([]any); ok {
			quoted := make([]string, 0, len(items))
			for _, item := range items {
				quoted = append(quoted, "'"+asString(item)+"'")
			}
			loc = "[" + strings.Join(quoted, ", ") + "]"
		}
		parts = append(parts, fmt.Sprintf("%s: %v", loc, ve["msg"]))
	}
	return strings.Join(parts, "; ")
}

func (e *RequestError) Error() string {
	if len(e.ValidationErrors) == 0 {
		return e.Detail
	}
	parts := make([]string, 0, len(e.ValidationErrors))
	for _, ve := range e.ValidationErrors {
		parts = append(parts, fmt.Sprintf("%v: %v", ve["loc"], ve["msg"]))
	}
	return strings.Join(parts, "; ")
}

// ErrorResponse 把 ConvertRequest 的错误转成 HTTP 响应：ValueError → Responses 形状的
// 400（responses_error_response），pydantic 校验失败 → FastAPI 默认的 {"detail": [...]} 422。
func ErrorResponse(err error) (int, map[string]any) {
	var re *RequestError
	if errors.As(err, &re) {
		if len(re.ValidationErrors) > 0 {
			return re.StatusCode, map[string]any{"detail": re.ValidationErrors}
		}
		return re.StatusCode, upstreamerr.ResponsesErrorResponse(re.Detail, re.StatusCode, strconv.Itoa(re.StatusCode))
	}
	var ve *openai.ValueError
	if errors.As(err, &ve) {
		return 400, upstreamerr.ResponsesErrorResponse(ve.Message, 400, "400")
	}
	// Python 对非预期异常返回纯文本 500；这里保留 Responses 形状以便排查。
	return 500, upstreamerr.ResponsesErrorResponse(err.Error(), 500, "500")
}

func badRequest(format string, args ...any) error {
	return &RequestError{StatusCode: 400, Detail: fmt.Sprintf(format, args...)}
}

// wrapValueError 把 protocol_validation 的 ValueError（*openai.ValueError）转成 400。
func wrapValueError(err error) error {
	if err == nil {
		return nil
	}
	return &RequestError{StatusCode: 400, Detail: err.Error()}
}

// ConvertRequest 对应 protocol_handlers._normalize_protocol_request(payload, response_request_to_chat_request)
// 加上 _resolve_responses_model_alias：把 Responses API 请求转成 ChatCompletionRequest，
// 并按 RESPONSES_MODEL_ALIASES / RESPONSES_DEFAULT_MODEL 把模型名映射到可用的 Gemini 模型。
//
// 语义错误（Python 的 ValueError）返回 *RequestError{StatusCode: 400}；pydantic 校验失败
// 返回 *RequestError{StatusCode: 422}。用 ErrorResponse(err) 生成 HTTP 响应体。
func ConvertRequest(ctx context.Context, payload map[string]any) (*core.ChatCompletionRequest, error) {
	request, err := responseRequestToChatRequest(payload)
	if err != nil {
		return nil, err
	}
	request.Model = ResolveModelAlias(ctx, request.Model)
	return request, nil
}

// responseRequestToChatRequest 对应 app/utils/responses_requests.response_request_to_chat_request。
func responseRequestToChatRequest(payload map[string]any) (*core.ChatCompletionRequest, error) {
	for _, field := range []string{"background", "store", "conversation"} {
		if pyTruthy(payload[field]) {
			return nil, badRequest("%s is not supported by this stateless adapter", field)
		}
	}
	if truncation, ok := payload["truncation"]; ok && truncation != nil && truncation != "disabled" {
		return nil, badRequest("Automatic truncation is not supported")
	}
	if pyTruthy(payload["previous_response_id"]) {
		return nil, badRequest("previous_response_id is not supported; send the complete conversation in input")
	}

	input, hasInput := payload["input"]
	if !hasInput {
		input = []any{}
	}
	messages := []map[string]any{}
	callIDToName := map[string]string{}

	if inputText, isStr := input.(string); isStr {
		messages = append(messages, map[string]any{"role": "user", "content": inputText})
	} else {
		items, err := openai.ArrayValue(input, "input")
		if err != nil {
			return nil, wrapValueError(err)
		}
		for _, raw := range items {
			if text, isStr := raw.(string); isStr {
				messages = append(messages, map[string]any{"role": "user", "content": text})
				continue
			}
			item, isMap := raw.(map[string]any)
			if !isMap {
				return nil, badRequest("Responses input items must be objects")
			}
			itemType, hasType := item["type"]
			if hasType {
				if _, err := openai.StringValue(itemType, "Input item type", false); err != nil {
					return nil, wrapValueError(err)
				}
			}
			_, hasRole := item["role"]
			if itemType == "message" || (!hasType && hasRole) {
				roleRaw, has := item["role"]
				if !has {
					roleRaw = "user"
				}
				role, err := normalizeOpenAIRole(roleRaw)
				if err != nil {
					return nil, err
				}
				contentRaw, has := item["content"]
				if !has {
					contentRaw = []any{}
				}
				content, err := responseContentToOpenAIContent(contentRaw)
				if err != nil {
					return nil, err
				}
				if text, isStr := content.(string); isStr {
					if text != "" && strings.TrimSpace(text) != "" {
						appendMessage(&messages, role, content)
					}
				} else if pyTruthy(content) {
					appendMessage(&messages, role, content)
				}
				continue
			}

			if itemType == "function_call" {
				if pyTruthy(item["async"]) {
					return nil, badRequest("Async function calls are not supported")
				}
				callID := pyOr(item["call_id"], item["id"])
				argumentsRaw, has := item["arguments"]
				if !has {
					argumentsRaw = "{}"
				}
				arguments, err := openai.FunctionArguments(argumentsRaw)
				if err != nil {
					return nil, wrapValueError(err)
				}
				callIDText, name := asString(callID), asString(item["name"])
				if err := openai.RegisterCall(callIDToName, callIDText, name); err != nil {
					return nil, wrapValueError(err)
				}
				call := map[string]any{
					"id":       callIDText,
					"type":     "function",
					"function": map[string]any{"name": name, "arguments": arguments},
				}
				if extra, has := item["extra_content"]; has && extra != nil {
					metadata, err := openai.ToolMetadata(extra)
					if err != nil {
						return nil, wrapValueError(err)
					}
					call["extra_content"] = metadata
				}
				// Responses 每个工具调用是一个输出项；Chat 需要把并行调用放在同一个
				// assistant 回合里、工具结果之前。
				if len(messages) == 0 || messages[len(messages)-1]["role"] != "assistant" {
					messages = append(messages, map[string]any{"role": "assistant", "content": nil})
				}
				last := messages[len(messages)-1]
				calls, _ := last["tool_calls"].([]any)
				last["tool_calls"] = append(calls, call)
				continue
			}

			if itemType == "function_call_output" {
				callID := pyOr(item["call_id"], item["id"])
				outputRaw, has := item["output"]
				if !has {
					outputRaw = ""
				}
				callIDText := asString(callID)
				toolMessage := map[string]any{
					"role":         "tool",
					"tool_call_id": callIDText, // Python: call_id or ""
					"content":      functionCallOutputToText(outputRaw),
				}
				name, err := openai.ToolResultName(callIDToName, callIDText)
				if err != nil {
					return nil, wrapValueError(err)
				}
				toolMessage["name"] = name
				messages = append(messages, toolMessage)
				continue
			}

			if itemType == "input_text" || itemType == "text" || itemType == "output_text" {
				textRaw, has := item["text"]
				if !has {
					textRaw = ""
				}
				text, err := openai.StringValue(textRaw, "Input text", false)
				if err != nil {
					return nil, wrapValueError(err)
				}
				messages = append(messages, map[string]any{"role": "user", "content": text})
			} else if itemType != "reasoning" {
				// reasoning 项被静默跳过（Python 同样如此）。
				return nil, badRequest("Unsupported Responses input type: %s", pyStr(itemType))
			}
		}
	}

	if instructions, ok := payload["instructions"]; ok && instructions != nil {
		if _, err := openai.StringValue(instructions, "instructions", false); err != nil {
			return nil, wrapValueError(err)
		}
		if text := instructions.(string); text != "" {
			messages = append([]map[string]any{{"role": "system", "content": text}}, messages...)
		}
	}

	// 把 Responses 的 reasoning: {"effort": "low|medium|high"} 映射到 reasoning_effort，
	// gemini.py 会把它翻译成 thinkingBudget（Codex 等客户端依赖这一点）。
	reasoningEffort := ""
	if reasoning, ok := payload["reasoning"].(map[string]any); ok {
		if effort, isStr := reasoning["effort"].(string); isStr {
			switch strings.ToLower(effort) {
			case "low", "medium", "high":
				reasoningEffort = strings.ToLower(effort)
			}
		}
	}

	textFormat, err := responsesTextFormat(payload["text"])
	if err != nil {
		return nil, err
	}
	tools, err := responseToolsToOpenAITools(payload["tools"])
	if err != nil {
		return nil, err
	}
	toolChoiceRaw, has := payload["tool_choice"]
	if !has {
		toolChoiceRaw = "auto"
	}
	toolChoice, err := responseToolChoiceToOpenAI(toolChoiceRaw)
	if err != nil {
		return nil, err
	}

	request := &core.ChatCompletionRequest{
		Model:           asString(payload["model"]),
		Messages:        messages,
		ResponseFormat:  textFormat,
		Tools:           tools,
		ToolChoice:      toolChoice,
		SourceProtocol:  "responses",
		ReasoningEffort: reasoningEffort,
		// expose_reasoning 不传，保持 None（Go 侧为零值 false）。
	}
	// enable_thinking 不传：取 pydantic 默认值 True。
	enableThinking := true
	request.EnableThinking = &enableThinking
	if validationErrors := applyValidatedFields(payload, request); len(validationErrors) > 0 {
		return nil, &RequestError{StatusCode: 422, Detail: summarizeValidation(validationErrors), ValidationErrors: validationErrors}
	}
	return request, nil
}

// applyValidatedFields 对应 ChatCompletionRequest(...) 的 pydantic 校验（lax 模式）：
// 只校验 Responses 载荷能影响的字段（model / temperature / top_p / stream / max_tokens /
// parallel_tool_calls / tool_choice），校验通过的值写入 request，失败的全部收集后返回。
func applyValidatedFields(payload map[string]any, request *core.ChatCompletionRequest) []map[string]any {
	var validationErrors []map[string]any
	addError := func(kind, field, msg string, input any) {
		validationErrors = append(validationErrors, map[string]any{
			"type":  kind,
			"loc":   []any{"body", field},
			"msg":   msg,
			"input": input,
		})
	}

	// model: str（必填）
	if model, ok := payload["model"]; !ok {
		addError("missing", "model", "Field required", nil)
	} else if _, isStr := model.(string); !isStr {
		addError("string_type", "model", "Input should be a valid string", model)
	}

	// temperature: float = 0.7
	temperature, has := payload["temperature"]
	if !has {
		temperature = float64(0.7)
	}
	if temperature == nil {
		addError("float_type", "temperature", "Input should be a valid number", temperature)
	} else if value, ok := pyFloat(temperature); !ok {
		if _, isStr := temperature.(string); isStr {
			addError("float_parsing", "temperature", "Input should be a valid number, unable to parse string as a number", temperature)
		} else {
			addError("float_type", "temperature", "Input should be a valid number", temperature)
		}
	} else {
		request.Temperature = &value
	}

	// top_p: Optional[float]
	if topP, has := payload["top_p"]; has && topP != nil {
		if value, ok := pyFloat(topP); !ok {
			addError("float_type", "top_p", "Input should be a valid number", topP)
		} else {
			request.TopP = &value
		}
	}

	// stream: bool = False
	stream, has := payload["stream"]
	if !has {
		stream = false
	}
	if value, msg := pyBool(stream); msg != "" {
		addError("bool_type", "stream", msg, stream)
	} else {
		request.Stream = value
	}

	// max_tokens: Optional[int]（来自 max_output_tokens，否则 max_completion_tokens），必须 > 0
	maxTokens, has := payload["max_output_tokens"]
	if !has {
		maxTokens = payload["max_completion_tokens"]
	}
	if maxTokens != nil {
		if value, kind, msg := pyInt(maxTokens); msg != "" {
			addError(kind, "max_tokens", msg, maxTokens)
		} else if value <= 0 {
			addError("greater_than", "max_tokens", "Input should be greater than 0", maxTokens)
		} else {
			request.MaxTokens = &value
		}
	}

	// parallel_tool_calls: Optional[bool]
	if parallel, has := payload["parallel_tool_calls"]; has && parallel != nil {
		if value, msg := pyBool(parallel); msg != "" {
			addError("bool_type", "parallel_tool_calls", msg, parallel)
		} else {
			request.ParallelToolCalls = &value
		}
	}

	// tool_choice: Literal["none", "auto", "required"] | Dict
	if choice, isStr := request.ToolChoice.(string); isStr {
		if choice != "none" && choice != "auto" && choice != "required" {
			addError("literal_error", "tool_choice", "Input should be 'none', 'auto' or 'required'", choice)
		}
	}
	return validationErrors
}

// responseToolsToOpenAITools 对应 _response_tools_to_openai_tools：Responses 的 function 工具 →
// Chat Completions 工具（扁平的 name/description/parameters/strict 也接受）。
func responseToolsToOpenAITools(tools any) ([]map[string]any, error) {
	if tools == nil {
		return nil, nil
	}
	list, err := openai.ArrayValue(tools, "tools")
	if err != nil {
		return nil, wrapValueError(err)
	}
	openAITools := []map[string]any{}
	for _, raw := range list {
		tool, isMap := raw.(map[string]any)
		if !isMap || tool["type"] != "function" {
			return nil, badRequest("Only function tools are supported by the Responses adapter")
		}
		var function any
		if nested, has := tool["function"]; has {
			function = nested
		} else {
			flat := map[string]any{}
			for _, key := range []string{"name", "description", "parameters", "strict"} {
				if value, has := tool[key]; has {
					flat[key] = value
				}
			}
			function = flat
		}
		if pyTruthy(tool["async"]) {
			return nil, badRequest("Async function tools are not supported by this adapter")
		}
		functionMap, isMap := function.(map[string]any)
		if isMap && pyTruthy(functionMap["async"]) {
			return nil, badRequest("Async function tools are not supported by this adapter")
		}
		name, nameIsStr := functionMap["name"].(string)
		if !isMap || !nameIsStr || name == "" {
			return nil, badRequest("Function tools require a name")
		}
		if parameters, has := functionMap["parameters"]; has && parameters != nil {
			if _, isMap := parameters.(map[string]any); !isMap {
				return nil, badRequest("Function parameters must be a JSON Schema object")
			}
		}
		openAITools = append(openAITools, map[string]any{"type": "function", "function": functionMap})
	}
	if len(openAITools) == 0 {
		return nil, nil
	}
	return openAITools, nil
}

// normalizeOpenAIRole 对应 _normalize_openai_role：developer/system → system。
func normalizeOpenAIRole(role any) (string, error) {
	text, isStr := role.(string)
	if !isStr {
		return "", badRequest("Message role must be a string")
	}
	switch text {
	case "developer", "system":
		return "system", nil
	case "assistant", "user":
		return text, nil
	}
	return "", badRequest("Unsupported message role")
}

// responseToolChoiceToOpenAI 对应 _response_tool_choice_to_openai。
func responseToolChoiceToOpenAI(choice any) (any, error) {
	if choice == nil {
		return "auto", nil
	}
	if text, isStr := choice.(string); isStr {
		return text, nil
	}
	choiceMap, err := openai.ObjectValue(choice, "tool_choice")
	if err != nil {
		return nil, wrapValueError(err)
	}
	choiceType, err := openai.StringValue(choiceMap["type"], "tool_choice.type", false)
	if err != nil {
		return nil, wrapValueError(err)
	}
	switch choiceType {
	case "auto", "none", "required":
		return choiceType, nil
	case "function":
		name, err := openai.StringValue(choiceMap["name"], "tool_choice.name", true)
		if err != nil {
			return nil, wrapValueError(err)
		}
		return map[string]any{"type": "function", "function": map[string]any{"name": name}}, nil
	}
	return nil, badRequest("Unsupported Responses tool_choice")
}

// responseContentToOpenAIContent 对应 _response_content_to_openai_content：
// 纯文本块合并为一个字符串，含图片时返回内容块数组。
func responseContentToOpenAIContent(content any) (any, error) {
	if text, isStr := content.(string); isStr {
		return text, nil
	}
	items, err := openai.ArrayValue(content, "Message content")
	if err != nil {
		return nil, wrapValueError(err)
	}
	parts := []any{}
	texts := []string{}
	for _, raw := range items {
		item, err := openai.ObjectValue(raw, "Content block")
		if err != nil {
			return nil, wrapValueError(err)
		}
		itemType, err := openai.StringValue(item["type"], "Content block type", false)
		if err != nil {
			return nil, wrapValueError(err)
		}
		switch itemType {
		case "input_text", "text", "output_text":
			textRaw, has := item["text"]
			if !has {
				textRaw = ""
			}
			text, err := openai.StringValue(textRaw, "Content text", false)
			if err != nil {
				return nil, wrapValueError(err)
			}
			if text != "" {
				parts = append(parts, map[string]any{"type": "text", "text": text})
				texts = append(texts, text)
			}
		case "input_image", "image_url":
			imageURL := pyOr(item["image_url"], item["url"])
			if urlMap, isMap := imageURL.(map[string]any); isMap {
				imageURL = urlMap["url"]
			}
			if !pyTruthy(imageURL) {
				return nil, badRequest("Responses images require an image_url; file_id is unsupported")
			}
			url, err := openai.StringValue(imageURL, "image_url", true)
			if err != nil {
				return nil, wrapValueError(err)
			}
			image := map[string]any{"url": url}
			if detail := item["detail"]; pyTruthy(detail) {
				text, isStr := detail.(string)
				if !isStr || (text != "auto" && text != "low" && text != "high") {
					return nil, badRequest("Invalid image detail")
				}
				image["detail"] = text
			}
			parts = append(parts, map[string]any{"type": "image_url", "image_url": image})
		default:
			return nil, badRequest("Unsupported Responses content type: %s", itemType)
		}
	}
	if len(texts) == len(parts) {
		return strings.Join(texts, "\n"), nil
	}
	return parts, nil
}

// responsesTextFormat 对应 _responses_text_format：text.format → response_format。
func responsesTextFormat(text any) (map[string]any, error) {
	if text == nil {
		return nil, nil
	}
	textMap, err := openai.ObjectValue(text, "text")
	if err != nil {
		return nil, wrapValueError(err)
	}
	formatRaw, has := textMap["format"]
	if !has || formatRaw == nil {
		return nil, nil
	}
	format, isMap := formatRaw.(map[string]any)
	if kind, kindIsStr := format["type"].(string); !isMap || !kindIsStr ||
		(kind != "text" && kind != "json_object" && kind != "json_schema") {
		return nil, badRequest("Unsupported text.format")
	}
	if format["type"] == "json_schema" {
		schema, has := format["schema"]
		if !has {
			return nil, badRequest("text.format.schema must be a JSON Schema object")
		}
		if _, isMap := schema.(map[string]any); !isMap {
			return nil, badRequest("text.format.schema must be a JSON Schema object")
		}
		jsonSchema := map[string]any{}
		for key, value := range format {
			if key != "type" {
				jsonSchema[key] = value
			}
		}
		return map[string]any{"type": "json_schema", "json_schema": jsonSchema}, nil
	}
	return format, nil
}

// functionCallOutputToText 对应 _function_call_output_to_text：字符串原样返回，
// 其他值序列化为 JSON（与 Python 的差异仅是分隔符空白，解析结果相同）。
func functionCallOutputToText(output any) string {
	if text, isStr := output.(string); isStr {
		return text
	}
	encoded, err := openai.PyDumps(output)
	if err != nil {
		return "null"
	}
	return encoded
}

// appendMessage 对应 _append_message：相邻的 assistant 项（可能夹着 function_call）
// 合并到同一个 Chat 回合，避免中间要求工具结果。
func appendMessage(messages *[]map[string]any, role string, content any) {
	last := len(*messages) - 1
	if role != "assistant" || last < 0 || (*messages)[last]["role"] != "assistant" {
		*messages = append(*messages, map[string]any{"role": role, "content": content})
		return
	}
	previous := (*messages)[last]["content"]
	if !pyTruthy(previous) {
		(*messages)[last]["content"] = content
		return
	}
	if previousText, isStr := previous.(string); isStr {
		if contentText, isStr := content.(string); isStr {
			(*messages)[last]["content"] = previousText + "\n" + contentText
			return
		}
	}
	merged := append(contentParts(previous), contentParts(content)...)
	(*messages)[last]["content"] = merged
}

func contentParts(value any) []any {
	if text, isStr := value.(string); isStr {
		return []any{map[string]any{"type": "text", "text": text}}
	}
	parts, _ := value.([]any)
	return parts
}

// pyStr 对应 f"{value}" 对 None / 字符串的格式化结果。
func pyStr(value any) string {
	switch t := value.(type) {
	case nil:
		return "None"
	case string:
		return t
	}
	return fmt.Sprint(value)
}

// pyFloat 对应 pydantic lax 模式下的 float 强制转换：数字、布尔、数字字符串。
func pyFloat(value any) (float64, bool) {
	switch t := value.(type) {
	case float64:
		return t, !math.IsNaN(t) && !math.IsInf(t, 0)
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		f, err := strconv.ParseFloat(t.String(), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// pyInt 对应 pydantic lax 模式下的 int 强制转换；返回值的 kind/msg 是 pydantic 的错误类型与文案。
func pyInt(value any) (int, string, string) {
	switch t := value.(type) {
	case int:
		return t, "", ""
	case int64:
		return int(t), "", ""
	case json.Number:
		i, err := strconv.ParseInt(t.String(), 10, 64)
		if err != nil {
			return 0, "int_parsing", "Input should be a valid integer, got a number that failed to parse as an integer"
		}
		return int(i), "", ""
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) || t != math.Trunc(t) || t > math.MaxInt || t < math.MinInt {
			if !math.IsNaN(t) && !math.IsInf(t, 0) && t != math.Trunc(t) {
				return 0, "int_from_float", "Input should be a valid integer, got a number with a fractional part"
			}
			return 0, "int_type", "Input should be a valid integer"
		}
		return int(t), "", ""
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return 0, "int_parsing", "Input should be a valid integer, got a string that failed to parse as an integer"
		}
		return int(i), "", ""
	}
	return 0, "int_type", "Input should be a valid integer"
}

// pyBool 对应 pydantic lax 模式下的 bool 强制转换：布尔、0/1、
// "true"/"false"/"1"/"0"/"on"/"off"/"yes"/"no"（忽略大小写与首尾空白）。
func pyBool(value any) (bool, string) {
	switch t := value.(type) {
	case bool:
		return t, ""
	case float64:
		switch t {
		case 1:
			return true, ""
		case 0:
			return false, ""
		}
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true", "1", "on", "yes":
			return true, ""
		case "false", "0", "off", "no":
			return false, ""
		}
	}
	return false, "Input should be a valid boolean"
}
