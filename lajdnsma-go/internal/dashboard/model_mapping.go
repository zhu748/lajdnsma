// model_mapping.go 对应 app/api/dashboard/model_mapping.py：Responses / Claude
// 模型映射端点与共享校验逻辑。
package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/logging"
)

// availableModels 返回当前可用模型列表（Python: GeminiClient.AVAILABLE_MODELS）。
func (h *Handler) availableModels() []string {
	if h.deps.Models != nil {
		if models := h.deps.Models(); models != nil {
			return models
		}
		return []string{}
	}
	if models := gemini.GetAvailableModels(); models != nil {
		return models
	}
	return []string{}
}

// containsModel 判断模型是否在可用列表内。
func containsModel(models []string, model string) bool {
	for _, candidate := range models {
		if candidate == model {
			return true
		}
	}
	return false
}

// validateModelMapping 校验默认模型与别名表，返回 (default_model, cleaned_aliases)。
//
// 规则：
//   - default_model 可为空字符串（表示 auto），否则必须在可用模型列表内；
//   - aliases 的键不能含空白、不能与真实模型名冲突，值必须指向可用模型。
func (h *Handler) validateModelMapping(defaultModel, aliases any, label string) (string, map[string]any, error) {
	models := h.availableModels()

	text, ok := defaultModel.(string)
	if !ok {
		return "", nil, httpError(http.StatusUnprocessableEntity, label+" default model must be a string")
	}
	text = strings.TrimSpace(text)
	if text != "" && !containsModel(models, text) {
		return "", nil, httpError(http.StatusUnprocessableEntity, label+" default model is not in available models")
	}

	aliasMap, ok := aliases.(map[string]any)
	if !ok {
		return "", nil, httpError(http.StatusUnprocessableEntity, label+" model aliases must be an object")
	}

	cleaned := make(map[string]any, len(aliasMap))
	names := make([]string, 0, len(aliasMap))
	for alias := range aliasMap {
		names = append(names, alias)
	}
	sort.Strings(names)
	for _, alias := range names {
		aliasName := strings.TrimSpace(alias)
		targetModel := strings.TrimSpace(pyStr(aliasMap[alias]))
		if aliasName == "" || targetModel == "" {
			continue
		}
		if strings.ContainsFunc(aliasName, isSpaceRune) {
			return "", nil, httpError(http.StatusUnprocessableEntity,
				fmt.Sprintf("Alias %s must not contain whitespace", aliasName))
		}
		if containsModel(models, aliasName) {
			return "", nil, httpError(http.StatusUnprocessableEntity,
				fmt.Sprintf("Alias %s conflicts with an available model", aliasName))
		}
		if !containsModel(models, targetModel) {
			return "", nil, httpError(http.StatusUnprocessableEntity,
				fmt.Sprintf("Alias %s target model is not in available models", aliasName))
		}
		cleaned[aliasName] = targetModel
	}
	return text, cleaned, nil
}

// validateResponsesModelMapping 对应 _validate_responses_model_mapping。
func (h *Handler) validateResponsesModelMapping(defaultModel, aliases any) (string, map[string]any, error) {
	return h.validateModelMapping(defaultModel, aliases, "Responses")
}

// validateClaudeModelMapping 对应 _validate_claude_model_mapping。
func (h *Handler) validateClaudeModelMapping(defaultModel, aliases any) (string, map[string]any, error) {
	return h.validateModelMapping(defaultModel, aliases, "Claude")
}

// isSpaceRune 对应 Python 的 ch.isspace()。
func isSpaceRune(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\v' || r == '\f' ||
		r == 0x85 || r == 0xA0 || (r >= 0x2000 && r <= 0x200A) || r == 0x2028 ||
		r == 0x2029 || r == 0x202F || r == 0x205F || r == 0x3000
}

// hasSpace 判断字符串是否含空白（Python: any(ch.isspace() for ch in text)）。
func hasSpace(text string) bool {
	return strings.ContainsFunc(text, isSpaceRune)
}

// mappingValidator 是模型映射校验函数类型。
type mappingValidator func(defaultModel, aliases any) (string, map[string]any, error)

