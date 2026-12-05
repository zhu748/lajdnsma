// 对应 app/vertex/model_loader.py：远程 vertexModels.json 的拉取 / 解析 / 缓存
// （full-jitter 退避重试）。

package vertex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sync"

	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/stealth"
)

// modelsConfig 对应 Dict[str, List[str]] 形态的模型配置。
type modelsConfig struct {
	VertexModels        []string
	VertexExpressModels []string
}

// modelsCacheState 对应 _model_cache + _cache_lock。
var modelsCacheState = struct {
	sync.Mutex
	cache *modelsConfig
}{}

// validateModelsPayload 对应 _validate_models_payload：
// 校验远程模型配置 JSON 结构，合法返回空串，否则返回错误说明。
func validateModelsPayload(data any) string {
	asDict, ok := data.(map[string]any)
	if !ok {
		return fmt.Sprintf("模型配置不是有效的JSON对象: %s", pyTypeName(data))
	}
	for _, field := range []string{"vertex_models", "vertex_express_models"} {
		value, exists := asDict[field]
		if !exists {
			return fmt.Sprintf("模型配置缺少'%s'字段", field)
		}
		if _, isList := value.([]any); !isList {
			return fmt.Sprintf("'%s'不是列表: %s", field, pyTypeName(value))
		}
	}
	return ""
}

// modelsConfigURL 对应 MODELS_CONFIG_URL 的解析顺序。
func (m *Manager) modelsConfigURL() string {
	return m.Config().ModelsConfigURL
}

// stringList 把 []any 转成 []string（跳过非字符串项）。
func stringList(value any) []string {
	items, ok := value.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if text, ok := item.(string); ok {
			out = append(out, text)
		}
	}
	return out
}

// fetchAndParseModelsConfig 对应 fetch_and_parse_models_config：
// 拉取并解析远程模型配置 JSON；失败时返回 nil（避免误覆写已有缓存）。
func (m *Manager) fetchAndParseModelsConfig(ctx context.Context) *modelsConfig {
	modelsConfigURL := m.modelsConfigURL()
	if modelsConfigURL == "" {
		errorLog(ctx, "未配置模型配置地址 MODELS_CONFIG_URL")
		return &modelsConfig{}
	}

	host := "unknown"
	if parsed, err := url.Parse(modelsConfigURL); err == nil && parsed.Host != "" {
		host = parsed.Host
	}
	infoLog(ctx, fmt.Sprintf("正在从 %s 获取模型配置", host))

	const maxRetries = 3
	var fetched *modelsConfig
	for retry := 0; retry < maxRetries; retry++ {
		errorReason := ""
		func() {
			request, err := httpx.NewJSONRequest(ctx, http.MethodGet, modelsConfigURL, nil, nil)
			if err != nil {
				errorReason = fmt.Sprintf("HTTP请求失败: %v", err)
				return
			}
			response, err := httpx.Do(ctx, request, 0)
			if err != nil {
				errorReason = fmt.Sprintf("HTTP请求失败: %v", err)
				return
			}
			defer response.Body.Close()
			raw, readErr := io.ReadAll(response.Body)
			if readErr != nil {
				errorReason = fmt.Sprintf("HTTP请求失败: %v", readErr)
				return
			}
			if response.StatusCode < 200 || response.StatusCode >= 300 {
				errorReason = fmt.Sprintf("获取/解析模型配置异常: HTTP %d: %s",
					response.StatusCode, truncateText(string(raw), 200))
				return
			}
			var data any
			if err := json.Unmarshal(raw, &data); err != nil {
				errorReason = fmt.Sprintf("JSON解析失败: %v", err)
				return
			}
			validationError := validateModelsPayload(data)
			if validationError == "" {
				asDict := data.(map[string]any)
				vertexModels := stringList(asDict["vertex_models"])
				expressModels := stringList(asDict["vertex_express_models"])
				prefixed := make([]string, 0, len(expressModels))
				for _, name := range expressModels {
					prefixed = append(prefixed, expressPrefix+name)
				}
				infoLog(ctx, fmt.Sprintf(
					"成功获取和解析模型配置。找到 %d 个标准模型和 %d 个Express模型。",
					len(vertexModels), len(expressModels),
				))
				fetched = &modelsConfig{VertexModels: vertexModels, VertexExpressModels: prefixed}
				return
			}
			errorReason = validationError
		}()
		if fetched != nil {
			return fetched
		}

		errorLog(ctx, fmt.Sprintf("%s (%d/%d)", errorReason, retry+1, maxRetries))
		if retry < maxRetries-1 {
			delay := stealth.FullJitterBackoff(retry+1, 1.0, 4.0)
			infoLog(ctx, fmt.Sprintf("将在%.2f秒后重试...", delay))
			if err := replaySleep(ctx, secondsDuration(delay)); err != nil {
				return nil
			}
		}
	}

	errorLog(ctx, fmt.Sprintf("模型配置在 %d 次尝试后仍然失败，放弃刷新", maxRetries))
	return nil
}

// getModelsConfig 对应 get_models_config：
// 返回缓存的 Vertex 模型配置；首次为空时尝试拉取，失败则回退空结构。
func (m *Manager) getModelsConfig(ctx context.Context) *modelsConfig {
	modelsCacheState.Lock()
	defer modelsCacheState.Unlock()
	if modelsCacheState.cache == nil {
		infoLog(ctx, "模型缓存为空，正在获取配置")
		modelsCacheState.cache = m.fetchAndParseModelsConfig(ctx)
		if modelsCacheState.cache == nil {
			warnLog(ctx, "模型配置获取或解析失败，使用默认空配置")
			modelsCacheState.cache = &modelsConfig{}
		}
	}
	return modelsCacheState.cache
}

// getVertexModels 对应 get_vertex_models。
func (m *Manager) getVertexModels(ctx context.Context) []string {
	config := m.getModelsConfig(ctx)
	if config == nil {
		return nil
	}
	return config.VertexModels
}

// getVertexExpressModels 对应 get_vertex_express_models。
func (m *Manager) getVertexExpressModels(ctx context.Context) []string {
	config := m.getModelsConfig(ctx)
	if config == nil {
		return nil
	}
	return config.VertexExpressModels
}

// refreshModelsConfigCache 对应 refresh_models_config_cache：
// 强制刷新模型配置缓存，失败时保留旧缓存并返回 false。
func (m *Manager) refreshModelsConfigCache(ctx context.Context) bool {
	infoLog(ctx, "正在刷新模型配置缓存")
	modelsCacheState.Lock()
	defer modelsCacheState.Unlock()
	newConfig := m.fetchAndParseModelsConfig(ctx)
	if newConfig != nil {
		modelsCacheState.cache = newConfig
		infoLog(ctx, "模型配置缓存刷新成功")
		return true
	}
	errorLog(ctx, "模型配置缓存刷新失败")
	return false
}

// resetModelsCache 清空缓存（测试用）。
func resetModelsCache() {
	modelsCacheState.Lock()
	defer modelsCacheState.Unlock()
	modelsCacheState.cache = nil
}
