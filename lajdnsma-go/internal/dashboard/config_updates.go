// config_updates.go 对应 app/api/dashboard/config_updates.py：POST /update-config
// 按配置项键名分派的声明式注册表 + 专用副作用 handler。
package dashboard

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/debugcapture"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// ---------------------------------------------------------------------------
// 类型校验助手
// ---------------------------------------------------------------------------

// boolSetting 对应 _bool_setting。
func boolSetting(value any) (bool, error) {
	parsed, ok := value.(bool)
	if !ok {
		return false, httpError(http.StatusUnprocessableEntity, "参数类型错误：应为布尔值")
	}
	return parsed, nil
}

// intSetting 对应 _int_setting：接受整数、整数字符串与整数值浮点数，不静默截断。
func intSetting(value any, errMsg string, minAllowed int) (int, error) {
	invalid := httpError(http.StatusUnprocessableEntity, fmt.Sprintf("参数类型错误：%s，应为整数", errMsg))
	var parsed int64
	switch typed := value.(type) {
	case bool:
		return 0, invalid
	case int:
		parsed = int64(typed)
	case int32:
		parsed = int64(typed)
	case int64:
		parsed = typed
	case float32:
		f := float64(typed)
		if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
			return 0, invalid
		}
		parsed = int64(f)
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed != math.Trunc(typed) {
			return 0, invalid
		}
		parsed = int64(typed)
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		if err != nil {
			return 0, invalid
		}
		parsed = n
	default:
		return 0, invalid
	}
	if parsed < int64(minAllowed) || parsed > int64(math.MaxInt32) {
		return 0, invalid
	}
	return int(parsed), nil
}

// floatSetting 对应 _float_setting：仅接受有限且大于 0 的数字。
func floatSetting(value any, errMsg string) (float64, error) {
	invalid := httpError(http.StatusUnprocessableEntity, fmt.Sprintf("参数类型错误：%s，应为有限数字", errMsg))
	var parsed float64
	switch typed := value.(type) {
	case bool:
		return 0, invalid
	case int:
		parsed = float64(typed)
	case int64:
		parsed = float64(typed)
	case float32:
		parsed = float64(typed)
	case float64:
		parsed = typed
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, invalid
		}
		parsed = f
	default:
		return 0, invalid
	}
	if math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed <= 0 {
		return 0, invalid
	}
	return parsed, nil
}

// strSetting 对应 _str_setting。
func strSetting(value any, errMsg string) (string, error) {
	if errMsg == "" {
		errMsg = "参数类型错误：应为字符串"
	}
	text, ok := value.(string)
	if !ok {
		return "", httpError(http.StatusUnprocessableEntity, errMsg)
	}
	return text, nil
}

// ---------------------------------------------------------------------------
// 声明式字段定义
// ---------------------------------------------------------------------------

// configHandler 处理单个配置项；返回非 nil payload 时直接作为响应体。
type configHandler func(ctx context.Context, value any) (map[string]any, error)

// intField 描述一个整数配置项。
type intField struct {
	label  string
	errMsg string
	min    int
	set    func(*config.Settings, int)
}

// boolField 描述一个布尔配置项。
type boolField struct {
	label string
	set   func(*config.Settings, bool)
}

// debugLimitField 描述调试抓包的容量上限配置项。
type debugLimitField struct {
	errMsg   string
	min      int
	max      int
	maxErr   string
	logLabel string
	unit     string
	set      func(*config.Settings, int)
}

// intConfigHandler 对应 _make_int_handler。
func (h *Handler) intConfigHandler(field intField) configHandler {
	return func(ctx context.Context, value any) (map[string]any, error) {
		parsed, err := intSetting(value, field.errMsg, field.min)
		if err != nil {
			return nil, err
		}
		if err := config.UpdateAndSave(func(s *config.Settings) { field.set(s, parsed) }); err != nil {
			return nil, err
		}
		logging.Infof(ctx, fmt.Sprintf("%s已更新为：%d", field.label, parsed))
		return nil, nil
	}
}

