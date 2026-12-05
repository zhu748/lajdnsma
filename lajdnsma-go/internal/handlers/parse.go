// Package handlers 对应 Python 侧的 app/api/*_routes.py：HTTP 入口层，
// 只负责解析请求、调用 orchestrator/dashboard、写出响应。
package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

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
		msg, pos := pyJSONError(body, err)
		WriteValidation(w, &ValidationErrors{Detail: []map[string]any{{
			"type":  "json_invalid",
			"loc":   []any{"body", pos},
			"msg":   "JSON decode error",
			"input": map[string]any{},
			"ctx":   map[string]any{"error": msg},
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
		kind, msg := "model_attributes_type", "Input should be a valid dictionary or object to extract fields from"
		if shape == BodyDict {
			kind, msg = "dict_type", "Input should be a valid dictionary"
		}
		WriteValidation(w, validationError(kind, []any{"body"}, msg, v))
		return nil, false
	}
}

// pyJSONError 把 encoding/json 的解析错误还原成 CPython json 模块的报错：
// 返回 ctx.error 文案与出错位置的**字符**偏移（FastAPI 用 e.pos 作为 loc 的第二项）。
func pyJSONError(doc []byte, err error) (string, int) {
	var se *json.SyntaxError
	if !errors.As(err, &se) {
		return pyEOFError(doc)
	}
	text := se.Error()
	if strings.Contains(text, "unexpected end of JSON input") {
		// 截断输入同样是 SyntaxError，但 Offset 不可用。
		return pyEOFError(doc)
	}
	// SyntaxError.Offset 是出错字节的 1 起始偏移。
	off := int(se.Offset) - 1
	if off < 0 {
		off = 0
	}
	if off > len(doc) {
		off = len(doc)
	}
	switch {
	case strings.Contains(text, "in literal "):
		// Go 逐字符匹配 true/false/null，出错位置在字面量内部；CPython 报 "Expecting value"，位置在字面量起点。
		return "Expecting value", runeCount(doc, tokenStart(doc, off))
	case strings.Contains(text, "in numeric literal"):
		// CPython 把合法的数字前缀当作完整数值，之后期待分隔符（顶层则为 Extra data）。
		if isTopLevelNumber(doc) {
			return "Extra data", runeCount(doc, off)
		}
		return "Expecting ',' delimiter", runeCount(doc, off)
	}
	msg := pySyntaxMessage(text)
	if msg == "Invalid \\escape" && off > 0 {
		// CPython 指向反斜杠本身，Go 指向转义后面那个字符。
		off--
	}
	return msg, runeCount(doc, off)
}

// runeCount 把字节偏移换算成字符偏移（CPython 的 e.pos 按字符计）。
func runeCount(doc []byte, off int) int {
	return utf8.RuneCount(doc[:off])
}

// tokenStart 从出错位置向前找到当前裸记号（数字、字面量等）的起点。
func tokenStart(doc []byte, off int) int {
	for off > 0 && !strings.ContainsRune(" \t\n\r[]{},:\"", rune(doc[off-1])) {
		off--
	}
	return off
}

// isTopLevelNumber 判断文档首个非空白字符是否是数字（即顶层值是数字）。
func isTopLevelNumber(doc []byte) bool {
	trimmed := strings.TrimSpace(string(doc))
	if trimmed == "" {
		return false
	}
	return trimmed[0] == '-' || (trimmed[0] >= '0' && trimmed[0] <= '9')
}

// pySyntaxMessage 把 encoding/json 的语法错误文案映射到 CPython 的同名文案。
func pySyntaxMessage(s string) string {
	switch {
	case strings.Contains(s, "looking for beginning of value"):
		return "Expecting value"
	case strings.Contains(s, "looking for beginning of object key string"):
		return "Expecting property name enclosed in double quotes"
	case strings.Contains(s, "after object key:value pair"),
		strings.Contains(s, "after array element"):
		return "Expecting ',' delimiter"
	case strings.Contains(s, "after object key"):
		return "Expecting ':' delimiter"
	case strings.Contains(s, "after top-level value"):
		return "Extra data"
	case strings.Contains(s, "in string literal"):
		return "Invalid control character at"
	case strings.Contains(s, "in string escape code"),
		strings.Contains(s, "hexadecimal character escape"):
		return "Invalid \\escape"
	}
	return "Expecting value"
}

// pyEOFError 还原 CPython 在输入提前结束时给出的报错：Go 对截断输入只报
// "unexpected end of JSON input"，这里用一个小扫描器判断解析停在了哪一步。
// 位置为文档的字符长度（与 CPython 一致），未闭合字符串例外（指向字符串起点）。
func pyEOFError(doc []byte) (string, int) {
	text := []rune(string(doc))
	n := len(text)
	type token struct {
		kind string // "[" "{" "]" "}" "," ":" "str" "value"
	}
	var stack []rune
	var last, prev token
	i := 0
	for i < n {
		switch c := text[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '"':
			start := i
			i++
			for i < n && text[i] != '"' {
				if text[i] == '\\' {
					i += 2
					continue
				}
				i++
			}
			if i >= n {
				// 以孤立反斜杠结尾：CPython 报 Invalid \escape，位置在反斜杠处。
				if n > start+1 && text[n-1] == '\\' {
					return "Invalid \\escape", n - 1
				}
				return "Unterminated string starting at", start
			}
			i++
			prev, last = last, token{kind: "str"}
		case c == '[' || c == '{':
			stack = append(stack, c)
			prev, last = last, token{kind: string(c)}
			i++
		case c == ']' || c == '}':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			prev, last = last, token{kind: string(c)}
			i++
		case c == ',' || c == ':':
			prev, last = last, token{kind: string(c)}
			i++
		default:
			for i < n && !strings.ContainsRune(",]}: \t\n\r", text[i]) {
				i++
			}
			prev, last = last, token{kind: "value"}
		}
	}
	inObject := len(stack) > 0 && stack[len(stack)-1] == '{'
	switch {
	case last.kind == "":
		return "Expecting value", n
	case last.kind == "{" || (last.kind == "," && inObject):
		return "Expecting property name enclosed in double quotes", n
	case last.kind == "[" || last.kind == ":" || last.kind == ",":
		return "Expecting value", n
	case last.kind == "str" && inObject && (prev.kind == "{" || prev.kind == ","):
		return "Expecting ':' delimiter", n
	}
	return "Expecting ',' delimiter", n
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
