// Package anthropic 对应 app/utils/anthropic_requests.py、anthropic_stream.py 以及
// protocol_nonstream.py 中的 Anthropic 响应构造：把 Anthropic /v1/messages 请求转换为
// OpenAI ChatCompletionRequest，并把上游（OpenAI Chat Completions 形态的）响应转换为 Anthropic
// Messages 响应（非流式 JSON 与 SSE 事件流）。
//
// 错误形态与 Python 一致：
//   - 转换器内部的 ValueError → *openai.ValueError（HTTP 400，Anthropic 错误体）；
//   - Python 中由 FastAPI/pydantic 在构造 ChatCompletionRequest 时报出的字段错误 →
//     *RequestValidationError（HTTP 422，FastAPI 默认的 {"detail": [...]} 结构）。
package anthropic

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/upstreamerr"
)

// GeminiMaxThinkingBudget 对应 GEMINI_MAX_THINKING_BUDGET。
const GeminiMaxThinkingBudget = 24576

// pydanticErrorsURL 是 pydantic 2.14 错误项里 url 字段的前缀。
const pydanticErrorsURL = "https://errors.pydantic.dev/2.14/v/"

// RequestValidationError 对应 protocol_handlers._normalize_protocol_request 把 pydantic
// ValidationError 包装成的 fastapi.exceptions.RequestValidationError：HTTP 422，响应体保持
// FastAPI 默认的 {"detail": [...]} 结构（每个项含 type / loc / msg / input / url）。
type RequestValidationError struct {
	Detail []map[string]any
}

func (e *RequestValidationError) Error() string {
	parts := make([]string, 0, len(e.Detail))
	for _, item := range e.Detail {
		parts = append(parts, strings.Join(locStrings(item["loc"]), ".")+": "+core.AsString(item["msg"]))
	}
	return fmt.Sprintf("%d validation error(s) for ChatCompletionRequest: %s", len(e.Detail), strings.Join(parts, "; "))
}

// HTTPBody 返回 FastAPI 默认的 422 响应体。
func (e *RequestValidationError) HTTPBody() map[string]any {
	return map[string]any{"detail": e.Detail}
}

func locStrings(loc any) []string {
	parts := []string{}
	for _, part := range core.AsSlice(loc) {
		parts = append(parts, pyFormat(part))
	}
	return parts
}

func ve(format string, args ...any) error {
	return &openai.ValueError{Message: fmt.Sprintf(format, args...)}
}

// ErrorResponse 对应 app/utils/errors.py anthropic_error_response(message, error_type=None, status_code=None)：
// {"type": "error", "error": {"type": ..., "message": ...}}，errorType 为空时按状态码推导。
func ErrorResponse(message, errorType string, statusCode int) map[string]any {
	return upstreamerr.AnthropicErrorResponse(message, errorType, statusCode)
}

// ErrorBody 对应 _handle_protocol_request 的异常分支：把 ConvertRequest 的错误映射为 HTTP 状态码与响应体。
//   - *openai.ValueError      → 400，Anthropic invalid_request_error 错误体；
//   - *RequestValidationError → 422，FastAPI 默认 {"detail": [...]}；
//   - 其它错误                → 500，Anthropic api_error 错误体。
func ErrorBody(err error) (int, map[string]any) {
	var valueErr *openai.ValueError
	if errors.As(err, &valueErr) {
		return 400, ErrorResponse(valueErr.Message, "", 400)
	}
	var requestErr *RequestValidationError
	if errors.As(err, &requestErr) {
		return 422, requestErr.HTTPBody()
	}
	return 500, ErrorResponse(err.Error(), "", 500)
}