// boolConfigHandler 对应 _make_bool_handler。
func (h *Handler) boolConfigHandler(field boolField) configHandler {
	return func(ctx context.Context, value any) (map[string]any, error) {
		parsed, err := boolSetting(value)
		if err != nil {
			return nil, err
		}
		if err := config.UpdateAndSave(func(s *config.Settings) { field.set(s, parsed) }); err != nil {
			return nil, err
		}
		logging.Infof(ctx, fmt.Sprintf("%s已更新为：%s", field.label, pyBool(parsed)))
		return nil, nil
	}
}

// ---------------------------------------------------------------------------
// 可用模型刷新
// ---------------------------------------------------------------------------

// refreshAvailableModels 对应 _refresh_available_models：逐个密钥探测，成功即停。
func (h *Handler) refreshAvailableModels(ctx context.Context, keys []string,
	probeMsg, successMsg, emptyMsg, errorMsg string) {
	if errorMsg == "" {
		errorMsg = "刷新可用模型列表时发生错误: {error}"
	}
	for _, key := range keys {
		keyID := strings.TrimPrefix(redact.KeyHexID(key), "key#")
		logging.Infof(ctx, formatMessage(probeMsg, "key_id", keyID))

		var err error
		if h.deps.RefreshModels != nil {
			err = h.deps.RefreshModels(ctx, []string{key})
		} else {
			err = gemini.NewClientForKey(key).RefreshModels(ctx, key)
		}
		if err != nil {
			logging.Warnf(ctx, formatMessage(errorMsg, "error", err.Error()))
			if ctx.Err() != nil {
				return
			}
			continue
		}
		models := gemini.GetAvailableModels()
		if len(models) > 0 {
			logging.Infof(ctx, formatMessage(successMsg, "count", strconv.Itoa(len(models))))
			return
		}
	}
	if emptyMsg != "" {
		logging.Warnf(ctx, emptyMsg)
	}
}

// ---------------------------------------------------------------------------
// 专用 handler
// ---------------------------------------------------------------------------

// updateFakeStreaming 对应 _update_fake_streaming。
func (h *Handler) updateFakeStreaming(ctx context.Context, value any) (map[string]any, error) {
	parsed, err := boolSetting(value)
	if err != nil {
		return nil, err
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.FakeStreaming = parsed }); err != nil {
		return nil, err
	}
	logging.Infof(ctx, fmt.Sprintf("假流式请求已更新为：%s", pyBool(parsed)))
	// Python 会额外同步到 Vertex 的 app_config；Go 侧 config 是唯一真源。
	logging.Infof(ctx, fmt.Sprintf("已同步更新Vertex中的假流式设置为：%s", pyBool(parsed)))
	return nil, nil
}

// updateFakeStreamingInterval 对应 _update_fake_streaming_interval。
func (h *Handler) updateFakeStreamingInterval(ctx context.Context, value any) (map[string]any, error) {
	parsed, err := floatSetting(value, "假流式间隔必须大于0")
	if err != nil {
		return nil, err
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.FakeStreamingInterval = parsed }); err != nil {
		return nil, err
	}
	logging.Infof(ctx, fmt.Sprintf("假流式间隔已更新为：%s", pyFloat(parsed)))
	logging.Infof(ctx, fmt.Sprintf("已同步更新Vertex中的假流式间隔设置为：%s", pyFloat(parsed)))
	return nil, nil
}

// updateSearchMode 对应 _update_search_mode。
func (h *Handler) updateSearchMode(ctx context.Context, value any) (map[string]any, error) {
	parsed, err := boolSetting(value)
	if err != nil {
		return nil, err
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.Search.SearchMode = parsed }); err != nil {
		return nil, err
	}
	logging.Infof(ctx, fmt.Sprintf("联网搜索模式已更新为：%s", pyBool(parsed)))
	// 搜索模式影响可用的生成模型集合：重置密钥栈并刷新模型列表
	// （config_updates.py:154-167）。
	h.resetKeyStack()
	h.refreshAvailableModels(ctx, h.keys().Keys(),
		"使用API密钥 key#{key_id} 刷新可用模型列表",
		"可用模型列表已更新，当前模型数量：{count}",
		"没有可用的API密钥，无法刷新可用模型列表",
		"")
	return nil, nil
}

