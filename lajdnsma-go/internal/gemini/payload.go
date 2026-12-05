package gemini

// 对应 app/services/gemini_payload.py：Gemini 请求 payload 的纯函数清洗工具
// （function declaration 的 JSON Schema 白名单、OpenAI 兼容客户端直发 payload 归一化、
// thinkingBudget 钳制、图片 URL 后缀猜 MIME）。

import (
	"net/url"
	"strings"

	"lajdnsma-go/internal/core"
)

// GeminiMaxThinkingBudget 对应 GEMINI_MAX_THINKING_BUDGET。
const GeminiMaxThinkingBudget = 24576

// GeminiSchemaAllowedKeys 对应 GEMINI_SCHEMA_ALLOWED_KEYS：Gemini function declaration 接受的
// JSON Schema 字段白名单，白名单外的字段会被上游拒绝。
var GeminiSchemaAllowedKeys = map[string]bool{
	"anyOf":            true,
	"description":      true,
	"enum":             true,
	"format":           true,
	"items":            true,
	"maximum":          true,
	"maxItems":         true,
	"minimum":          true,
	"minItems":         true,
	"nullable":         true,
	"properties":       true,
	"propertyOrdering": true,
	"required":         true,
	"type":             true,
}

// SanitizeGeminiSchema 对应 sanitize_gemini_schema 的 dict 入口：只保留 Schema 白名单字段。
// Python 版本对任意类型都可用（list / 标高原样返回），通用入口见 SanitizeGeminiSchemaValue。
func SanitizeGeminiSchema(schema map[string]any) map[string]any {
	return core.AsMap(SanitizeGeminiSchemaValue(schema))
}

// SanitizeGeminiSchemaValue 对应 sanitize_gemini_schema：递归剔除白名单外的字段；
// 进入 properties 之后的那一层是「属性名 → Schema」映射，键名任意、不做白名单过滤。
func SanitizeGeminiSchemaValue(schema any) any {
	return sanitizeSchemaValue(schema, false)
}

func sanitizeSchemaValue(value any, inProperties bool) any {
	switch v := value.(type) {
	case map[string]any:
		if inProperties {
			out := make(map[string]any, len(v))
			for key, item := range v {
				out[key] = sanitizeSchemaValue(item, false)
			}
			return out
		}
		sanitized := make(map[string]any)
		for key, item := range v {
			if !GeminiSchemaAllowedKeys[key] {
				continue
			}
			sanitized[key] = sanitizeSchemaValue(item, key == "properties")
		}
		return sanitized
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeSchemaValue(item, false)
		}
		return out
	}
	return value
}

// SanitizeGeminiPayload 对应 sanitize_gemini_payload：归一化 OpenAI 兼容客户端直发的 Gemini payload
// （角色映射 / systemInstruction 清洗 / function declaration 参数 schema 清洗）。原地修改并返回 data。
func SanitizeGeminiPayload(data map[string]any) map[string]any {
	if data == nil {
		return data
	}

	for _, item := range core.GetSlice(data, "contents") {
		content, ok := item.(map[string]any)
		if !ok {
			continue
		}
		switch core.GetString(content, "role") {
		case "developer", "system":
			content["role"] = "user"
		case "assistant":
			content["role"] = "model"
		}
	}

	// data.get("system_instruction") or data.get("systemInstruction")
	systemInstruction := data["system_instruction"]
	if !pyTruthy(systemInstruction) {
		systemInstruction = data["systemInstruction"]
	}
	if si, ok := systemInstruction.(map[string]any); ok {
		delete(si, "role")
	}

	for _, item := range core.GetSlice(data, "tools") {
		tool, ok := item.(map[string]any)
		if !ok {
			continue
		}
		// tool.get("function_declarations") or tool.get("functionDeclarations") or []
		declarations, ok := tool["function_declarations"].([]any)
		if !ok || len(declarations) == 0 {
			declarations, _ = tool["functionDeclarations"].([]any)
		}
		for _, d := range declarations {
			declaration, ok := d.(map[string]any)
			if !ok {
				continue
			}
			if params, present := declaration["parameters"]; present {
				declaration["parameters"] = SanitizeGeminiSchemaValue(params)
			}
		}
	}

	return data
}

// GuessMimeTypeFromURL 对应 _guess_mime_type_from_url：图片 URL 的路径后缀 → MIME 类型；无法识别返回 ""（Python None）。
func GuessMimeTypeFromURL(rawURL string) string {
	path := rawURL
	if u, err := url.Parse(rawURL); err == nil {
		// 与 Python urlparse 一致：path 不做百分号解码。
		if escaped := u.EscapedPath(); escaped != "" {
			path = escaped
		}
	}
	path = strings.ToLower(path)
	switch {
	case strings.HasSuffix(path, ".jpg"), strings.HasSuffix(path, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(path, ".png"):
		return "image/png"
	case strings.HasSuffix(path, ".webp"):
		return "image/webp"
	case strings.HasSuffix(path, ".gif"):
		return "image/gif"
	}
	return ""
}

// ClampThinkingBudget 对应 _clamp_thinking_budget：int(value) 失败按 0，之后夹到 [0, GEMINI_MAX_THINKING_BUDGET]。
// 注意 -1（历史默认值）会被夹成 0，即关闭思考。
func ClampThinkingBudget(value any) int {
	budget, ok := pyInt(value)
	if !ok {
		return 0
	}
	return clampInt(budget, 0, GeminiMaxThinkingBudget)
}