// ConvertRequest 对应 claude_request_to_chat_request(payload)，并在其后补上 Python 中由
// pydantic 完成的 ChatCompletionRequest 字段校验（model / temperature / top_p / stream / stop / max_tokens）。
// source_protocol 固定为 "claude"，expose_reasoning 固定为 false（Python 即如此，Claude 客户端不会收到思维链）。
// 与 Python 一样，这里不解析模型别名（别名解析发生在 protocol_handlers._resolve_claude_model_alias，
// 见 ResolveModelAlias）。
func ConvertRequest(ctx context.Context, payload map[string]any) (*core.ChatCompletionRequest, error) {
	_ = ctx
	if payload == nil {
		payload = map[string]any{}
	}
	messages := []map[string]any{}
	toolUseIDToName := map[string]string{}

	systemText, err := claudeSystemToText(payload["system"])
	if err != nil {
		return nil, err
	}
	if systemText != "" {
		messages = append(messages, map[string]any{"role": "system", "content": systemText})
	}

	rawMessages, hasMessages := payload["messages"]
	if !hasMessages {
		rawMessages = []any{}
	}
	messageList, err := openai.ArrayValue(rawMessages, "messages")
	if err != nil {
		return nil, err
	}
	for _, rawMessage := range messageList {
		message, err := openai.ObjectValue(rawMessage, "Message")
		if err != nil {
			return nil, err
		}
		role := any("user")
		if v, ok := message["role"]; ok {
			role = v
		}
		roleStr, isStr := role.(string)
		if !isStr || (roleStr != "user" && roleStr != "assistant") {
			return nil, ve("Messages roles must be user or assistant")
		}
		content := any("")
		if v, ok := message["content"]; ok {
			content = v
		}
		if text, isStr := content.(string); isStr {
			if strings.TrimSpace(text) != "" {
				messages = append(messages, map[string]any{"role": roleStr, "content": text})
			}
			continue
		}
		blocks, err := openai.ArrayValue(content, "Message content")
		if err != nil {
			return nil, err
		}
		contentParts := []any{}
		toolCalls := []any{}
		appendContentMessage := func() {
			if len(contentParts) == 0 {
				return
			}
			body := any(contentParts)
			if len(contentParts) == 1 {
				if part, ok := contentParts[0].(map[string]any); ok && part["type"] == "text" {
					body = part["text"]
				}
			}
			messages = append(messages, map[string]any{"role": roleStr, "content": body})
			contentParts = []any{}
		}
		buildToolResultMessage := func(item map[string]any) (map[string]any, error) {
			toolUseID := item["tool_use_id"]
			callID, err := openai.StringValue(toolUseID, "Tool result call ID", true)
			if err != nil {
				return nil, err
			}
			name, err := openai.ToolResultName(toolUseIDToName, callID)
			if err != nil {
				return nil, err
			}
			resultContent := any("")
			if v, ok := item["content"]; ok {
				resultContent = v
			}
			text, err := claudeToolResultContentToText(resultContent)
			if err != nil {
				return nil, err
			}
			toolMessage := map[string]any{"role": "tool", "tool_call_id": toolUseID, "content": text}
			if v, ok := item["is_error"]; ok {
				isError, isBool := v.(bool)
				if !isBool {
					return nil, ve("tool_result.is_error must be a boolean")
				}
				if isError {
					toolMessage["content"] = strings.TrimRightFunc("[tool_result_error]\n"+text, unicode.IsSpace)
				}
			}
			toolMessage["name"] = name
			return toolMessage, nil
		}

		for _, raw := range blocks {
			item, err := openai.ObjectValue(raw, "Content block")
			if err != nil {
				return nil, err
			}
			itemType, err := openai.StringValue(item["type"], "Content block type", false)
			if err != nil {
				return nil, err
			}
			switch itemType {
			case "text":
				textValue := any("")
				if v, ok := item["text"]; ok {
					textValue = v
				}
				text, err := openai.StringValue(textValue, "Content text", false)
				if err != nil {
					return nil, err
				}
				if text != "" {
					contentParts = append(contentParts, map[string]any{"type": "text", "text": text})
				}
			case "thinking", "redacted_thinking":
				// 不透明的推理历史不是普通的 assistant 文本。
			case "image":
				imagePart, err := claudeImageToOpenAIImage(item)
				if err != nil {
					return nil, err
				}
				contentParts = append(contentParts, imagePart)
			case "tool_use":
				if roleStr != "assistant" {
					return nil, ve("tool_use blocks must be in assistant messages")
				}
				toolID, err := openai.StringValue(item["id"], "Tool call ID", true)
				if err != nil {
					return nil, err
				}
				toolName, err := openai.StringValue(item["name"], "Function name", true)
				if err != nil {
					return nil, err
				}
				if err := openai.RegisterCall(toolUseIDToName, toolID, toolName); err != nil {
					return nil, err
				}
				toolInput, hasInput := item["input"]
				if !hasInput {
					toolInput = map[string]any{}
				}
				arguments, err := functionArguments(toolInput)
				if err != nil {
					return nil, err
				}
				toolCall := map[string]any{
					"id":       toolID,
					"type":     "function",
					"function": map[string]any{"name": toolName, "arguments": arguments},
				}
				thoughtSignature := item["thought_signature"]
				if !pyTruthy(thoughtSignature) {
					thoughtSignature = item["thoughtSignature"]
				}
				if pyTruthy(thoughtSignature) {
					if _, err := openai.StringValue(thoughtSignature, "thought_signature", false); err != nil {
						return nil, err
					}
					toolCall["extra_content"] = map[string]any{"google": map[string]any{"thought_signature": thoughtSignature}}
				}
				toolCalls = append(toolCalls, toolCall)
			case "tool_result":
				if roleStr != "user" || len(contentParts) > 0 {
					return nil, ve("tool_result blocks must precede other content in user messages")
				}
				toolMessage, err := buildToolResultMessage(item)
				if err != nil {
					return nil, err
				}
				messages = append(messages, toolMessage)
			default:
				return nil, ve("Unsupported Messages content type: %s", itemType)
			}
		}

		if roleStr != "assistant" {
			appendContentMessage()
		}
		if len(toolCalls) > 0 {
			assistantMessage := map[string]any{"role": "assistant", "content": nil, "tool_calls": toolCalls}
			if roleStr == "assistant" && len(contentParts) > 0 {
				if len(contentParts) == 1 {
					if part, ok := contentParts[0].(map[string]any); ok && part["type"] == "text" {
						assistantMessage["content"] = part["text"]
					}
				}
				if assistantMessage["content"] == nil {
					assistantMessage["content"] = contentParts
				}
			}
			messages = append(messages, assistantMessage)
		} else if roleStr == "assistant" {
			appendContentMessage()
		}
	}

	mappedToolChoice, err := claudeToolChoiceToOpenAI(payload["tool_choice"])
	if err != nil {
		return nil, err
	}

	rawTools := payload["tools"]
	if rawTools == nil {
		rawTools = []any{}
	}
	toolList, err := openai.ArrayValue(rawTools, "tools")
	if err != nil {
		return nil, err
	}
	openaiTools := []map[string]any{}
	for _, raw := range toolList {
		tool, err := openai.ObjectValue(raw, "Tool")
		if err != nil {
			return nil, err
		}
		if _, err := openai.StringValue(tool["name"], "Tool name", true); err != nil {
			return nil, err
		}
		inputSchema, hasSchema := tool["input_schema"]
		if !hasSchema {
			inputSchema = map[string]any{}
		}
		if _, err := openai.ObjectValue(inputSchema, "Tool input_schema"); err != nil {
			return nil, err
		}
		toolType, isStr := tool["type"].(string)
		if tool["type"] != nil && (!isStr || toolType != "custom") {
			return nil, ve("Only custom function tools are supported")
		}
		if pyTruthy(tool["name"]) {
			openaiTools = append(openaiTools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        tool["name"],
					"description": tool["description"],
					"parameters":  inputSchema,
				},
			})
		}
	}

	enableThinking := false
	thinkingBudget := 0
	exposeReasoning := false
	if thinkingConfig, ok := payload["thinking"]; ok && thinkingConfig != nil {
		config, err := openai.ObjectValue(thinkingConfig, "thinking")
		if err != nil {
			return nil, err
		}
		thinkingType, isStr := config["type"].(string)
		if !isStr || (thinkingType != "enabled" && thinkingType != "disabled") {
			return nil, ve("Only enabled/disabled thinking is supported")
		}
		if thinkingType == "enabled" {
			budget, isInt := pyInt(config["budget_tokens"])
			if !isInt || budget <= 0 {
				return nil, ve("thinking.budget_tokens must be a positive integer")
			}
			enableThinking = true
			thinkingBudget = clampGeminiThinkingBudget(budget)
		}
	}

	fields, requestErr := validateSchemaFields(payload)
	if requestErr != nil {
		return nil, requestErr
	}

	if len(openaiTools) == 0 {
		openaiTools = nil
	}
	n, zero := 1, 0.0
	var parallelToolCalls *bool
	if choice, isMap := payload["tool_choice"].(map[string]any); isMap {
		if v, ok := choice["disable_parallel_tool_use"]; ok {
			// Python 语义（anthropic_requests.py:290-294）：
			// parallel_tool_calls = not disable_parallel_tool_use。
			disable, isBool := v.(bool)
			if isBool {
				enabled := !disable
				parallelToolCalls = &enabled
			}
		}
	}
	return &core.ChatCompletionRequest{
		Model:            fields.model,
		Messages:         messages,
		Temperature:      &fields.temperature,
		TopP:             fields.topP,
		N:                &n,
		Stream:           fields.stream,
		Stop:             fields.stop,
		MaxTokens:        fields.maxTokens,
		PresencePenalty:  &zero,
		FrequencyPenalty: &zero,
		ThinkingBudget:   &thinkingBudget,
		EnableThinking:   &enableThinking,
		ExposeReasoning:  exposeReasoning,
		// Python 的 claude_request_to_chat_request 总是显式传入 expose_reasoning=False，
		// 因此 Claude 协议的响应不带 reasoning_content（也就不会生成 thinking 块）。
		ExposeReasoningProvided: true,
		Tools:                   openaiTools,
		ToolChoice:              mappedToolChoice,
		ParallelToolCalls:       parallelToolCalls,
		SourceProtocol:          "claude",
	}, nil
}