// updateSearchPrompt 对应 _update_search_prompt。
func (h *Handler) updateSearchPrompt(ctx context.Context, value any) (map[string]any, error) {
	parsed, err := strSetting(value, "")
	if err != nil {
		return nil, err
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.Search.SearchPrompt = parsed }); err != nil {
		return nil, err
	}
	logging.Infof(ctx, fmt.Sprintf("联网搜索提示已更新为：%s", parsed))
	return nil, nil
}

// updateVertexExpressAPIKey 对应 _update_vertex_express_api_key。
func (h *Handler) updateVertexExpressAPIKey(ctx context.Context, value any) (map[string]any, error) {
	parsed, err := strSetting(value, "")
	if err != nil {
		return nil, err
	}
	if parsed == "" || strings.ToLower(parsed) == "true" {
		logging.Infof(ctx, "Vertex Express API Key未更新，因为值为空或为'true'")
		return nil, nil
	}
	config.Update(func(s *config.Settings) { s.VertexExpressAPIKey = parsed })
	logging.Infof(ctx, fmt.Sprintf("Vertex Express API Key已更新，共%d个有效密钥", len(splitKeys(parsed))))
	if h.deps.RefreshVertexModels != nil && h.deps.RefreshVertexModels(ctx) {
		logging.Infof(ctx, "更新Express API Key后成功刷新模型配置")
	} else {
		logging.Warnf(ctx, "更新Express API Key后刷新模型配置失败，将使用默认模型或现有缓存")
	}
	return nil, nil
}

// updateGoogleCredentialsJSON 对应 _update_google_credentials_json。
func (h *Handler) updateGoogleCredentialsJSON(ctx context.Context, value any) (map[string]any, error) {
	parsed, err := strSetting(value, "参数类型错误：Google Credentials JSON 应为字符串")
	if err != nil {
		return nil, err
	}
	parsed = strings.TrimSpace(parsed)
	if parsed == "" || strings.ToLower(parsed) == "true" {
		return map[string]any{
			"status":  "success",
			"message": "Google Credentials JSON 未更新，保留原凭证",
		}, nil
	}
	if h.deps.PrepareCredentials == nil || h.deps.ReplaceCredentials == nil {
		return nil, httpError(http.StatusServiceUnavailable, "凭证管理器尚未初始化")
	}
	prepared, err := h.deps.PrepareCredentials(parsed)
	if err != nil {
		return nil, httpError(http.StatusUnprocessableEntity, err.Error())
	}
	h.credentialUpdateMu.Lock()
	defer h.credentialUpdateMu.Unlock()
	if err := h.deps.ReplaceCredentials(prepared); err != nil {
		return nil, err
	}
	config.Update(func(s *config.Settings) { s.GoogleCredentialsJSON = parsed })
	logging.Infof(ctx, fmt.Sprintf("Google Credentials JSON 已更新，共 %d 个凭证", len(prepared)))
	return nil, nil
}

// validThinkingLevels 对应 _VALID_THINKING_LEVELS。
var validThinkingLevels = map[string]bool{
	"minimal": true, "low": true, "medium": true, "high": true, "off": true,
	"none": true, "disable": true, "disabled": true, "dynamic": true, "auto": true,
}

