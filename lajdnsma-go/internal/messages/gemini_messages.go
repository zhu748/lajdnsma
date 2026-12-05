package messages

// gemini_messages.go 移植自 Python 项目的 app/services/gemini_messages.py：
//   - _generate_thought_signature / generate_secure_random_string
//   - _extract_leading_system_instruction / _build_call_id_map
//   - _convert_assistant_tool_calls / _convert_tool_message / _convert_multimodal_parts
//   - _map_role / _append_turn / _merge_consecutive_turns
//   - convert_openai_messages
// apply_prefill_fix 位于 detector.go（与 app/features/prefill/detector.py 配套）。
// _guess_mime_type_from_url 来自 app/services/gemini_payload.py（图片 URL 的 mime 推断）。

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"math/big"
	"net/url"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/logging"
)

const randomStringAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// GenerateSecureRandomString 对应 gemini_messages.generate_secure_random_string（ascii_letters + digits）。
func GenerateSecureRandomString(length int) string {
	if length <= 0 {
		return ""
	}
	out := make([]byte, length)
	limit := big.NewInt(int64(len(randomStringAlphabet)))
	for i := range out {
		n, err := rand.Int(rand.Reader, limit) // crypto/rand 内部已做拒绝采样
		if err != nil {
			out[i] = randomStringAlphabet[0]
			continue
		}
		out[i] = randomStringAlphabet[n.Int64()]
	}
	return string(out)
}

// ConvertOptions 对应 convert_openai_messages 的全部关键字参数；
// 由 GeminiClient.convert_messages 等调用方从 settings 装配（见 SettingsConvertOptions）。
type ConvertOptions struct {
	UseSystemPrompt         bool
	Model                   string
	SkipRandomString        bool
	SearchMode              bool
	SearchPrompt            string
	RandomStringEnabled     bool
	RandomStringLength      int
	PrefillFixEnabled       bool
	PrefillFixPrompt        string
	PrefillFixModels        []string
	PrefillFixExcludeModels []string
	LogFn                   func(level, msg string)
}

// SettingsConvertOptions 对应 app/services/gemini.py GeminiClient.convert_messages 的参数装配：
// search_config=settings.search、random_string_*、prefill_fix_* 全部取自全局配置。
func SettingsConvertOptions(ctx context.Context, useSystemPrompt bool, model string, skipRandomString bool) ConvertOptions {
	s := config.Get()
	return ConvertOptions{
		UseSystemPrompt:         useSystemPrompt,
		Model:                   model,
		SkipRandomString:        skipRandomString,
		SearchMode:              s.Search.SearchMode,
		SearchPrompt:            s.Search.SearchPrompt,
		RandomStringEnabled:     s.RandomString,
		RandomStringLength:      s.RandomStringLength,
		PrefillFixEnabled:       s.PrefillFix,
		PrefillFixPrompt:        s.PrefillFixPrompt,
		PrefillFixModels:        s.PrefillFixModels,
		PrefillFixExcludeModels: s.PrefillFixExcludeModels,
		LogFn: func(level, msg string) {
			logging.LogByLevel(ctx, level, msg)
		},
	}
}

// ConvertOpenAIMessages 对应 GeminiClient.convert_messages(messages, use_system_prompt=..., model=..., skip_random_string=...)：
// 把 OpenAI 消息转换为 Gemini contents / systemInstruction，并把本次请求的 prefill 回显写入包级状态
// （Python 的 contextvar，见 SetCurrentPrefillEcho）。返回的 contents 永远是非 nil 切片（Python 的 []）。
func ConvertOpenAIMessages(messages []map[string]any, useSystemPrompt bool, model string, skipRandomString bool) ([]map[string]any, map[string]any, error) {
	contents, systemInstruction, _, err := ConvertOpenAIMessagesCtx(context.Background(), messages, useSystemPrompt, model, skipRandomString)
	return contents, systemInstruction, err
}

