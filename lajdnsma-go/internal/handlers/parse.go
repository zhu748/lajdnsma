// Package handlers 对应 Python 侧的 app/api/*_routes.py：HTTP 入口层，
// 只负责解析请求、调用 orchestrator/dashboard、写出响应。
package handlers

import (
	"context"
	"encoding/json"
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
	var value any
	if err := json.Unmarshal(body, &value); err != nil {
		perr, valid := pyJSONScan(body)
		if !valid {
			// Go 与 CPython 都判定非法：按 CPython 的文案与位置报 json_invalid。
			WriteValidation(w, &ValidationErrors{Detail: []map[string]any{{
				"type":  "json_invalid",
				"loc":   []any{"body", perr.Pos},
				"msg":   "JSON decode error",
				"input": map[string]any{},
				"ctx":   map[string]any{"error": perr.Msg},
			}}})
			return nil, false
		}
		// CPython 接受、Go 拒绝的文档（NaN / Infinity / 数字溢出）：
		// lenient 解析后继续字段校验（{"model": NaN} → 422 string_type）。
		value = pyParseJSON(body)
	}
	switch v := value.(type) {
	case nil:
		WriteValidation(w, validationError("missing", []any{"body"}, "Field required", nil))
		return nil, false
	case map[string]any:
		return v, true
	default:
		kind, msg := "model_attributes_type", "Input should be a valid dictionary or object to extract fields from"
		if shape == BodyDict {
			kind, msg = "dict_type", "Input should be a valid dictionary"
		}
		WriteValidation(w, validationError(kind, []any{"body"}, msg, v))
		return nil, false
	}
}

// ParseChatRequest 对应 FastAPI 的 Union[ChatCompletionRequest, AIRequest] 解析：
// 带 payload（或 format_type == "gemini"）的请求走 Gemini 原生格式，否则走 OpenAI 格式。
func ParseChatRequest(payload map[string]any) (*core.Request, error) {
	if _, hasPayload := payload["payload"]; hasPayload {
		return parseGeminiRequest(payload)
	}
	if formatType, _ := payload["format_type"].(string); formatType == "gemini" {
		return parseGeminiRequest(payload)
	}
	return parseOpenAIRequest(payload)
}

func parseGeminiRequest(payload map[string]any) (*core.Request, error) {
	var errs []map[string]any
	add := func(kind string, loc []any, msg string, input any) {
		errs = append(errs, map[string]any{"type": kind, "loc": loc, "msg": msg, "input": input})
	}

	model, isStr := payload["model"].(string)
	if !isStr {
		if _, has := payload["model"]; !has {
			add("missing", []any{"body", "model"}, "Field required", withoutKey(payload, "model"))
		} else {
			add("string_type", []any{"body", "model"}, "Input should be a valid string", payload["model"])
		}
	}
	rawPayload, hasPayload := payload["payload"].(map[string]any)
	if !hasPayload {
		if _, has := payload["payload"]; !has {
			add("missing", []any{"body", "payload"}, "Field required", withoutKey(payload, "payload"))
		} else {
			add("model_attributes_type", []any{"body", "payload"}, "Input should be a valid dictionary or object to extract fields from", payload["payload"])
		}
	}
	if len(errs) > 0 {
		return nil, &ValidationErrors{Detail: errs}
	}

	stream, _ := payload["stream"].(bool)
	apiVersion, _ := payload["api_version"].(string)
	return core.NewGeminiRequest(rawPayload, model, stream, apiVersion), nil
}

func parseOpenAIRequest(payload map[string]any) (*core.Request, error) {
	var errs []map[string]any
	add := func(kind string, loc []any, msg string, input any) {
		errs = append(errs, map[string]any{"type": kind, "loc": loc, "msg": msg, "input": input})
	}

	if model, ok := payload["model"]; !ok {
		add("missing", []any{"body", "model"}, "Field required", withoutKey(payload, "model"))
	} else if _, isStr := model.(string); !isStr {
		add("string_type", []any{"body", "model"}, "Input should be a valid string", model)
	}
	if messages, ok := payload["messages"]; !ok {
		add("missing", []any{"body", "messages"}, "Field required", withoutKey(payload, "messages"))
	} else if _, isSlice := messages.([]any); !isSlice {
		add("list_type", []any{"body", "messages"}, "Input should be a valid list", messages)
	} else {
		for i, item := range messages.([]any) {
			if _, isMap := item.(map[string]any); !isMap {
				add("dict_type", []any{"body", "messages", i}, "Input should be a valid dictionary", item)
			}
		}
	}
	// max_tokens 的 pydantic gt=0 约束（schemas.py:16-18）；AliasChoices
	// 语义：max_completion_tokens 存在时优先，loc 使用命中的别名。
	for _, name := range []string{"max_completion_tokens", "max_tokens"} {
		v, ok := payload[name]
		if !ok {
			continue
		}
		if num, isNum := pyNumberValue(v); isNum && num <= 0 {
			errs = append(errs, map[string]any{"type": "greater_than", "loc": []any{"body", name},
				"msg": "Input should be greater than 0", "input": v, "ctx": map[string]any{"gt": 0}})
		}
		break
	}
	if len(errs) > 0 {
		return nil, &ValidationErrors{Detail: errs}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var request core.ChatCompletionRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, fmt.Errorf("invalid chat request: %w", err)
	}
	return core.NewOpenAIRequest(&request), nil
}

// pyNumberValue 提取 JSON 数值的通用数值形式（int/float64 → float64）。
func pyNumberValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	default:
		return 0, false
	}
}

// withoutKey 返回去掉某个键后的请求体副本：pydantic 的 missing 错误以“去掉缺失字段的对象”作为 input。
func withoutKey(payload map[string]any, key string) map[string]any {
	out := make(map[string]any, len(payload))
	for k, v := range payload {
		if k != key {
			out[k] = v
		}
	}
	return out
}
