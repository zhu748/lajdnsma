package orchestrator

import (
	"context"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/logging"
)

// filterModelNames 对应 filter_model_names：白名单优先，否则排除黑名单。
func filterModelNames(available, whitelist, blocked []string) []string {
	if len(whitelist) > 0 {
		allowed := make(map[string]struct{}, len(whitelist))
		for _, model := range whitelist {
			allowed[model] = struct{}{}
		}
		filtered := make([]string, 0, len(available))
		for _, model := range available {
			if _, ok := allowed[model]; ok {
				filtered = append(filtered, model)
			}
		}
		return filtered
	}
	denied := make(map[string]struct{}, len(blocked))
	for _, model := range blocked {
		denied[model] = struct{}{}
	}
	filtered := make([]string, 0, len(available))
	for _, model := range available {
		if _, ok := denied[model]; ok {
			continue
		}
		filtered = append(filtered, model)
	}
	return filtered
}

// baseModelName 近似 parse_model_request(model).base_model_name：去掉 models/ 前缀与 @ 版本后缀。
func baseModelName(model string) string {
	name := strings.TrimPrefix(model, "models/")
	if index := strings.IndexByte(name, '@'); index >= 0 {
		name = name[:index]
	}
	return name
}

// mapToAvailableModel 对应 protocol_handlers._map_to_available_model：
// 把客户端模型名映射到当前可用的 Gemini 模型（Claude 入口用；Responses 入口已在 ConvertRequest 内完成）。
func (rt *Runtime) mapToAvailableModel(ctx context.Context, request *core.ChatCompletionRequest, aliases map[string]any, aliasOrder []string, defaultModel, logMessage string) {
	if request == nil {
		return
	}
	models := rt.models()
	originalModel := request.Model
	if config.Get().EnableVertex {
		mapped := gemini.SelectAliasModelOrdered(originalModel, aliases, aliasOrder)
		if mapped == "" && !strings.HasPrefix(baseModelName(originalModel), "gemini-") {
			mapped = defaultModel
		}
		if mapped != "" {
			request.Model = mapped
		}
		return
	}
	for _, model := range models {
		if model == originalModel {
			return
		}
	}
	fallback := gemini.SelectAliasModelOrdered(originalModel, aliases, aliasOrder)
	if fallback != "" && !containsModel(models, fallback) {
		fallback = ""
	}
	if fallback == "" {
		fallback = defaultModel
	}
	if fallback != "" && !containsModel(models, fallback) {
		fallback = ""
	}
	if fallback == "" {
		whitelisted := filterModelNames(models, config.Get().WhitelistModels, nil)
		if len(whitelisted) > 0 {
			fallback = whitelisted[0]
		}
	}
	if fallback == "" {
		return
	}
	request.Model = fallback
	logging.Infof(ctx, logMessage, "model", originalModel, "mapped_model", fallback)
}

func containsModel(models []string, target string) bool {
	for _, model := range models {
		if model == target {
			return true
		}
	}
	return false
}