// ConvertOpenAIMessagesCtx 与 ConvertOpenAIMessages 相同，但把 prefill 回显显式返回给调用方，
// 不依赖包级状态（推荐的请求作用域用法：把 echo 交给 NewPrefillState / NewEchoStreamFilter）。
func ConvertOpenAIMessagesCtx(ctx context.Context, messages []map[string]any, useSystemPrompt bool, model string, skipRandomString bool) (contents []map[string]any, systemInstruction map[string]any, prefillEcho string, err error) {
	contents, systemInstruction, prefillEcho, err = ConvertOpenAIMessagesWithOptions(messages, SettingsConvertOptions(ctx, useSystemPrompt, model, skipRandomString))
	if err == nil {
		// Python：convert_messages 末尾 set_current_prefill_echo(prefill_echo)
		SetCurrentPrefillEcho(prefillEcho)
	}
	return contents, systemInstruction, prefillEcho, err
}

// ConvertOpenAIMessagesWithOptions 是 convert_openai_messages 的纯函数版本：所有开关由 opt 显式给出，
// 不读写任何全局状态，便于测试与自定义配置。
func ConvertOpenAIMessagesWithOptions(messages []map[string]any, opt ConvertOptions) (contents []map[string]any, systemInstruction map[string]any, prefillEcho string, err error) {
	return convertOpenAIMessages(messages, opt)
}

func convertOpenAIMessages(messages []map[string]any, opt ConvertOptions) ([]map[string]any, map[string]any, string, error) {
	systemInstruction, leadingSystemCount := extractLeadingSystemInstruction(messages, opt.UseSystemPrompt)
	callIDToName := buildCallIDMap(messages)

	history := []map[string]any{}
	var errs []string

	for i, message := range messages {
		if opt.UseSystemPrompt && i < leadingSystemCount {
			continue
		}
		role := message["role"]
		content := message["content"]

		if role == "assistant" && truthy(message["tool_calls"]) {
			parts := convertAssistantToolCalls(message)
			if len(parts) > 0 {
				history = appendTurn(history, "model", parts)
				continue
			}
		}

		switch c := content.(type) {
		case string:
			if role == "tool" {
				if toolTurn := convertToolMessage(message, c, callIDToName); toolTurn != nil {
					history = append(history, toolTurn)
				}
				continue
			}
			roleToUse := mapRole(role)
			if roleToUse == "" {
				errs = append(errs, "Invalid role: "+pyStr(role))
				continue
			}
			history = appendTurn(history, roleToUse, []any{map[string]any{"text": c}})
		case []any:
			parts := convertMultimodalParts(c, &errs)
			if len(parts) > 0 {
				roleToUse := mapRole(role)
				if roleToUse == "" {
					errs = append(errs, "Invalid role: "+pyStr(role))
					continue
				}
				history = appendTurn(history, roleToUse, parts)
			}
		}
	}
	if len(errs) > 0 {
		return nil, nil, "", &ValidationError{Status: 400, Msg: strings.Join(errs, "; ")}
	}
	history = mergeConsecutiveTurns(history)

	hasToolHistory := false
	for _, turn := range history {
		parts, _ := turn["parts"].([]any)
		for _, raw := range parts {
			if part, ok := asMap(raw); ok {
				if _, has := part["functionCall"]; has {
					hasToolHistory = true
				}
				if _, has := part["functionResponse"]; has {
					hasToolHistory = true
				}
			}
		}
	}

	if opt.SearchMode && opt.Model != "" && strings.HasSuffix(opt.Model, "-search") {
		history = insertTurn(history, len(history)-2, map[string]any{
			"role":  "user",
			"parts": []any{map[string]any{"text": opt.SearchPrompt}},
		})
	}

	if opt.RandomStringEnabled && !opt.SkipRandomString && !hasToolHistory {
		history = insertTurn(history, 1, map[string]any{
			"role":  "user",
			"parts": []any{map[string]any{"text": GenerateSecureRandomString(opt.RandomStringLength)}},
		})
		history = insertTurn(history, len(history)-1, map[string]any{
			"role":  "user",
			"parts": []any{map[string]any{"text": GenerateSecureRandomString(opt.RandomStringLength)}},
		})
		if opt.LogFn != nil {
			opt.LogFn("INFO", "伪装消息成功")
		}
	}

	prefillEcho := ""
	if opt.PrefillFixEnabled && opt.Model != "" && len(history) > 0 &&
		NeedsModelTurnFix(opt.Model, orEmpty(opt.PrefillFixModels), orEmpty(opt.PrefillFixExcludeModels)) {
		history, prefillEcho = ApplyPrefillFix(history, opt.Model, opt.PrefillFixPrompt, opt.LogFn)
	}
	return history, systemInstruction, prefillEcho, nil
}

