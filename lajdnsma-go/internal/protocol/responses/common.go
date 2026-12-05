// Package responses 对应 Python 侧 app/utils/responses_requests.py 与 responses_stream.py：
// OpenAI Responses API 的入站请求转换（→ ChatCompletionRequest）、SSE 流编码器
// （openai_stream_to_responses_stream）以及非流式响应对象构造。
//
// 共享的协议底座（protocol_common.py / protocol_validation.py / response.py /
// protocol_nonstream.py）由 internal/protocol/openai 提供，本包只做 Responses 特有的适配。
package responses

import (
	"context"
	"slices"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/vertex"
)

// ResolveModelAlias 对应 protocol_handlers._resolve_responses_model_alias →
// _map_to_available_model(request, "RESPONSES_MODEL_ALIASES", "RESPONSES_DEFAULT_MODEL",
// "Responses 模型已映射到 Gemini 模型")：把 OpenAI / Codex 的模型名映射到可用的 Gemini 模型。
// 返回映射后的模型名；无法映射时原样返回。
func ResolveModelAlias(ctx context.Context, model string) string {
	settings := config.CurrentGenerationSettings(ctx).Settings
	if settings.EnableVertex {
		// Vertex 模式：先查别名；模型名本身不是 gemini-* 时才回落到默认模型。
		mapped := gemini.SelectAliasModelOrdered(model, settings.ResponsesModelAliases, settings.ResponsesModelAliasesOrder)
		if mapped == "" && !strings.HasPrefix(vertex.ParseModelRequest(model).BaseModelName, "gemini-") {
			mapped = settings.ResponsesDefaultModel
		}
		if mapped != "" {
			return mapped
		}
		return model
	}

	available := gemini.AvailableModelNames(settings.Search.SearchMode)
	if slices.Contains(available, model) {
		return model
	}
	fallback := gemini.SelectAliasModelOrdered(model, settings.ResponsesModelAliases, settings.ResponsesModelAliasesOrder)
	if fallback != "" && !slices.Contains(available, fallback) {
		fallback = ""
	}
	if fallback == "" {
		fallback = settings.ResponsesDefaultModel
	}
	if fallback != "" && !slices.Contains(available, fallback) {
		fallback = ""
	}
	if fallback == "" {
		// 白名单为空表示不限制，否则取第一个在白名单内的可用模型。
		for _, candidate := range available {
			if len(settings.WhitelistModels) == 0 || slices.Contains(settings.WhitelistModels, candidate) {
				fallback = candidate
				break
			}
		}
	}
	if fallback != "" {
		logging.Infof(ctx, "Responses 模型已映射到 Gemini 模型", "model", model, "mapped_model", fallback)
		return fallback
	}
	return model
}

// pyTruthy 对应 Python 的真值判断（None / False / 0 / "" / [] / {} 为假）。
func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// asString 读取字符串值；非字符串返回空串（Python 侧会原样传递并在校验时报错，
// Go 的 Model 字段为 string，这里等价于“别名目标无效”）。
func asString(v any) string {
	s, _ := v.(string)
	return s
}

// pyOr 对应 Python 的 `a or b`。
func pyOr(a, b any) any {
	if pyTruthy(a) {
		return a
	}
	return b
}