// updateMaxThinkingModelLevels 对应 _update_max_thinking_model_levels。
func (h *Handler) updateMaxThinkingModelLevels(ctx context.Context, value any) (map[string]any, error) {
	raw, ok := value.(map[string]any)
	if !ok {
		return nil, httpError(http.StatusUnprocessableEntity,
			"参数类型错误：max_thinking_model_levels 应为 JSON 对象（模型名 → 等级）")
	}
	names := make([]string, 0, len(raw))
	for name := range raw {
		names = append(names, name)
	}
	sort.Strings(names)

	cleaned := make(map[string]any, len(raw))
	for _, name := range names {
		key := strings.TrimSpace(name)
		if key == "" {
			continue
		}
		entry := raw[name]
		switch typed := entry.(type) {
		case bool:
			return nil, httpError(http.StatusUnprocessableEntity,
				fmt.Sprintf("模型 %s 的思考等级值无效：应为 minimal/low/medium/high、off、dynamic 或数字", key))
		case string:
			normalized := strings.ToLower(strings.TrimSpace(typed))
			if validThinkingLevels[normalized] {
				cleaned[key] = normalized
				continue
			}
			budget, err := intSetting(typed, fmt.Sprintf("模型 %s 的 budget 必须为不小于 -1 的整数", key), -1)
			if err != nil {
				return nil, err
			}
			cleaned[key] = budget
		case int, int64, float64, float32:
			budget, err := intSetting(typed, fmt.Sprintf("模型 %s 的 budget 必须为不小于 -1 的整数", key), -1)
			if err != nil {
				return nil, err
			}
			cleaned[key] = budget
		default:
			return nil, httpError(http.StatusUnprocessableEntity,
				fmt.Sprintf("模型 %s 的思考等级值无效：应为 minimal/low/medium/high、off、dynamic 或数字", key))
		}
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.MaxThinkingModelLevels = cleaned }); err != nil {
		return nil, err
	}
	logging.Infof(ctx, fmt.Sprintf("按模型思考等级已更新，共 %d 项", len(cleaned)))
	return nil, nil
}

// updateGeminiAPIKeys 对应 _update_gemini_api_keys。
func (h *Handler) updateGeminiAPIKeys(ctx context.Context, value any) (map[string]any, error) {
	raw, ok := value.(string)
	if !ok {
		return nil, httpError(http.StatusUnprocessableEntity, "参数类型错误：API密钥应为逗号分隔的字符串")
	}
	normalized := strings.ReplaceAll(strings.ReplaceAll(raw, "\n", ","), "\r", ",")
	newKeys := splitKeys(normalized)
	if len(newKeys) == 0 {
		return nil, httpError(http.StatusBadRequest, "未提供有效的API密钥")
	}

	h.keyUpdateMu.Lock()
	config.Update(func(s *config.Settings) {
		merged := dedupeStrings(append(splitKeys(s.GeminiAPIKeys), newKeys...))
		s.GeminiAPIKeys = strings.Join(merged, ",")
	})
	addedCount := h.keys().AddKeys(newKeys...)
	h.keyUpdateMu.Unlock()

	if len(gemini.GetAvailableModels()) == 0 {
		h.refreshAvailableModels(ctx, newKeys,
			"使用新添加的API密钥 key#{key_id} 获取可用模型列表",
			"成功获取可用模型列表，共 {count} 个模型",
			"",
			"获取可用模型列表时发生错误: {error}")
	}
	logging.Infof(ctx, fmt.Sprintf("已添加 %d 个新API密钥，当前共有 %d 个", addedCount, h.keys().Len()))
	return nil, nil
}

// updateKeyRotationStrategy 对应 _update_key_rotation_strategy。
func (h *Handler) updateKeyRotationStrategy(ctx context.Context, value any) (map[string]any, error) {
	raw, ok := value.(string)
	if !ok {
		return nil, httpError(http.StatusUnprocessableEntity,
			"参数类型错误：key_rotation_strategy 应为字符串 'fill' 或 'polling'")
	}
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized != "fill" && normalized != "polling" {
		return nil, httpError(http.StatusUnprocessableEntity,
			fmt.Sprintf("不支持的 key_rotation_strategy 值：%s（仅支持 'fill' 或 'polling'）", raw))
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.KeyRotationStrategy = normalized }); err != nil {
		return nil, err
	}
	h.resetKeyStack()
	desc := "固定使用一个密钥直到额度耗尽"
	if normalized != "fill" {
		desc = "轮询使用全部密钥"
	}
	logging.Infof(ctx, fmt.Sprintf("密钥轮换策略已更新为：%s （%s）", normalized, desc))
	return nil, nil
}

