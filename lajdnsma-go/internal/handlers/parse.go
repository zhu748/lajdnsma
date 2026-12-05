// Package handlers 对应 Python 侧的 app/api/*_routes.py：HTTP 入口层，
// 只负责解析请求、调用 orchestrator/dashboard、写出响应。
package handlers

import (
	"context"
	"fmt"
	"net/http"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/upstreamerr"
	"lajdnsma-go/internal/web"
)

// ValidationErrors 对应 FastAPI 422 的 {"detail": [...]}。
type ValidationErrors struct {
	Detail []map[string]any
}

func (e *ValidationErrors) Error() string { return "validation error" }

func validationError(kind string, loc []any, msg string, input any) *ValidationErrors {
	return &ValidationErrors{Detail: []map[string]any{{
		"type":  kind,
		"loc":   loc,
		"msg":   msg,
		"input": input,
	}}}
}

// WriteValidation 写出 422（FastAPI 默认形状）。
// Python 侧 Starlette 以 allow_nan=False 序列化 422：当 input 是
// NaN / Infinity 这类 CPython 常量时抛 ValueError，请求最终由全局异常
// 处理器兜底成 500 {"message":"Internal Server Error. Please retry later.",
// "type":"internal_error"}。Go 的 encoding/json 拒绝非 JSON 字面量时
// 报同样的错，这里据此复现该 500（错误体见 app/main.py:253-266）。
func WriteValidation(w http.ResponseWriter, err *ValidationErrors) {
	for _, detail := range err.Detail {
		if invalidValidationString(detail) {
			WriteInternalError(w, "序列化 422 校验错误失败")
			return
		}
	}
	body, mErr := core.MarshalJSON(map[string]any{"detail": err.Detail})
	if mErr != nil {
		WriteInternalError(w, "序列化 422 校验错误失败")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnprocessableEntity)
	_, _ = w.Write(body)
}

// WriteInternalError 写出 app/main.py:253-266 全局异常处理器的 500 形状
// （ErrorResponse.model_dump() 平铺，含 param/code 的 null）。
func WriteInternalError(w http.ResponseWriter, logContext string) {
	logging.Errorf(context.Background(), fmt.Sprintf("未处理异常：%s", upstreamerr.Translate(logContext)))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusInternalServerError)
	body, _ := core.MarshalJSON(map[string]any{
		"message": "Internal Server Error. Please retry later.",
		"type":    "internal_error",
		"param":   nil,
		"code":    nil,
	})
	_, _ = w.Write(body)
}

// WriteDetail 写出 HTTPException(status_code, detail) 的形状：{"detail": "..."}。
func WriteDetail(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body, _ := core.MarshalJSON(map[string]any{"detail": detail})
	_, _ = w.Write(body)
}