// extractLeadingSystemInstruction 对应 _extract_leading_system_instruction。
func extractLeadingSystemInstruction(messages []map[string]any, useSystemPrompt bool) (map[string]any, int) {
	if !useSystemPrompt {
		return nil, 0
	}
	var parts []string
	for _, message := range messages {
		if message["role"] != "system" {
			break
		}
		content, ok := message["content"].(string)
		if !ok {
			break
		}
		parts = append(parts, content)
	}
	if len(parts) == 0 {
		return nil, 0
	}
	return map[string]any{"parts": []any{map[string]any{"text": strings.Join(parts, "\n")}}}, len(parts)
}

// buildCallIDMap 对应 _build_call_id_map。
func buildCallIDMap(messages []map[string]any) map[string]any {
	callIDToName := map[string]any{}
	for _, message := range messages {
		calls, _ := message["tool_calls"].([]any)
		for _, raw := range calls {
			toolCall, ok := asMap(raw)
			if !ok {
				continue
			}
			fn, ok := asMap(toolCall["function"])
			if !ok {
				continue
			}
			if truthy(toolCall["id"]) && truthy(fn["name"]) {
				callIDToName[pyStr(toolCall["id"])] = fn["name"]
			}
		}
	}
	return callIDToName
}

// convertAssistantToolCalls 对应 _convert_assistant_tool_calls。
func convertAssistantToolCalls(message map[string]any) []any {
	parts := []any{}
	switch content := message["content"].(type) {
	case string:
		if content != "" {
			parts = append(parts, map[string]any{"text": content})
		}
	case []any:
		for _, raw := range content {
			if item, ok := asMap(raw); ok && item["type"] == "text" && truthy(item["text"]) {
				parts = append(parts, map[string]any{"text": item["text"]})
			}
		}
	}
	calls, _ := message["tool_calls"].([]any)
	for _, raw := range calls {
		toolCall, ok := asMap(raw)
		if !ok {
			continue
		}
		functionData, ok := asMap(toolCall["function"])
		if !ok {
			continue
		}
		functionName := functionData["name"]
		if !truthy(functionName) {
			continue
		}
		argsMap := map[string]any{}
		arguments := getDefault(functionData, "arguments", map[string]any{})
		if s, isString := arguments.(string); isString {
			if s != "" {
				var parsed any
				if err := json.Unmarshal([]byte(s), &parsed); err != nil {
					argsMap = map[string]any{"raw_arguments": s}
				} else if m, isMap := asMap(parsed); isMap {
					argsMap = m
				}
			}
		} else if m, isMap := asMap(arguments); isMap {
			argsMap = m
		}
		functionCall := map[string]any{"name": functionName, "args": argsMap}
		if truthy(toolCall["id"]) {
			functionCall["id"] = toolCall["id"]
		}
		// Python（gemini_messages.py:133-139）的完整回退链不依赖 extra_content
		// 是否存在：extra_content 缺失时仍读取 tool_call 上的 thought_signature。
		var thoughtSignature any
		if extra, ok := asMap(toolCall["extra_content"]); ok {
			googleExtra := map[string]any{}
			if g, isMap := extra["google"].(map[string]any); isMap {
				googleExtra = g
			}
			thoughtSignature = firstTruthy(googleExtra["thought_signature"], googleExtra["thoughtSignature"])
		}
		thoughtSignature = firstTruthy(thoughtSignature, toolCall["thought_signature"], toolCall["thoughtSignature"])
		if !truthy(thoughtSignature) {
			thoughtSignature = skipThoughtSignatureValidator
		}
		// Gemini REST 的 thoughtSignature 是 Part 级字段（Python 写 fc_part["thoughtSignature"]）。
		parts = append(parts, map[string]any{
			"functionCall":     functionCall,
			"thoughtSignature": thoughtSignature,
		})
	}
	return parts
}

