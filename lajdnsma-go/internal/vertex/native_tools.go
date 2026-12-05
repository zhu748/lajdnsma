// 对应 app/vertex/native_tools.py：无损工具消息与原生 Gen AI SDK 配置。

package vertex

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/stealth"
)

// NativeRequestError 对应 native_tools.NativeRequestError：客户端输入非法，
// 可安全地作为 HTTP 400 返回。
type NativeRequestError struct {
	Message string
}

// Error 实现 error 接口。
func (e *NativeRequestError) Error() string { return e.Message }

// nativeError 构造 NativeRequestError（对应 Python 的 f-string 消息）。
func nativeError(format string, args ...any) error {
	return &NativeRequestError{Message: fmt.Sprintf(format, args...)}
}

// asNativeRequestError 对应 `except NativeRequestError`。
func asNativeRequestError(err error) (*NativeRequestError, bool) {
	var target *NativeRequestError
	if errors.As(err, &target) {
		return target, true
	}
	return nil, false
}

// nativeObject 对应 _object(value, name)。
func nativeObject(value any, name string) (map[string]any, error) {
	if object, ok := value.(map[string]any); ok {
		return object, nil
	}
	return nil, nativeError("%s must be an object", name)
}

// functionCallParts 对应 function_call_parts：把 OpenAI tool_calls 转成 Gemini functionCall parts。
func functionCallParts(calls []map[string]any) ([]map[string]any, error) {
	parts := make([]map[string]any, 0, len(calls))
	for _, rawCall := range calls {
		call, err := nativeObject(rawCall, "tool_call")
		if err != nil {
			return nil, err
		}
		function, err := nativeObject(call["function"], "tool_call.function")
		if err != nil {
			return nil, err
		}
		callType := "function"
		if value, ok := call["type"].(string); ok && value != "" {
			callType = value
		}
		name := core.GetString(function, "name")
		if callType != "function" || name == "" {
			return nil, nativeError("Only named function tool calls are supported")
		}
		args := function["arguments"]
		if !truthy(args) {
			args = "{}"
		}
		if text, ok := args.(string); ok {
			var parsed any
			if err := json.Unmarshal([]byte(text), &parsed); err != nil {
				return nil, nativeError("Tool arguments must be valid JSON")
			}
			args = parsed
		}
		argsObject, err := nativeObject(args, "tool arguments")
		if err != nil {
			return nil, err
		}

		extra := core.AsMap(call["extra_content"])
		if extra == nil {
			extra = map[string]any{}
		}
		google := core.AsMap(extra["google"])
		if google == nil {
			google = map[string]any{}
		}
		signatureValue := google["thought_signature"]
		if !truthy(signatureValue) {
			signatureValue = google["thoughtSignature"]
		}
		var signature []byte
		if truthy(signatureValue) {
			text, ok := signatureValue.(string)
			if !ok {
				return nil, nativeError("thought_signature must be base64 encoded")
			}
			decoded, decodeErr := base64.StdEncoding.DecodeString(text)
			if decodeErr != nil {
				return nil, nativeError("thought_signature must be base64 encoded")
			}
			signature = decoded
		} else if len(parts) == 0 {
			// 外部历史没有提供方签名；SDK 接受该哨兵值作为 bytes，绝不替换真实签名。
			signature = []byte("skip_thought_signature_validator")
		}

		functionCall := map[string]any{"name": name, "args": argsObject}
		if id, ok := call["id"].(string); ok && id != "" {
			functionCall["id"] = id
		}
		part := map[string]any{"functionCall": functionCall}
		if signature != nil {
			part["thoughtSignature"] = base64.StdEncoding.EncodeToString(signature)
		}
		parts = append(parts, part)
	}
	return parts, nil
}

// truthy 对应 Python 的真值判断（用于 `value or default` 与 `if value`）。
func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

// functionResponsePart 对应 function_response_part：把 role=tool 消息转成 functionResponse part。
func functionResponsePart(message map[string]any, callNames map[string]string) (map[string]any, error) {
	callID := core.GetString(message, "tool_call_id")
	name := ""
	if callID != "" {
		name = callNames[callID]
	}
	if name == "" {
		name = core.GetString(message, "name")
	}
	if name == "" {
		return nil, nativeError("Tool result must reference a named function call")
	}
	content := message["content"]
	if text, ok := content.(string); ok {
		var parsed any
		if err := json.Unmarshal([]byte(text), &parsed); err == nil {
			content = parsed
		}
	}
	response, ok := content.(map[string]any)
	if !ok {
		response = map[string]any{"result": content}
	}
	functionResponse := map[string]any{"name": name, "response": response}
	if callID != "" {
		functionResponse["id"] = callID
	}
	return map[string]any{"functionResponse": functionResponse}, nil
}

