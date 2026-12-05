// 对应 app/utils/protocol_validation.py：协议适配层共用的输入校验；失败对应 HTTP 400。
package openai

import (
	"encoding/json"
	"errors"
	"strings"
)

// ValueError 对应 Python 的 ValueError：请求校验失败，由 HTTP 层转成 400，文案逐字使用 Message。
type ValueError struct {
	Message string
}

func (e *ValueError) Error() string { return e.Message }

// AsValidationError 判断 err 是否为请求校验错误（对应 except ValueError）。
func AsValidationError(err error) bool {
	var ve *ValueError
	return errors.As(err, &ve)
}

// ObjectValue 对应 object_value(value, field)。
func ObjectValue(value any, field string) (map[string]any, error) {
	m, ok := value.(map[string]any)
	if !ok {
		return nil, &ValueError{Message: field + " must be an object"}
	}
	return m, nil
}

// ArrayValue 对应 array_value(value, field)。
func ArrayValue(value any, field string) ([]any, error) {
	switch t := value.(type) {
	case []any:
		return t, nil
	case []map[string]any:
		return toAnySlice(t), nil
	}
	return nil, &ValueError{Message: field + " must be an array"}
}

// StringValue 对应 string_value(value, field, nonempty=False)。
func StringValue(value any, field string, nonempty bool) (string, error) {
	s, isStr := value.(string)
	if !isStr {
		return "", &ValueError{Message: field + " must be " + stringKind(nonempty)}
	}
	if nonempty && strings.TrimSpace(s) == "" {
		return "", &ValueError{Message: field + " must be " + stringKind(nonempty)}
	}
	return s, nil
}

func stringKind(nonempty bool) string {
	if nonempty {
		return "a non-empty string"
	}
	return "a string"
}

// FunctionArguments 对应 function_arguments(value)：
// 接受 JSON 对象或其序列化形式，且不改变参数类型；返回值总是 JSON 字符串。
func FunctionArguments(value any) (string, error) {
	if s, isStr := value.(string); isStr {
		parsed, err := decodeStrictJSON(s)
		if err != nil {
			return "", &ValueError{Message: "Function arguments must be valid JSON"}
		}
		if _, isObj := parsed.(map[string]any); !isObj {
			return "", &ValueError{Message: "Function arguments must be an object"}
		}
		return s, nil
	}
	obj, err := ObjectValue(value, "Function arguments")
	if err != nil {
		return "", err
	}
	b, err := pyDumps(obj)
	if err != nil {
		// 对应 json.dumps(..., allow_nan=False) 对非有限浮点数的报错。
		return "", &ValueError{Message: ErrNonFiniteJSON.Error()}
	}
	return b, nil
}

// decodeStrictJSON 对应 json.loads(text)：整个字符串必须恰好是一个 JSON 值（不允许尾随内容）。
func decodeStrictJSON(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	if dec.More() {
		return nil, errors.New("trailing data after JSON value")
	}
	return parsed, nil
}

// ToolMetadata 对应 tool_metadata(value)：校验 extra_content（含 google.thought_signature）。
func ToolMetadata(value any) (map[string]any, error) {
	extra, err := ObjectValue(value, "extra_content")
	if err != nil {
		return nil, err
	}
	google, has := extra["google"]
	if !has {
		google = map[string]any{}
	}
	googleMap, err := ObjectValue(google, "extra_content.google")
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"thought_signature", "thoughtSignature"} {
		if v, ok := googleMap[key]; ok {
			if _, err := StringValue(v, key, false); err != nil {
				return nil, err
			}
		}
	}
	return extra, nil
}

// RegisterCall 对应 register_call(names, call_id, name)：登记 tool_call → 函数名映射，ID 必须唯一。
func RegisterCall(names map[string]string, callID, name string) error {
	if _, err := StringValue(callID, "Tool call ID", true); err != nil {
		return err
	}
	if _, err := StringValue(name, "Function name", true); err != nil {
		return err
	}
	if _, exists := names[callID]; exists {
		return &ValueError{Message: "Tool call IDs must be unique within the conversation"}
	}
	names[callID] = name
	return nil
}

// ToolResultName 对应 tool_result_name(names, call_id)：tool 消息必须引用之前的 function call。
func ToolResultName(names map[string]string, callID string) (string, error) {
	if _, err := StringValue(callID, "Tool result call ID", true); err != nil {
		return "", err
	}
	name, ok := names[callID]
	if !ok {
		return "", &ValueError{Message: "Tool result must reference a preceding function call; send the complete history"}
	}
	return name, nil
}