// ---- 字段级校验（对应 pydantic 对 ChatCompletionRequest 的 lax 校验） ----

type validatedFields struct {
	model       string
	temperature float64
	topP        *float64
	stream      bool
	stop        any
	maxTokens   *int
}

type schemaValidator struct {
	detail []map[string]any
}

func (v *schemaValidator) add(errType string, loc []any, msg string, input any, ctx map[string]any) {
	item := map[string]any{"type": errType, "loc": loc, "msg": msg, "input": input, "url": pydanticErrorsURL + errType}
	if ctx != nil {
		item["ctx"] = ctx
	}
	v.detail = append(v.detail, item)
}

// validateSchemaFields 复刻 Python 中 ChatCompletionRequest(...) 构造时的 pydantic 校验：
// model: str；temperature: float = 0.7；top_p: Optional[float]；stream: bool = False；
// stop: Optional[Union[str, List[str]]]（来自 stop_sequences）；max_tokens: Optional[int] (gt 0)。
// 错误按字段定义顺序汇总；没有错误时返回校验后的值。
func validateSchemaFields(payload map[string]any) (validatedFields, *RequestValidationError) {
	v := &schemaValidator{}
	out := validatedFields{}

	// model
	if raw, ok := payload["model"]; ok {
		if model, isStr := raw.(string); isStr {
			out.model = model
		} else {
			v.add("string_type", []any{"body", "model"}, "Input should be a valid string", raw, nil)
		}
	} else {
		v.add("string_type", []any{"body", "model"}, "Input should be a valid string", nil, nil)
	}

	// temperature（默认 0.7）
	if raw, ok := payload["temperature"]; ok {
		if f, cerr := coerceFloat(raw); cerr == nil {
			out.temperature = f
		} else {
			v.add(cerr.errType, []any{"body", "temperature"}, cerr.msg, raw, nil)
		}
	} else {
		out.temperature = 0.7
	}

	// top_p
	if raw, ok := payload["top_p"]; ok && raw != nil {
		if f, cerr := coerceFloat(raw); cerr == nil {
			out.topP = &f
		} else {
			v.add(cerr.errType, []any{"body", "top_p"}, cerr.msg, raw, nil)
		}
	}

	// stream（默认 false）
	if raw, ok := payload["stream"]; ok {
		if b, cerr := coerceBool(raw); cerr == nil {
			out.stream = b
		} else {
			v.add(cerr.errType, []any{"body", "stream"}, cerr.msg, raw, nil)
		}
	}

	// stop（stop_sequences）
	if raw, ok := payload["stop_sequences"]; ok && raw != nil {
		switch t := raw.(type) {
		case string:
			out.stop = t
		case []any:
			valid := true
			for i, item := range t {
				if _, isStr := item.(string); !isStr {
					valid = false
					v.add("string_type", []any{"body", "stop", "list[str]", i}, "Input should be a valid string", item, nil)
				}
			}
			if valid {
				out.stop = t
			}
		default:
			v.add("string_type", []any{"body", "stop", "str"}, "Input should be a valid string", raw, nil)
			v.add("list_type", []any{"body", "stop", "list[str]"}, "Input should be a valid list", raw, nil)
		}
	}

	// max_tokens
	if raw, ok := payload["max_tokens"]; ok && raw != nil {
		if n, cerr := coerceInt(raw); cerr == nil {
			if n <= 0 {
				v.add("greater_than", []any{"body", "max_tokens"}, "Input should be greater than 0", raw, map[string]any{"gt": 0})
			} else {
				out.maxTokens = &n
			}
		} else {
			v.add(cerr.errType, []any{"body", "max_tokens"}, cerr.msg, raw, nil)
		}
	}

	if len(v.detail) > 0 {
		return out, &RequestValidationError{Detail: v.detail}
	}
	return out, nil
}