// candidateToolCalls 对应 candidate_tool_calls：从候选内容中提取 OpenAI tool_calls。
func candidateToolCalls(candidate map[string]any, indexOffset *int) []map[string]any {
	content := core.GetMap(candidate, "content")
	parts := core.GetSlice(content, "parts")
	calls := make([]map[string]any, 0, len(parts))
	for _, rawPart := range parts {
		part := core.AsMap(rawPart)
		if part == nil {
			continue
		}
		function := core.GetMap(part, "functionCall")
		if function == nil {
			continue
		}
		name := core.GetString(function, "name")
		id := core.GetString(function, "id")
		if id == "" {
			id = stealth.GenOpenAIToolCallID(name)
		}
		args := function["args"]
		if args == nil {
			args = map[string]any{}
		}
		call := map[string]any{
			"id":   id,
			"type": "function",
			"function": map[string]any{
				"name":      name,
				"arguments": marshalJSON(args),
			},
		}
		if signature, ok := part["thoughtSignature"]; ok && truthy(signature) {
			call["extra_content"] = map[string]any{
				"google": map[string]any{"thought_signature": signature},
			}
		}
		if indexOffset != nil {
			call["index"] = *indexOffset + len(calls)
		}
		calls = append(calls, call)
	}
	return calls
}

// nativeRequestOptions 对应 native_request_options：翻译选项，禁止 SDK 自动执行工具。
func nativeRequestOptions(request *core.ChatCompletionRequest) (map[string]any, error) {
	config := map[string]any{}
	declarations := make([]any, 0, len(request.Tools))
	declaredNames := make([]string, 0, len(request.Tools))
	for _, rawTool := range request.Tools {
		tool, err := nativeObject(rawTool, "tool")
		if err != nil {
			return nil, err
		}
		function, err := nativeObject(tool["function"], "tool.function")
		if err != nil {
			return nil, err
		}
		name := core.GetString(function, "name")
		if core.GetString(tool, "type") != "function" || name == "" {
			return nil, nativeError("Native Vertex supports named function tools only")
		}
		declaration := map[string]any{"name": name}
		if description, ok := function["description"]; ok && description != nil {
			declaration["description"] = description
		}
		if parameters, ok := function["parameters"]; ok && parameters != nil {
			declaration["parametersJsonSchema"] = parameters
		}
		declarations = append(declarations, declaration)
		declaredNames = append(declaredNames, name)
	}
	if len(declarations) > 0 {
		config["tools"] = []any{map[string]any{"functionDeclarations": declarations}}
		config["automatic_function_calling"] = map[string]any{"disable": true}
	}

	choice := request.ToolChoice
	if choice != nil {
		var mode string
		var allowed any
		switch typed := choice.(type) {
		case string:
			if typed != "auto" && typed != "none" && typed != "required" {
				return nil, nativeError("Unsupported tool_choice")
			}
			mode = map[string]string{"auto": "AUTO", "none": "NONE", "required": "ANY"}[typed]
		case map[string]any:
			if core.GetString(typed, "type") != "function" {
				return nil, nativeError("Unsupported tool_choice")
			}
			function, err := nativeObject(typed["function"], "tool_choice.function")
			if err != nil {
				return nil, err
			}
			name := core.GetString(function, "name")
			if !containsString(declaredNames, name) {
				return nil, nativeError("tool_choice must reference a declared function")
			}
			mode = "ANY"
			allowed = []any{name}
		default:
			return nil, nativeError("Unsupported tool_choice")
		}
		if len(declarations) > 0 {
			config["tool_config"] = map[string]any{
				"function_calling_config": map[string]any{
					"mode":                   mode,
					"allowed_function_names": allowed,
				},
			}
		} else if text, ok := choice.(string); !ok || (text != "none" && text != "auto") {
			return nil, nativeError("tool_choice requires tools")
		}
	}

	responseFormat := request.ResponseFormat
	if responseFormat == nil {
		responseFormat = map[string]any{}
	}
	kind := core.GetString(responseFormat, "type")
	switch kind {
	case "json_object", "json_schema":
		config["response_mime_type"] = "application/json"
		if kind == "json_schema" {
			jsonSchema, err := nativeObject(responseFormat["json_schema"], "json_schema")
			if err != nil {
				return nil, err
			}
			schema, err := nativeObject(jsonSchema["schema"], "json_schema.schema")
			if err != nil {
				return nil, err
			}
			config["response_json_schema"] = schema
		}
	case "", "text":
	default:
		return nil, nativeError("Unsupported response_format")
	}

	thinking := map[string]any{}
	if request.ThinkingBudget != nil {
		thinking["thinking_budget"] = *request.ThinkingBudget
	} else if budget, ok := thinkingBudgetForEffort(request.ReasoningEffort); ok {
		thinking["thinking_budget"] = budget
	}
	if request.ExposeReasoning {
		thinking["include_thoughts"] = true
	}
	if len(thinking) > 0 {
		config["thinking_config"] = thinking
	}
	return config, nil
}

// thinkingBudgetForEffort 对应 {"low": 1024, "medium": 8192, "high": 24576}[effort]。
func thinkingBudgetForEffort(effort string) (int, bool) {
	switch effort {
	case "low":
		return 1024, true
	case "medium":
		return 8192, true
	case "high":
		return 24576, true
	}
	return 0, false
}