// updateModelMapping 原子更新某一协议的默认模型 + 别名表。
// aliasesOrderFromBody 取请求体里 "aliases" 对象的键序；取不到时返回 nil，
// 此时下游会退回按字符串排序的确定性顺序。
func aliasesOrderFromBody(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	var probe struct {
		Aliases json.RawMessage `json:"aliases"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil || len(probe.Aliases) == 0 {
		return nil
	}
	_, order := config.DecodeOrderedDict(probe.Aliases)
	return order
}

func (h *Handler) updateModelMapping(
	r *http.Request,
	body map[string]any,
	validate mappingValidator,
	defaultSetter func(*config.Settings, string),
	aliasesSetter func(*config.Settings, map[string]any),
	aliasesOrderSetter func(*config.Settings, []string),
	responsePrefix, logLabel string,
) (map[string]any, error) {
	// Python: validate(config_data.get("default_model", ""),
	//                  config_data.get("aliases", {}))
	var defaultModel any = ""
	if raw, present := body["default_model"]; present {
		defaultModel = raw
	}
	var aliases any = map[string]any{}
	if raw, present := body["aliases"]; present {
		aliases = raw
	}

	cleanedDefault, cleanedAliases, err := validate(defaultModel, aliases)
	if err != nil {
		return nil, err
	}
	// 别名表的键序有语义（select_alias_model 取第一个匹配的通配模式），
	// 但请求体已解析成 map，只能回到原始 JSON 里取声明顺序。
	order := aliasesOrderFromBody(bodyRaw(r))
	if err := config.UpdateAndSave(func(s *config.Settings) {
		defaultSetter(s, cleanedDefault)
		aliasesSetter(s, cleanedAliases)
		if aliasesOrderSetter != nil {
			aliasesOrderSetter(s, order)
		}
	}); err != nil {
		return nil, err
	}

	label := cleanedDefault
	if label == "" {
		label = "自动选择"
	}
	logging.Infof(r.Context(), fmt.Sprintf("%s 模型映射已更新：默认模型=%s，别名=%d 条",
		logLabel, label, len(cleanedAliases)))

	return map[string]any{
		"status":                          "success",
		"message":                         logLabel + " model mapping updated",
		responsePrefix + "_default_model": cleanedDefault,
		responsePrefix + "_model_aliases": cleanedAliases,
	}, nil
}

// handleUpdateResponsesModelMapping 对应 POST /update-responses-model-mapping。
func (h *Handler) handleUpdateResponsesModelMapping(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	payload, err := h.updateModelMapping(r, body,
		h.validateResponsesModelMapping,
		func(s *config.Settings, value string) { s.ResponsesDefaultModel = value },
		func(s *config.Settings, aliases map[string]any) { s.ResponsesModelAliases = aliases },
		func(s *config.Settings, order []string) { s.ResponsesModelAliasesOrder = order },
		"responses", "Responses")
	if err != nil {
		if isAPIError(err) {
			return err
		}
		logging.Errorf(r.Context(), fmt.Sprintf("更新 Responses 模型映射失败: %s", err.Error()))
		return httpError(http.StatusInternalServerError, "Update failed, please check server logs")
	}
	writeJSON(w, http.StatusOK, payload)
	return nil
}

// handleUpdateClaudeModelMapping 对应 POST /update-claude-model-mapping。
func (h *Handler) handleUpdateClaudeModelMapping(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	payload, err := h.updateModelMapping(r, body,
		h.validateClaudeModelMapping,
		func(s *config.Settings, value string) { s.ClaudeDefaultModel = value },
		func(s *config.Settings, aliases map[string]any) { s.ClaudeModelAliases = aliases },
		func(s *config.Settings, order []string) { s.ClaudeModelAliasesOrder = order },
		"claude", "Claude")
	if err != nil {
		if isAPIError(err) {
			return err
		}
		logging.Errorf(r.Context(), fmt.Sprintf("更新 Claude 模型映射失败: %s", err.Error()))
		return httpError(http.StatusInternalServerError, "Update failed, please check server logs")
	}
	writeJSON(w, http.StatusOK, payload)
	return nil
}

// isAPIError 判断 error 是否为 HTTPException 形状。
func isAPIError(err error) bool {
	_, ok := err.(*apiError)
	return ok
}
