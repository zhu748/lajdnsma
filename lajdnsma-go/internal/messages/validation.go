package messages

// validation.go 移植自 Python 项目的 app/utils/protocol_validation.py 与 app/utils/chat_requests.py：
//   - protocol_validation.py：object_value / array_value / string_value / function_arguments /
//     tool_metadata / register_call / tool_result_name
//   - chat_requests.py：normalize_chat_messages
// Python 侧抛出的 ValueError 在 HTTP 层被映射为 400
// （app/api/chat_routes.py：except ValueError → HTTPException(status_code=400, detail=str(exc))），
// 这里统一用 ValidationError 携带状态码与原文文案。

import (
	"encoding/json"
	"fmt"
	"strings"

	"lajdnsma-go/internal/core"
)

// ValidationError 对应 Python 侧由 normalize_chat_messages / convert_openai_messages 抛出的
// ValueError；Web 层按 Status 映射 HTTP 状态（400），Msg 即 Python 的 str(exc)。
type ValidationError struct {
	Status int
	Msg    string
}

func (e *ValidationError) Error() string { return e.Msg }

func validationError(format string, args ...any) *ValidationError {
	return &ValidationError{Status: 400, Msg: fmt.Sprintf(format, args...)}
}

// objectValue 对应 protocol_validation.object_value。
func objectValue(value any, field string) (map[string]any, error) {
	m, ok := asMap(value)
	if !ok {
		return nil, validationError("%s must be an object", field)
	}
	return m, nil
}

// arrayValue 对应 protocol_validation.array_value。
func arrayValue(value any, field string) ([]any, error) {
	s, ok := value.([]any)
	if !ok {
		return nil, validationError("%s must be an array", field)
	}
	return s, nil
}

// stringValue 对应 protocol_validation.string_value。
func stringValue(value any, field string, nonempty bool) (string, error) {
	s, ok := value.(string)
	if !ok || (nonempty && pyStrip(s) == "") {
		desc := "a string"
		if nonempty {
			desc = "a non-empty string"
		}
		return "", validationError("%s must be %s", field, desc)
	}
	return s, nil
}

// functionArguments 对应 protocol_validation.function_arguments：
// 字符串原样返回（但必须是合法的 JSON 对象），非字符串则序列化为 JSON 字符串。
func functionArguments(value any) (string, error) {
	if raw, ok := value.(string); ok {
		var parsed any
		if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
			return "", validationError("Function arguments must be valid JSON")
		}
		// 合法但非对象的 JSON（数组/数字/null 等）与 Python 一样报 “must be an object”。
		if _, isMap := asMap(parsed); !isMap {
			return "", validationError("Function arguments must be an object")
		}
		return raw, nil
	}
	m, err := objectValue(value, "Function arguments")
	if err != nil {
		return "", err
	}
	// 与 Python json.dumps(ensure_ascii=False) 对齐：不转义 HTML 与非 ASCII。
	encoded, err := core.MarshalJSON(m)
	if err != nil {
		// Python 的 json.dumps(allow_nan=False) 同样拒绝非有限数字。
		return "", &ValidationError{Status: 400, Msg: err.Error()}
	}
	return string(encoded), nil
}