// updatePvpMode 对应 _update_pvp_mode。
func (h *Handler) updatePvpMode(ctx context.Context, value any) (map[string]any, error) {
	parsed, ok := value.(bool)
	if !ok {
		return nil, httpError(http.StatusUnprocessableEntity, "参数类型错误：pvp_mode 应为布尔值")
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.PvpMode = parsed }); err != nil {
		return nil, err
	}
	logging.Infof(ctx, fmt.Sprintf("PVP 模式已更新为：%s", pyBool(parsed)))
	if parsed && strings.TrimSpace(config.Get().PvpKey) == "" {
		logging.Warnf(ctx, "PVP 模式已开启但未指定 Key（pvp_key 为空），本次开启不会生效；请在面板填写指定 Key")
	}
	return nil, nil
}

// updatePvpKey 对应 _update_pvp_key。
func (h *Handler) updatePvpKey(ctx context.Context, value any) (map[string]any, error) {
	raw, ok := value.(string)
	if !ok {
		return nil, httpError(http.StatusUnprocessableEntity, "参数类型错误：pvp_key 应为字符串")
	}
	selector := keypool.SanitizePVPSelector(raw)
	if err := config.UpdateAndSave(func(s *config.Settings) { s.PvpKey = selector }); err != nil {
		return nil, err
	}
	if selector == "" {
		logging.Infof(ctx, "PVP 指定密钥已清空（PVP 模式将不再生效）")
		return nil, nil
	}
	if resolved, found := h.keys().ResolvePVPKey(true); found && resolved != "" {
		logging.Infof(ctx, fmt.Sprintf("PVP 指定密钥已设置，匹配到 %s", redact.KeyHexID(resolved)))
	} else {
		logging.Warnf(ctx, "PVP 指定密钥已保存，但当前密钥池未匹配到该标识；密钥池变化后自动生效，期间回退正常轮换策略")
	}
	return nil, nil
}

// mappingFields 描述某一协议的默认模型 + 别名表字段。
type mappingFields struct {
	label      string
	getDefault func(*config.Settings) string
	setDefault func(*config.Settings, string)
	getAliases func(*config.Settings) map[string]any
	setAliases func(*config.Settings, map[string]any)
	// setAliasesOrder 记录别名表的键序（Python 按 JSON 声明序取第一个匹配的
	// 通配模式）。为 nil 时下游退回按字符串排序的确定性顺序。
	setAliasesOrder func(*config.Settings, []string)
}

// modelMappingConfigHandler 对应 _make_model_mapping_handler。
func (h *Handler) modelMappingConfigHandler(validate mappingValidator, fields mappingFields, isAliases bool) configHandler {
	return func(ctx context.Context, value any) (map[string]any, error) {
		if isAliases {
			// Python: validator(getattr(settings, default_attr), config_value)
			_, aliases, err := validate(fields.getDefault(config.Get()), value)
			if err != nil {
				return nil, err
			}
			// 值已解析成 map，键序只能回到原始请求体里取。
			var order []string
			if fields.setAliasesOrder != nil {
				if frag := jsonFieldRaw(bodyRawFromContext(ctx), "value"); len(frag) > 0 {
					_, order = config.DecodeOrderedDict(frag)
				}
			}
			if err := config.UpdateAndSave(func(s *config.Settings) {
				fields.setAliases(s, aliases)
				if fields.setAliasesOrder != nil {
					fields.setAliasesOrder(s, order)
				}
			}); err != nil {
				return nil, err
			}
			logging.Infof(ctx, fmt.Sprintf("%s 模型别名已更新，共 %d 条", fields.label, len(aliases)))
			return nil, nil
		}
		// Python: validator(config_value, getattr(settings, aliases_attr))
		defaultModel, _, err := validate(value, fields.getAliases(config.Get()))
		if err != nil {
			return nil, err
		}
		if err := config.UpdateAndSave(func(s *config.Settings) { fields.setDefault(s, defaultModel) }); err != nil {
			return nil, err
		}
		label := defaultModel
		if label == "" {
			label = "自动选择"
		}
		logging.Infof(ctx, fmt.Sprintf("%s 默认模型已更新为：%s", fields.label, label))
		return nil, nil
	}
}

