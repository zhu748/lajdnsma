// Package handlers 对应 Python 侧的 app/api/*_routes.py：HTTP 入口层，
// 只负责解析请求、调用 orchestrator/dashboard、写出响应。
package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"lajdnsma-go/internal/core"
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
func WriteValidation(w http.ResponseWriter, err *ValidationErrors) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnprocessableEntity)
	body, _ := core.MarshalJSON(map[string]any{"detail": err.Detail})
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

// ReadJSONObject 读取请求体并解析成 JSON 对象；失败时已写出 422/400，返回 false。
func ReadJSONObject(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	body, ok := web.ReadBody(w, r)
	if !ok {
		return nil, false
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		WriteValidation(w, &ValidationErrors{Detail: []map[string]any{{
			"type":  "json_invalid",
			"loc":   []any{"body", 0},
			"msg":   "JSON decode error",
			"input": map[string]any{},
			"ctx":   map[string]any{"error": jsonDecodeMessage(err)},
		}}})
		return nil, false
	}
	return payload, true
}

// jsonDecodeMessage 尽量还原 pydantic 的 JSON 解析错误文案。
func jsonDecodeMessage(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unexpected end of JSON input"):
		return "Expecting value"
	case strings.Contains(msg, "invalid character"):
		return "Expecting value"
	}
	return "Expecting value"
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
			add("missing", []any{"body", "model"}, "Field required", nil)
		} else {
			add("string_type", []any{"body", "model"}, "Input should be a valid string", payload["model"])
		}
	}
	rawPayload, hasPayload := payload["payload"].(map[string]any)
	if !hasPayload {
		if _, has := payload["payload"]; !has {
			add("missing", []any{"body", "payload"}, "Field required", nil)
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
		add("missing", []any{"body", "model"}, "Field required", nil)
	} else if _, isStr := model.(string); !isStr {
		add("string_type", []any{"body", "model"}, "Input should be a valid string", model)
	}
	if messages, ok := payload["messages"]; !ok {
		add("missing", []any{"body", "messages"}, "Field required", nil)
	} else if _, isSlice := messages.([]any); !isSlice {
		add("list_type", []any{"body", "messages"}, "Input should be a valid list", messages)
	} else {
		for i, item := range messages.([]any) {
			if _, isMap := item.(map[string]any); !isMap {
				add("dict_type", []any{"body", "messages", i}, "Input should be a valid dictionary", item)
			}
		}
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