// toolMetadata 对应 protocol_validation.tool_metadata。
func toolMetadata(value any) error {
	extra, err := objectValue(value, "extra_content")
	if err != nil {
		return err
	}
	google, err := objectValue(getDefault(extra, "google", map[string]any{}), "extra_content.google")
	if err != nil {
		return err
	}
	for _, key := range []string{"thought_signature", "thoughtSignature"} {
		if raw, has := google[key]; has {
			if _, err := stringValue(raw, key, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// registerCall 对应 protocol_validation.register_call。
func registerCall(names map[string]string, callID, name any) error {
	id, err := stringValue(callID, "Tool call ID", true)
	if err != nil {
		return err
	}
	fn, err := stringValue(name, "Function name", true)
	if err != nil {
		return err
	}
	if _, exists := names[id]; exists {
		return validationError("Tool call IDs must be unique within the conversation")
	}
	names[id] = fn
	return nil
}

// toolResultName 对应 protocol_validation.tool_result_name。
func toolResultName(names map[string]string, callID any) (string, error) {
	id, err := stringValue(callID, "Tool result call ID", true)
	if err != nil {
		return "", err
	}
	name, ok := names[id]
	if !ok {
		return "", validationError("Tool result must reference a preceding function call; send the complete history")
	}
	return name, nil
}

// getDefault 复刻 dict.get(key, default)。
func getDefault(m map[string]any, key string, fallback any) any {
	if v, has := m[key]; has {
		return v
	}
	return fallback
}

var chatRoles = map[string]bool{"system": true, "developer": true, "user": true, "assistant": true, "tool": true}

// NormalizeChatMessages 移植自 app/utils/chat_requests.py 的 normalize_chat_messages，
// 并把归一化结果原地写回 messages 的每个元素（Python 返回新列表，但不修改调用方传入的 dict）。
func NormalizeChatMessages(messages []map[string]any) error {
	normalized, err := NormalizeChatMessagesCopy(messages)
	if err != nil {
		return err
	}
	copy(messages, normalized)
	return nil
}

// NormalizeChatMessagesCopy 与 Python 的 normalize_chat_messages 返回值一致：返回新的消息列表，
// 每条消息是原 dict 的浅拷贝；content 为分块数组的消息被折叠为字符串，tool_calls 被逐项校验与补全，
// tool 消息补充 name（由前面 assistant 的 tool_calls 解析）。
func NormalizeChatMessagesCopy(messages []map[string]any) ([]map[string]any, error) {
	normalized := make([]map[string]any, 0, len(messages))
	names := map[string]string{}
	for _, source := range messages {
		original, err := objectValue(source, "Message")
		if err != nil {
			return nil, err
		}
		message := cloneMapShallow(original)
		role := message["role"]
		if r, ok := role.(string); !ok || !chatRoles[r] {
			return nil, validationError("Unsupported Chat message role")
		}
		content := message["content"]
		if content != nil {
			if _, isString := content.(string); !isString {
				blocks, err := arrayValue(content, "Message content")
				if err != nil {
					return nil, err
				}
				texts := make([]string, 0, len(blocks))
				for _, raw := range blocks {
					part, err := objectValue(raw, "Content block")
					if err != nil {
						return nil, err
					}
					switch kind := part["type"]; {
					case kind == "text":
						text, err := stringValue(part["text"], "Content text", false)
						if err != nil {
							return nil, err
						}
						texts = append(texts, text)
					case kind == "image_url" && role != "tool":
						image, err := objectValue(part["image_url"], "image_url")
						if err != nil {
							return nil, err
						}
						if _, err := stringValue(image["url"], "Image URL", true); err != nil {
							return nil, err
						}
					default:
						return nil, validationError("Unsupported Chat content type")
					}
				}
				if role == "tool" {
					message["content"] = strings.Join(texts, "\n")
				}
			}
		}

		if calls := message["tool_calls"]; calls != nil {
			callList, err := arrayValue(calls, "tool_calls")
			if err != nil {
				return nil, err
			}
			if len(callList) > 0 && role != "assistant" {
				return nil, validationError("tool_calls must be in assistant messages")
			}
			normalizedCalls := make([]any, 0, len(callList))
			for _, rawCall := range callList {
				callOriginal, err := objectValue(rawCall, "Tool call")
				if err != nil {
					return nil, err
				}
				call := cloneMapShallow(callOriginal)
				functionOriginal, err := objectValue(call["function"], "Tool function")
				if err != nil {
					return nil, err
				}
				function := cloneMapShallow(functionOriginal)
				// Python 用 call.get("type", "function")：缺省视为 "function"，显式 null 仍非法。
				if callType, hasType := call["type"]; hasType && callType != "function" {
					return nil, validationError("Only function tool calls are supported")
				}
				if err := registerCall(names, call["id"], function["name"]); err != nil {
					return nil, err
				}
				arguments, err := functionArguments(getDefault(function, "arguments", "{}"))
				if err != nil {
					return nil, err
				}
				function["arguments"] = arguments
				call["function"] = function
				if extra := call["extra_content"]; extra != nil {
					if err := toolMetadata(extra); err != nil {
						return nil, err
					}
				}
				normalizedCalls = append(normalizedCalls, call)
			}
			message["tool_calls"] = normalizedCalls
		}

		if role == "tool" {
			name, err := toolResultName(names, message["tool_call_id"])
			if err != nil {
				return nil, err
			}
			message["name"] = name
			// 只有 tool 消息会把缺失的 content 归一为空字符串（Python 在 role == "tool" 分支内赋值）。
			if content == nil {
				message["content"] = ""
			}
		}
		normalized = append(normalized, message)
	}
	return normalized, nil
}