type coercionError struct {
	errType string
	msg     string
}

// coerceFloat 复刻 pydantic lax 模式下 float 字段的取值：str 走 Python float()，bool 当 0/1，数值直接用。
func coerceFloat(raw any) (float64, *coercionError) {
	switch t := raw.(type) {
	case string:
		if f, ok := pyFloat(t); ok {
			return f, nil
		}
		return 0, &coercionError{"float_parsing", "Input should be a valid number, unable to parse string as a number"}
	case bool:
		if t {
			return 1, nil
		}
		return 0, nil
	case float64:
		if math.IsInf(t, 0) || math.IsNaN(t) {
			return 0, &coercionError{"float_type", "Input should be a valid number"}
		}
		return t, nil
	case int:
		return float64(t), nil
	case int64:
		return float64(t), nil
	}
	return 0, &coercionError{"float_type", "Input should be a valid number"}
}

// coerceInt 复刻 pydantic lax 模式下 int 字段的取值（max_tokens）：str 走 Python int()，
// bool 当 0/1，整数数值直接用，带小数的数值报 int_from_float。
func coerceInt(raw any) (int, *coercionError) {
	parseSize := &coercionError{"int_parsing_size", "Unable to parse input string as an integer, exceeded maximum size"}
	switch t := raw.(type) {
	case string:
		if n, ok := pyIntFromString(t); ok {
			return n, nil
		}
		return 0, &coercionError{"int_parsing", "Input should be a valid integer, unable to parse string as an integer"}
	case bool:
		if t {
			return 1, nil
		}
		return 0, nil
	case float64:
		if math.IsInf(t, 0) || math.IsNaN(t) {
			return 0, parseSize
		}
		if t != math.Trunc(t) {
			return 0, &coercionError{"int_from_float", "Input should be a valid integer, got a number with a fractional part"}
		}
		if t >= 9.223372036854776e18 || t < -9.223372036854776e18 {
			return 0, parseSize
		}
		return int(t), nil
	case int:
		return t, nil
	case int64:
		return int(t), nil
	}
	return 0, &coercionError{"int_type", "Input should be a valid integer"}
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// pyFloat 解析 Python float(s) 可接受的字符串。
func pyFloat(s string) (float64, bool) {
	t := strings.TrimSpace(s)
	if t == "" || strings.ContainsAny(t, "xX") {
		return 0, false
	}
	if strings.Contains(t, "_") {
		if !underscoreBetweenDigits(t) {
			return 0, false
		}
		t = strings.ReplaceAll(t, "_", "")
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// pyIntFromString 解析 Python int(s) 可接受的字符串（纯十进制整数，允许正负号与数字间下划线）。
// Python 的 int 没有上限；超出 int64 时截断到 int64 边界（唯一可表示的近似值）。
func pyIntFromString(s string) (int, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, false
	}
	if strings.Contains(t, "_") {
		if !underscoreBetweenDigits(t) {
			return 0, false
		}
		t = strings.ReplaceAll(t, "_", "")
	}
	if !isDecimalInt(t) {
		return 0, false
	}
	n, err := strconv.ParseInt(t, 10, 64)
	if err != nil {
		if strings.HasPrefix(t, "-") {
			return math.MinInt64, true
		}
		return math.MaxInt64, true
	}
	return int(n), true
}

func isDecimalInt(s string) bool {
	body := s
	if strings.HasPrefix(body, "+") || strings.HasPrefix(body, "-") {
		body = body[1:]
	}
	return isAllDigits(body)
}

// underscoreBetweenDigits 判断字符串里的每个下划线是否都夹在两个数字之间（Python 数字字面量规则）。
func underscoreBetweenDigits(s string) bool {
	for i, r := range s {
		if r != '_' {
			continue
		}
		if i == 0 || i+1 >= len(s) {
			return false
		}
		if !isDigitByte(s[i-1]) || !isDigitByte(s[i+1]) {
			return false
		}
	}
	return true
}

func isDigitByte(b byte) bool { return b >= '0' && b <= '9' }

// coerceBool 复刻 pydantic lax 模式下 bool 字段的取值：bool 本身；0/1 的数值；
// 字符串（不去空白、不区分大小写）true/false/1/0/on/off/yes/no/t/f/y/n。
func coerceBool(raw any) (bool, *coercionError) {
	switch t := raw.(type) {
	case bool:
		return t, nil
	case float64:
		if t == 0 {
			return false, nil
		}
		if t == 1 {
			return true, nil
		}
		return false, &coercionError{"bool_parsing", "Input should be a valid boolean, unable to interpret input"}
	case string:
		switch strings.ToLower(t) {
		case "true", "1", "on", "yes", "t", "y":
			return true, nil
		case "false", "0", "off", "no", "f", "n":
			return false, nil
		}
		return false, &coercionError{"bool_parsing", "Input should be a valid boolean, unable to interpret input"}
	case int:
		if t == 0 {
			return false, nil
		}
		if t == 1 {
			return true, nil
		}
		return false, &coercionError{"bool_parsing", "Input should be a valid boolean, unable to interpret input"}
	}
	return false, &coercionError{"bool_type", "Input should be a valid boolean"}
}

// ---- 工具函数 ----

// pyInt 判断值是否为 Python 意义上的 int（bool 不算），并返回其数值。
func pyInt(v any) (int64, bool) {
	switch t := v.(type) {
	case bool:
		return 0, false
	case int:
		return int64(t), true
	case int64:
		return t, true
	case float64:
		if t != math.Trunc(t) || math.IsInf(t, 0) || math.IsNaN(t) {
			return 0, false
		}
		return int64(t), true
	}
	return 0, false
}

func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

func clampGeminiThinkingBudget(value int64) int {
	if value < 0 {
		return 0
	}
	if value > GeminiMaxThinkingBudget {
		return GeminiMaxThinkingBudget
	}
	return int(value)
}

// functionArguments 对应 function_arguments(object_value(tool_input, "tool_use.input"))：
// Claude 的 tool_use.input 必须是对象，这里把它序列化为 Python json.dumps 风格的字符串。
func functionArguments(value any) (string, error) {
	object, err := openai.ObjectValue(value, "tool_use.input")
	if err != nil {
		return "", err
	}
	dumped, derr := openai.PyDumps(object)
	if derr != nil {
		return "", ve("Out of range float values are not JSON compliant")
	}
	return dumped, nil
}

// claudeImageToOpenAIImage 对应 _claude_image_to_openai_image(item)。
func claudeImageToOpenAIImage(item map[string]any) (map[string]any, error) {
	source, err := openai.ObjectValue(item["source"], "Image source")
	if err != nil {
		return nil, err
	}
	sourceType, _ := source["type"].(string)
	if sourceType == "base64" {
		mediaTypeValue := any("image/png")
		if v, ok := source["media_type"]; ok {
			mediaTypeValue = v
		}
		mediaType, err := openai.StringValue(mediaTypeValue, "Image media_type", true)
		if err != nil {
			return nil, err
		}
		dataValue := any("")
		if v, ok := source["data"]; ok {
			dataValue = v
		}
		data, err := openai.StringValue(dataValue, "Image data", true)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": "data:" + mediaType + ";base64," + data},
		}, nil
	}
	if sourceType == "url" && pyTruthy(source["url"]) {
		url, err := openai.StringValue(source["url"], "Image URL", true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}, nil
	}
	return nil, ve("Unsupported image source; provide base64 data or a URL")
}

// claudeToolResultContentToText 对应 _claude_tool_result_content_to_text(content)。
func claudeToolResultContentToText(content any) (string, error) {
	if text, ok := content.(string); ok {
		return text, nil
	}
	items, err := openai.ArrayValue(content, "tool_result.content")
	if err != nil {
		return "", err
	}
	textParts := []string{}
	for _, raw := range items {
		if text, ok := raw.(string); ok {
			textParts = append(textParts, text)
			continue
		}
		item, isMap := raw.(map[string]any)
		if !isMap {
			return "", ve("Tool result blocks must be objects")
		}
		itemType, _ := item["type"].(string)
		switch {
		case itemType == "text" && pyTruthy(item["text"]):
			text, err := openai.StringValue(item["text"], "Tool result text", false)
			if err != nil {
				return "", err
			}
			textParts = append(textParts, text)
		case itemType == "image":
			// source = item.get("source") or {}
			source := map[string]any{}
			if s, ok := item["source"].(map[string]any); ok && len(s) > 0 {
				source = s
			}
			sourceType, _ := source["type"].(string)
			if sourceType == "url" && pyTruthy(source["url"]) {
				textParts = append(textParts, "[tool_result_image:url:"+pyFormat(source["url"])+"]")
			} else if sourceType == "base64" {
				mediaType := any("image/png")
				if v, ok := source["media_type"]; ok {
					mediaType = v
				}
				textParts = append(textParts, "[tool_result_image:"+pyFormat(mediaType)+":base64]")
			} else {
				dumped, _ := openai.PyDumps(item)
				textParts = append(textParts, dumped)
			}
		case itemType == "document":
			dumped, _ := openai.PyDumps(item)
			textParts = append(textParts, "[tool_result_document]\n"+dumped)
		default:
			dumped, _ := openai.PyDumps(item)
			textParts = append(textParts, dumped)
		}
	}
	filtered := make([]string, 0, len(textParts))
	for _, part := range textParts {
		if part != "" {
			filtered = append(filtered, part)
		}
	}
	return strings.Join(filtered, "\n"), nil
}

// claudeSystemToText 对应 _claude_system_to_text(system_value)。
func claudeSystemToText(systemValue any) (string, error) {
	if text, ok := systemValue.(string); ok {
		return text, nil
	}
	if systemValue == nil {
		return "", nil
	}
	items, err := openai.ArrayValue(systemValue, "system")
	if err != nil {
		return "", err
	}
	textParts := []string{}
	for _, raw := range items {
		if text, ok := raw.(string); ok {
			textParts = append(textParts, text)
			continue
		}
		item, isMap := raw.(map[string]any)
		if !isMap {
			return "", ve("System blocks must be text objects")
		}
		if itemType := item["type"]; itemType != nil {
			typeStr, isStr := itemType.(string)
			if !isStr || typeStr != "text" {
				return "", ve("Only text system blocks are supported")
			}
		}
		textValue := any("")
		if v, ok := item["text"]; ok {
			textValue = v
		}
		text, err := openai.StringValue(textValue, "System text", false)
		if err != nil {
			return "", err
		}
		textParts = append(textParts, text)
	}
	return strings.Join(textParts, "\n"), nil
}

// claudeToolChoiceToOpenAI 对应 _claude_tool_choice_to_openai(choice)。
func claudeToolChoiceToOpenAI(choice any) (any, error) {
	if choice == nil {
		return "auto", nil
	}
	if s, ok := choice.(string); ok {
		if s != "auto" && s != "none" {
			return nil, ve("Unsupported tool_choice")
		}
		return s, nil
	}
	choiceMap, err := openai.ObjectValue(choice, "tool_choice")
	if err != nil {
		return nil, err
	}
	choiceType, err := openai.StringValue(choiceMap["type"], "tool_choice.type", false)
	if err != nil {
		return nil, err
	}
	if v, ok := choiceMap["disable_parallel_tool_use"]; ok {
		if _, isBool := v.(bool); !isBool {
			return nil, ve("disable_parallel_tool_use must be a boolean")
		}
	}
	switch choiceType {
	case "none":
		return "none", nil
	case "auto":
		return "auto", nil
	case "any":
		return "required", nil
	case "tool":
		toolName, err := openai.StringValue(choiceMap["name"], "tool_choice.name", true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "function", "function": map[string]any{"name": toolName}}, nil
	}
	return nil, ve("Unsupported tool_choice")
}

// pyFormat 按照Python f-string 的方式把标量渲染成文本。
func pyFormat(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	}
	dumped, _ := openai.PyDumps(v)
	return dumped
}