// updateDebugMode 对应 _update_debug_mode。
func (h *Handler) updateDebugMode(ctx context.Context, value any) (map[string]any, error) {
	parsed, err := boolSetting(value)
	if err != nil {
		return nil, err
	}
	if err := config.UpdateAndSave(func(s *config.Settings) { s.DebugMode = parsed }); err != nil {
		return nil, err
	}
	if parsed {
		logging.Infof(ctx, "调试模式已开启：将完整记录上游请求与模型回复（仅支持下载导出）")
	} else {
		logging.Infof(ctx, "调试模式已关闭")
	}
	return nil, nil
}

// debugLimitConfigHandler 对应 _make_debug_limit_handler。
func (h *Handler) debugLimitConfigHandler(field debugLimitField) configHandler {
	return func(ctx context.Context, value any) (map[string]any, error) {
		parsed, err := intSetting(value, field.errMsg, field.min)
		if err != nil {
			return nil, err
		}
		if parsed > field.max {
			return nil, httpError(http.StatusUnprocessableEntity, field.maxErr)
		}
		if err := config.UpdateAndSave(func(s *config.Settings) { field.set(s, parsed) }); err != nil {
			return nil, err
		}
		removed := 0
		if debugcapture.DefaultStore != nil {
			removed = debugcapture.DefaultStore.ApplyRetentionLimits()
		}
		suffix := ""
		if removed > 0 {
			suffix = fmt.Sprintf("（已按新上限清理 %d 条旧记录）", removed)
		}
		logging.Infof(ctx, fmt.Sprintf("%s已更新为：%d %s%s", field.logLabel, parsed, field.unit, suffix))
		return nil, nil
	}
}

// githubTokenPattern 对应 re.fullmatch(r"[A-Za-z0-9_-]+", token)。
var githubTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// updateGithubToken 对应 _update_github_token。
func (h *Handler) updateGithubToken(ctx context.Context, value any) (map[string]any, error) {
	token, err := strSetting(value, "参数类型错误：GitHub Token 应为字符串")
	if err != nil {
		return nil, err
	}
	token = strings.TrimSpace(token)
	if token != "" {
		if hasSpace(token) {
			return nil, httpError(http.StatusUnprocessableEntity,
				"参数格式错误：GitHub Token 不能包含空格或换行")
		}
		if !githubTokenPattern.MatchString(token) {
			return nil, httpError(http.StatusUnprocessableEntity,
				"参数格式错误：GitHub Token 只能包含字母、数字、下划线和连字符")
		}
		if len(token) < 20 || len(token) > 255 {
			return nil, httpError(http.StatusUnprocessableEntity,
				"参数格式错误：GitHub Token 长度应在 20 到 255 之间")
		}
	}

	source := h.deploy.saveGithubToken(token)
	hint := h.deploy.maskToken(h.deploy.githubToken())
	var message string
	if token == "" {
		logging.Infof(ctx, "GitHub Token 已清除（上游比对将退回匿名调用，可能被限流）")
		message = "GitHub Token 已清除"
	} else if source == "env" {
		logging.Infof(ctx, fmt.Sprintf("GitHub Token 已保存（%s），但环境变量优先，当前生效的是环境变量里的值", hint))
		message = "GitHub Token 已保存；当前生效的是环境变量中的 token"
	} else {
		logging.Infof(ctx, fmt.Sprintf("GitHub Token 已保存（%s，来源 %s）", hint, source))
		message = "GitHub Token 已保存"
	}

	return map[string]any{
		"status":              "success",
		"message":             message,
		"github_token_set":    h.deploy.githubToken() != "",
		"github_token_hint":   hint,
		"github_token_source": source,
	}, nil
}

// ---------------------------------------------------------------------------
// 注册表与端点
// ---------------------------------------------------------------------------