// convertToolMessage 对应 _convert_tool_message（返回 nil 对应 Python 的 None）。
func convertToolMessage(message map[string]any, content string, callIDToName map[string]any) map[string]any {
	toolCallID := message["tool_call_id"]
	functionName := message["name"]
	if !truthy(functionName) {
		functionName = callIDToName[pyStr(toolCallID)]
	}
	if !truthy(functionName) {
		return nil
	}
	functionResponse := map[string]any{
		"name":     functionName,
		"response": map[string]any{"content": content},
	}
	if truthy(toolCallID) {
		// id 属于 functionResponse 内部字段（Python 写 response_part["functionResponse"]["id"]）。
		functionResponse["id"] = toolCallID
	}
	return map[string]any{"role": "function", "parts": []any{map[string]any{"functionResponse": functionResponse}}}
}

// convertMultimodalParts 对应 _convert_multimodal_parts；无法转换的图片 URL 只记录错误，由调用方统一抛出。
func convertMultimodalParts(content []any, errs *[]string) []any {
	parts := []any{}
	for _, raw := range content {
		item, ok := asMap(raw)
		if !ok {
			continue
		}
		switch item["type"] {
		case "text":
			parts = append(parts, map[string]any{"text": item["text"]})
		case "image_url":
			imageURL := map[string]any{}
			if m, isMap := asMap(item["image_url"]); truthy(item["image_url"]) && isMap {
				imageURL = m
			}
			imageData, _ := imageURL["url"].(string)
			switch {
			case strings.HasPrefix(imageData, "data:image/"):
				mimeType, base64Data, err := parseImageDataURL(imageData)
				if err != nil {
					*errs = append(*errs, "Invalid data URI for image: "+imageData)
				} else {
					parts = append(parts, map[string]any{"inline_data": map[string]any{
						"mime_type": mimeType,
						"data":      base64Data,
					}})
				}
			case strings.HasPrefix(imageData, "http://") || strings.HasPrefix(imageData, "https://"):
				fileData := map[string]any{"file_uri": imageData}
				if mimeType := GuessMimeTypeFromURL(imageData); mimeType != "" {
					fileData["mime_type"] = mimeType
				}
				parts = append(parts, map[string]any{"file_data": fileData})
			default:
				*errs = append(*errs, "Invalid image URL format for item: "+pyRepr(item))
			}
		}
	}
	return parts
}

// parseImageDataURL 复刻：
//
//	mime_type = image_data.split(";")[0].split(":")[1]
//	base64_data = image_data.split(",")[1]
func parseImageDataURL(imageData string) (mimeType, base64Data string, err error) {
	head := imageData
	if idx := strings.IndexByte(imageData, ';'); idx >= 0 {
		head = imageData[:idx]
	}
	colon := strings.IndexByte(head, ':')
	if colon < 0 || colon+1 > len(head) {
		return "", "", errInvalidDataURI
	}
	mimeType = head[colon+1:]
	comma := strings.IndexByte(imageData, ',')
	if comma < 0 {
		return "", "", errInvalidDataURI
	}
	return mimeType, imageData[comma+1:], nil
}

type dataURIError struct{}

func (dataURIError) Error() string { return "invalid data URI" }

var errInvalidDataURI = dataURIError{}

// GuessMimeTypeFromURL 对应 app/services/gemini_payload.py 的 _guess_mime_type_from_url。
func GuessMimeTypeFromURL(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	path := strings.ToLower(parsed.Path)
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

// mapRole 对应 _map_role（返回 "" 对应 None）。
func mapRole(role any) string {
	switch role {
	case "user", "system", "developer":
		return "user"
	case "assistant":
		return "model"
	}
	return ""
}

// appendTurn 对应 _append_turn：与上一 turn 角色相同则合并 parts。
func appendTurn(history []map[string]any, role string, parts []any) []map[string]any {
	if n := len(history); n > 0 && history[n-1]["role"] == role {
		existing, _ := history[n-1]["parts"].([]any)
		history[n-1]["parts"] = append(existing, parts...)
		return history
	}
	return append(history, map[string]any{"role": role, "parts": parts})
}

// mergeConsecutiveTurns 对应 _merge_consecutive_turns。
func mergeConsecutiveTurns(history []map[string]any) []map[string]any {
	merged := []map[string]any{}
	for _, turn := range history {
		merged = appendTurn(merged, turn["role"].(string), turn["parts"].([]any))
	}
	return merged
}

func firstTruthy(values ...any) any {
	for _, v := range values {
		if truthy(v) {
			return v
		}
	}
	return nil
}

func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
