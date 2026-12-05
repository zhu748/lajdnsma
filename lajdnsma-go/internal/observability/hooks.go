package observability

import (
	"context"
	"strconv"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

// 本文件是 request_reporting 对 app/observability/request_params/* 与 debug_capture/* 的依赖出口。
// 这两个子包由其他贡献者移植；为避免重复实现与循环依赖，这里只保留钩子变量，由 main（或测试）接线；
// 未接线时使用本文件末尾的内置兜底（只覆盖 RequestReport 自身必需的三个 request_params 原语：
// default_request_params / protocol_label_from_path / merge_request_params）。

var (
	// ---- request_params（app/observability/request_params/*）----

	// HookDefaultRequestParams 对应 default_request_params(path)；未接线时用 obDefaultRequestParams。
	HookDefaultRequestParams func(path string) map[string]any
	// HookExtractClientRequestParams 对应 extract_client_request_params(body, path)；未接线时返回空（不补充参数）。
	HookExtractClientRequestParams func(body map[string]any, path string) map[string]any
	// HookMergeRequestParams 对应 merge_request_params(base, updates)；未接线时用 obMergeRequestParams。
	HookMergeRequestParams func(base, updates map[string]any) map[string]any
	// HookProtocolLabelFromPath 对应 protocol_label_from_path(path, source_protocol)；未接线时用 obProtocolLabel。
	HookProtocolLabelFromPath func(path, sourceProtocol string) string
	// HookExtractRequestObjectParams 对应 extract_request_object_params(request)；未接线时返回空。
	HookExtractRequestObjectParams func(request *core.Request) map[string]any
	// HookExtractVertexUpstreamParams 对应 extract_vertex_upstream_params(config, model=, thinking_source=, prefill_fixed=)。
	HookExtractVertexUpstreamParams func(generationConfig map[string]any, model, thinkingSource string, prefillFixed bool) map[string]any

	// ---- debug_capture（app/observability/debug_capture/*）----

	// HookIsDebugModeEnabled 对应 is_debug_mode_enabled()；未接线时读取 config.Get().DebugMode。
	HookIsDebugModeEnabled func() bool
	// HookNewDebugCapture 对应 RequestDebugCapture(request_id, scope)；未接线时为 nil（不抓包）。
	HookNewDebugCapture func(requestID string, scope HTTPScope) DebugCapture
	// HookDebugCaptureHasRecord 对应 debug_capture_store.has_record(request_id)；未接线时为 false。
	HookDebugCaptureHasRecord func(requestID string) bool
	// HookRecordUpstreamRequest 对应 record_upstream_request(method=, url=, headers=, body=)。
	HookRecordUpstreamRequest func(ctx context.Context, method, url string, headers map[string]string, body any)
	// HookRecordUpstreamResponseBody 对应 record_upstream_response_body(body, is_stream=)。
	HookRecordUpstreamResponseBody func(ctx context.Context, body any, isStream bool)
	// HookRecordUpstreamError 对应 record_upstream_error(status_code=, headers=, error_type=, error_message=, raw_body=)。
	HookRecordUpstreamError func(ctx context.Context, statusCode *int, headers map[string]string, errorType, errorMessage string, rawBody any)

	// ---- 错误命名 ----

	// HookErrorTypeName 返回错误的类型名（对应 type(error).__name__）；未接线时用内置规则 errorTypeName。
	HookErrorTypeName func(err error) string
)

// HTTPScope 对应 ASGI scope 中 RequestReport / RequestDebugCapture 用到的字段。
type HTTPScope struct {
	Type        string            // "http" / "websocket" / "lifespan"
	Method      string            // "POST"
	Path        string            // 不含查询串的路径
	QueryString string            // 原始查询串（未脱敏）
	Headers     map[string]string // 原始请求头（未脱敏）
}

// DebugCapture 对应 debug_capture.RequestDebugCapture：仅声明 request_reporting 用到的方法，
// 由 debug_capture 包实现并经 HookNewDebugCapture 注入。
type DebugCapture interface {
	AppendClientRequestBytes(data []byte)
	SetClientResponseStart(status int, headers map[string]string, mediaType string)
	AppendClientResponseBytes(data []byte)
	EnsureAttempt(record *AttemptRecord)
	FinishAttempt(record *AttemptRecord, err error)
	// FinalizeAndSave 对应 finalize_and_save(report_snapshot)：返回是否已有抓包记录。
	FinalizeAndSave(reportSnapshot map[string]any) bool
}

func defaultRequestParams(path string) map[string]any {
	if HookDefaultRequestParams != nil {
		return HookDefaultRequestParams(path)
	}
	return obDefaultRequestParams(path)
}

func extractClientRequestParams(body map[string]any, path string) map[string]any {
	if HookExtractClientRequestParams != nil {
		return HookExtractClientRequestParams(body, path)
	}
	return nil
}

func extractRequestObjectParams(request *core.Request) map[string]any {
	if HookExtractRequestObjectParams != nil {
		return HookExtractRequestObjectParams(request)
	}
	return nil
}

func mergeRequestParams(base, updates map[string]any) map[string]any {
	if HookMergeRequestParams != nil {
		return HookMergeRequestParams(base, updates)
	}
	return obMergeRequestParams(base, updates)
}

func protocolLabelFromPath(path, sourceProtocol string) string {
	if HookProtocolLabelFromPath != nil {
		return HookProtocolLabelFromPath(path, sourceProtocol)
	}
	return obProtocolLabel(path, sourceProtocol)
}

func extractVertexUpstreamParams(generationConfig map[string]any, model, thinkingSource string, prefillFixed bool) map[string]any {
	if HookExtractVertexUpstreamParams != nil {
		return HookExtractVertexUpstreamParams(generationConfig, model, thinkingSource, prefillFixed)
	}
	return nil
}

func isDebugModeEnabled() bool {
	if HookIsDebugModeEnabled != nil {
		return HookIsDebugModeEnabled()
	}
	return config.Get().DebugMode
}

func debugCaptureHasRecord(requestID string) bool {
	return HookDebugCaptureHasRecord != nil && HookDebugCaptureHasRecord(requestID)
}

// ---- request_params 内置兜底（移植自 app/observability/request_params/schema.py）----

// obProtocolLabel 对应 protocol_label_from_path(path, source_protocol)。
func obProtocolLabel(path, sourceProtocol string) string {
	if sourceProtocol != "" {
		switch strings.ToLower(strings.TrimSpace(pyStr(sourceProtocol))) {
		case "responses":
			return "Responses"
		case "claude":
			return "Claude"
		case "gemini":
			return "Gemini"
		case "embedding":
			return "Embedding"
		case "chat":
			return "Chat"
		}
	}
	switch {
	case strings.Contains(path, "/responses"):
		return "Responses"
	case strings.Contains(path, "/messages"):
		return "Claude"
	case strings.Contains(path, "/models/"):
		return "Gemini"
	case strings.Contains(path, "embedding") || strings.Contains(path, "/vector/"):
		return "Embedding"
	}
	return "Chat"
}

// obExtractAPIVersion 对应 _extract_api_version(path)。
func obExtractAPIVersion(path string) any {
	for _, ver := range []string{"v1beta", "v1alpha", "v1"} {
		if strings.Contains(path, "/"+ver+"/models/") {
			return ver
		}
	}
	return nil
}

// obDefaultRequestParams 对应 default_request_params(path)。
func obDefaultRequestParams(path string) map[string]any {
	streamRequested := any(nil)
	if strings.Contains(path, ":streamGenerateContent") {
		streamRequested = true
	} else if strings.Contains(path, ":generateContent") {
		streamRequested = false
	}
	return map[string]any{
		"protocol":                    obProtocolLabel(path, ""),
		"api_version":                 obExtractAPIVersion(path),
		"stream_requested":            streamRequested,
		"message_count":               nil,
		"has_system_prompt":           nil,
		"image_count":                 0,
		"cache_key_prefix":            nil,
		"requested_max_output_tokens": nil,
		"max_output_tokens":           nil,
		"requested_thinking":          map[string]any{},
		"effective_thinking":          map[string]any{},
		"thinking_label":              "",
		"temperature":                 nil,
		"top_p":                       nil,
		"top_k":                       nil,
		"candidate_count":             nil,
		"seed":                        nil,
		"stop_count":                  nil,
		"presence_penalty":            nil,
		"frequency_penalty":           nil,
		"response_format":             nil,
		"tools_count":                 0,
		"tool_choice":                 nil,
		"parallel_tool_calls":         nil,
		"search_enabled":              false,
		"prefill_fixed":               false,
	}
}

// obDictMerge 对应 _dict_merge(target, patch)。
func obDictMerge(target, patch map[string]any) {
	for key, value := range patch {
		if value == nil {
			continue
		}
		if sub, ok := value.(map[string]any); ok {
			if len(sub) == 0 {
				continue
			}
			if existing, ok := target[key].(map[string]any); ok {
				merged := make(map[string]any, len(existing))
				for k, v := range existing {
					merged[k] = v
				}
				obDictMerge(merged, sub)
				target[key] = merged
			} else {
				copied := make(map[string]any, len(sub))
				for k, v := range sub {
					copied[k] = v
				}
				target[key] = copied
			}
			continue
		}
		target[key] = value
	}
}

// thousands 对应 f"{n:,}"：每三位加逗号。
func thousands(n int) string {
	s := strconv.Itoa(abs(n))
	var b strings.Builder
	first := len(s) % 3
	if first == 0 {
		first = 3
	}
	b.WriteString(s[:first])
	for i := first; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	if n < 0 {
		return "-" + b.String()
	}
	return b.String()
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// obFormatThinkingLabel 对应 format_thinking_label(thinking)。
func obFormatThinkingLabel(thinking map[string]any) string {
	if len(thinking) == 0 {
		return ""
	}
	mode, _ := thinking["mode"].(string)
	level := ""
	if s, ok := thinking["level"].(string); ok {
		level = cleanLevel(s)
	}
	budget, hasBudget := intOrNone(thinking["budget"])
	enabled := thinking["enabled"]
	switch {
	case mode == "unsupported":
		return "不支持思考"
	case level != "":
		return "等级 " + level
	case hasBudget:
		switch budget {
		case 0:
			return "关闭 (0)"
		case -1:
			return "动态 (-1)"
		}
		return "预算 " + thousands(budget)
	}
	if enabled == false {
		return "关闭"
	}
	if mode == "default" {
		return "模型默认"
	}
	if enabled == true {
		return "已启用"
	}
	return ""
}

// obComputeThinkingLabel 对应 _compute_thinking_label(params)。
func obComputeThinkingLabel(params map[string]any) string {
	for _, key := range []string{"effective_thinking", "requested_thinking"} {
		if section, ok := params[key].(map[string]any); ok && len(section) > 0 {
			if label := obFormatThinkingLabel(section); label != "" {
				return label
			}
		}
	}
	return ""
}

func isZeroNum(num any) bool {
	switch t := num.(type) {
	case int:
		return t == 0
	case float64:
		return t == 0
	}
	return false
}

// obMergeRequestParams 对应 merge_request_params(base, updates)。
func obMergeRequestParams(base, updates map[string]any) map[string]any {
	result := make(map[string]any)
	if base != nil {
		for k, v := range base {
			result[k] = v
		}
	} else {
		result = obDefaultRequestParams("")
	}
	if len(updates) == 0 {
		result["thinking_label"] = obComputeThinkingLabel(result)
		return result
	}
	for key, value := range updates {
		if key == "requested_thinking" || key == "effective_thinking" {
			if sub, isMap := value.(map[string]any); isMap {
				if len(sub) == 0 {
					continue
				}
				if key == "requested_thinking" {
					existing := make(map[string]any)
					if prev, ok := result[key].(map[string]any); ok {
						for k, v := range prev {
							existing[k] = v
						}
					}
					obDictMerge(existing, sub)
					result[key] = existing
				} else {
					filtered := make(map[string]any, len(sub))
					for k, v := range sub {
						if v != nil {
							filtered[k] = v
						}
					}
					result[key] = filtered
				}
				continue
			}
		}
		switch key {
		case "search_enabled", "prefill_fixed":
			result[key] = truthy(result[key]) || truthy(value)
			continue
		case "image_count":
			if iv, ok := intOrNone(value); ok {
				cur, _ := intOrNone(result[key])
				if iv > cur {
					result[key] = iv
				}
			}
			continue
		case "tools_count":
			if iv, ok := intOrNone(value); ok && (iv > 0 || !truthy(result[key])) {
				result[key] = iv
			}
			continue
		case "presence_penalty", "frequency_penalty":
			if num := numOrNone(value); num != nil {
				if !isZeroNum(num) || result[key] != nil {
					result[key] = num
				}
			}
			continue
		case "requested_max_output_tokens":
			if iv, ok := posIntOrNone(value); ok && result[key] == nil {
				result[key] = iv
			}
			continue
		case "max_output_tokens":
			if iv, ok := posIntOrNone(value); ok {
				result[key] = iv
				if result["requested_max_output_tokens"] == nil {
					result["requested_max_output_tokens"] = iv
				}
			}
			continue
		}
		if value != nil {
			result[key] = value
		}
	}
	if result["max_output_tokens"] == nil && result["requested_max_output_tokens"] != nil {
		result["max_output_tokens"] = result["requested_max_output_tokens"]
	}
	result["thinking_label"] = obComputeThinkingLabel(result)
	return result
}