// configHandlers 构建配置项注册表（Python 的 CONFIG_HANDLERS）。
func (h *Handler) configHandlers() map[string]configHandler {
	return map[string]configHandler{
		// 限流 / 并发 / 重试
		"max_requests_per_minute": h.intConfigHandler(intField{
			label: "每分钟请求限制", errMsg: "每分钟请求限制必须大于0", min: 1,
			set: func(s *config.Settings, v int) { s.MaxRequestsPerMinute = v },
		}),
		"max_requests_per_day_per_ip": h.intConfigHandler(intField{
			label: "每IP每日请求限制", errMsg: "每IP每日请求限制必须大于0", min: 1,
			set: func(s *config.Settings, v int) { s.MaxRequestsPerDayPerIP = v },
		}),
		"concurrent_requests": h.intConfigHandler(intField{
			label: "并发请求数", errMsg: "并发请求数必须大于0", min: 1,
			set: func(s *config.Settings, v int) { s.ConcurrentRequests = v },
		}),
		"increase_concurrent_on_failure": h.intConfigHandler(intField{
			label: "失败时增加的并发数", errMsg: "失败时增加的并发数不能为负数", min: 0,
			set: func(s *config.Settings, v int) { s.IncreaseConcurrentOnFailure = v },
		}),
		"max_concurrent_requests": h.intConfigHandler(intField{
			label: "最大并发请求数", errMsg: "最大并发请求数必须大于0", min: 1,
			set: func(s *config.Settings, v int) { s.MaxConcurrentRequests = v },
		}),
		"max_retry_num": h.intConfigHandler(intField{
			label: "最大重试次数", errMsg: "最大重试次数必须大于0", min: 1,
			set: func(s *config.Settings, v int) { s.MaxRetryNum = v },
		}),
		"max_empty_responses": h.intConfigHandler(intField{
			label: "空响应重试次数", errMsg: "空响应重试次数不能为负数", min: 0,
			set: func(s *config.Settings, v int) { s.MaxEmptyResponses = v },
		}),
		// 流式 / 随机字符串 / 联网搜索 / 调试模式
		"fake_streaming":          h.updateFakeStreaming,
		"fake_streaming_interval": h.updateFakeStreamingInterval,
		"random_string": h.boolConfigHandler(boolField{
			label: "随机字符串",
			set:   func(s *config.Settings, v bool) { s.RandomString = v },
		}),
		"random_string_length": h.intConfigHandler(intField{
			label: "随机字符串长度", errMsg: "随机字符串长度必须大于0", min: 1,
			set: func(s *config.Settings, v int) { s.RandomStringLength = v },
		}),
		"search_mode":   h.updateSearchMode,
		"search_prompt": h.updateSearchPrompt,
		"debug_mode":    h.updateDebugMode,
		"debug_max_records": h.debugLimitConfigHandler(debugLimitField{
			errMsg: "调试会话保存数量必须为大于 0 的整数", min: 1, max: 10000,
			maxErr:   "参数超出范围：调试会话保存数量不能超过 10000",
			logLabel: "调试会话保存数量上限", unit: "条",
			set: func(s *config.Settings, v int) { s.DebugMaxRecords = v },
		}),
		"debug_max_total_mb": h.debugLimitConfigHandler(debugLimitField{
			errMsg: "调试抓包容量上限必须为不小于 10 的整数（MB）", min: 10, max: 10240,
			maxErr:   "参数超出范围：调试抓包容量上限不能超过 10240 MB",
			logLabel: "调试抓包容量上限", unit: "MB",
			set: func(s *config.Settings, v int) { s.DebugMaxTotalMB = v },
		}),
		// Vertex
		"enable_vertex": h.boolConfigHandler(boolField{
			label: "Vertex AI ",
			set:   func(s *config.Settings, v bool) { s.EnableVertex = v },
		}),
		"enable_vertex_express": h.boolConfigHandler(boolField{
			label: "Vertex Express",
			set:   func(s *config.Settings, v bool) { s.EnableVertexExpress = v },
		}),
		"vertex_express_api_key":  h.updateVertexExpressAPIKey,
		"google_credentials_json": h.updateGoogleCredentialsJSON,
		// 思考
		"enable_thinking": h.boolConfigHandler(boolField{
			label: "思考功能总开关",
			set:   func(s *config.Settings, v bool) { s.EnableThinking = v },
		}),
		"max_thinking": h.boolConfigHandler(boolField{
			label: "最高思考强度",
			set:   func(s *config.Settings, v bool) { s.MaxThinking = v },
		}),
		"max_thinking_model_levels": h.updateMaxThinkingModelLevels,
		// 密钥池 / 轮换 / PVP
		"gemini_api_keys":       h.updateGeminiAPIKeys,
		"key_rotation_strategy": h.updateKeyRotationStrategy,
		"pvp_mode":              h.updatePvpMode,
		"pvp_key":               h.updatePvpKey,
		"pvp_max_retries": h.intConfigHandler(intField{
			label: "PVP 最大重试次数", errMsg: "PVP 最大重试次数必须大于等于 1", min: 1,
			set: func(s *config.Settings, v int) { s.PvpMaxRetries = v },
		}),
		// 模型映射
		"responses_default_model": h.modelMappingConfigHandler(h.validateResponsesModelMapping,
			mappingFields{
				label:      "Responses",
				getDefault: func(s *config.Settings) string { return s.ResponsesDefaultModel },
				setDefault: func(s *config.Settings, v string) { s.ResponsesDefaultModel = v },
				getAliases: func(s *config.Settings) map[string]any { return s.ResponsesModelAliases },
				setAliases: func(s *config.Settings, v map[string]any) { s.ResponsesModelAliases = v },
			}, false),
		"responses_model_aliases": h.modelMappingConfigHandler(h.validateResponsesModelMapping,
			mappingFields{
				label:           "Responses",
				getDefault:      func(s *config.Settings) string { return s.ResponsesDefaultModel },
				setDefault:      func(s *config.Settings, v string) { s.ResponsesDefaultModel = v },
				getAliases:      func(s *config.Settings) map[string]any { return s.ResponsesModelAliases },
				setAliases:      func(s *config.Settings, v map[string]any) { s.ResponsesModelAliases = v },
				setAliasesOrder: func(s *config.Settings, order []string) { s.ResponsesModelAliasesOrder = order },
			}, true),
		"claude_default_model": h.modelMappingConfigHandler(h.validateClaudeModelMapping,
			mappingFields{
				label:      "Claude",
				getDefault: func(s *config.Settings) string { return s.ClaudeDefaultModel },
				setDefault: func(s *config.Settings, v string) { s.ClaudeDefaultModel = v },
				getAliases: func(s *config.Settings) map[string]any { return s.ClaudeModelAliases },
				setAliases: func(s *config.Settings, v map[string]any) { s.ClaudeModelAliases = v },
			}, false),
		"claude_model_aliases": h.modelMappingConfigHandler(h.validateClaudeModelMapping,
			mappingFields{
				label:           "Claude",
				getDefault:      func(s *config.Settings) string { return s.ClaudeDefaultModel },
				setDefault:      func(s *config.Settings, v string) { s.ClaudeDefaultModel = v },
				getAliases:      func(s *config.Settings) map[string]any { return s.ClaudeModelAliases },
				setAliases:      func(s *config.Settings, v map[string]any) { s.ClaudeModelAliases = v },
				setAliasesOrder: func(s *config.Settings, order []string) { s.ClaudeModelAliasesOrder = order },
			}, true),
		// 部署信息（GitHub 上游比对）
		"github_token": h.updateGithubToken,
	}
}

// resetKeyStack 对应 Python 的 key_manager._reset_key_stack()：重建密钥栈。
func (h *Handler) resetKeyStack() {
	h.keys().ResetStack()
}

// handleUpdateConfig 对应 POST /update-config。
func (h *Handler) handleUpdateConfig(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	configKey, ok := body["key"].(string)
	if !ok || configKey == "" {
		return httpError(http.StatusBadRequest, "配置项键名必须为非空字符串")
	}
	handler, found := h.updates[configKey]
	if !found {
		return httpError(http.StatusBadRequest, fmt.Sprintf("不支持的配置项：%s", configKey))
	}

	payload, err := handler(r.Context(), body["value"])
	if err != nil {
		if isAPIError(err) {
			return err
		}
		logging.Errorf(r.Context(), fmt.Sprintf("更新配置项 %s 失败: %s", configKey, err.Error()))
		return httpError(http.StatusInternalServerError, "更新配置失败，请查看服务端日志")
	}
	if payload != nil {
		writeJSON(w, http.StatusOK, payload)
		return nil
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": fmt.Sprintf("配置项 %s 已更新", configKey),
	})
	return nil
}