// WriteJSON 写出 JSON 响应。
func WriteJSON(w http.ResponseWriter, status int, contentType string, body []byte) {
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// BodyShape 描述路由声明的请求体类型，决定“请求体不是对象”时的 422 文案。
type BodyShape int

const (
	// BodyModel：请求体是 pydantic 模型（或模型的 Union），非对象值报 model_attributes_type。
	BodyModel BodyShape = iota
	// BodyDict：请求体声明为 dict，非对象值报 dict_type。
	BodyDict
	BodyChatUnion
)

// ReadJSONObject 读取请求体并解析成 JSON 对象，对应 FastAPI 对 Body(...) 的解析：
//   - 空请求体或 null       → missing / "Field required"
//   - JSON 非法            → json_invalid，loc 为 ["body", 出错字符位置]
//   - 合法 JSON 但不是对象  → 按 shape 报 model_attributes_type 或 dict_type
//
// 失败时已写出 422，返回 false。
func ReadJSONObject(w http.ResponseWriter, r *http.Request, shape BodyShape) (map[string]any, bool) {
	body, ok := web.ReadBody(w, r)
	if !ok {
		return nil, false
	}
	if len(body) == 0 {
		WriteValidation(w, validationError("missing", []any{"body"}, "Field required", nil))
		return nil, false
	}
	if !isJSONMediaType(r.Header.Get("Content-Type")) {
		writeBodyShapeError(w, shape, string(body))
		return nil, false
	}
	decoded, ok := normalizeJSONEncoding(body)
	if !ok {
		WriteDetail(w, http.StatusBadRequest, "There was an error parsing the body")
		return nil, false
	}
	value, parseError := parseWireJSON(decoded)
	if parseError != nil {
		if parseError.TooDeep {
			WriteDetail(w, http.StatusBadRequest, "There was an error parsing the body")
			return nil, false
		}
		WriteValidation(w, &ValidationErrors{Detail: []map[string]any{{
			"type":  "json_invalid",
			"loc":   []any{"body", parseError.Pos},
			"msg":   "JSON decode error",
			"input": map[string]any{},
			"ctx":   map[string]any{"error": parseError.Msg},
		}}})
		return nil, false
	}
	switch v := value.(type) {
	case nil:
		WriteValidation(w, validationError("missing", []any{"body"}, "Field required", nil))
		return nil, false
	case map[string]any:
		return v, true
	default:
		writeBodyShapeError(w, shape, v)
		return nil, false
	}
}

func writeBodyShapeError(w http.ResponseWriter, shape BodyShape, input any) {
	kind, msg := "model_attributes_type", "Input should be a valid dictionary or object to extract fields from"
	if shape == BodyDict {
		kind, msg = "dict_type", "Input should be a valid dictionary"
	}
	if shape == BodyChatUnion {
		var errs ValidationErrors
		errs.add([]any{"body", "ChatCompletionRequest"}, kind, msg, input)
		errs.add([]any{"body", "AIRequest"}, kind, msg, input)
		WriteValidation(w, &errs)
		return
	}
	WriteValidation(w, validationError(kind, []any{"body"}, msg, input))
}

// ParseChatRequest reproduces the AI Studio endpoint's two request models.
func ParseChatRequest(payload map[string]any) (*core.Request, error) {
	chat, chatErr := parseOpenAIRequest(payload)
	gemini, geminiErr := parseGeminiRequest(payload)
	if geminiErr == nil && (chatErr != nil || geminiFieldCount(payload) > chatFieldCount(payload)) {
		return gemini, nil
	}
	if chatErr == nil {
		return chat, nil
	}

	chatErrors, isChatValidation := chatErr.(*ValidationErrors)
	geminiErrors, isGeminiValidation := geminiErr.(*ValidationErrors)
	if !isChatValidation {
		return nil, chatErr
	}
	if !isGeminiValidation {
		return nil, geminiErr
	}
	var combined ValidationErrors
	for _, branch := range []struct {
		name string
		errs *ValidationErrors
	}{{"ChatCompletionRequest", chatErrors}, {"AIRequest", geminiErrors}} {
		for _, detail := range branch.errs.Detail {
			loc, _ := detail["loc"].([]any)
			detail["loc"] = append([]any{"body", branch.name}, loc[1:]...)
			combined.Detail = append(combined.Detail, detail)
		}
	}
	return nil, &combined
}

var geminiWrapperFields = []requestField{
	{"payload", "model", false}, {"model", "string", false}, {"stream", "bool", true},
	{"format_type", "string", false}, {"api_version", "string", false},
}

func parseGeminiRequest(payload map[string]any) (*core.Request, error) {
	var errs ValidationErrors
	for _, field := range geminiWrapperFields {
		value, present := payload[field.name]
		if !present || (value == nil && !field.nonNull) {
			continue
		}
		loc := []any{"body", field.name}
		if field.name == "payload" {
			if native, ok := value.(map[string]any); ok {
				errs.Detail = append(errs.Detail, validateGeminiPayload(native, loc)...)
			} else {
				errs.add(loc, "model_attributes_type", "Input should be a valid dictionary or object to extract fields from", value)
			}
			continue
		}
		errs.field(loc, field.kind, value)
	}
	if len(errs.Detail) > 0 {
		return nil, &errs
	}

	model := core.GetString(payload, "model")
	stream, _ := requestBool(payload["stream"])
	return core.NewGeminiRequest(core.GetMap(payload, "payload"), model, stream, core.GetString(payload, "api_version")), nil
}

func chatFieldCount(payload map[string]any) int {
	count := 0
	for _, field := range openAIFields {
		name := field.name
		if name == "max_tokens" {
			if _, present := payload["max_completion_tokens"]; present {
				name = "max_completion_tokens"
			}
		}
		if _, present := payload[name]; present {
			count++
		}
	}
	return count
}

func geminiFieldCount(payload map[string]any) int {
	count := 0
	for _, field := range geminiWrapperFields {
		if _, present := payload[field.name]; present {
			count++
		}
	}
	native := core.GetMap(payload, "payload")
	for _, field := range geminiBodyFields {
		if _, _, present := geminiBodyField(native, field); present {
			count++
		}
	}
	return count
}
