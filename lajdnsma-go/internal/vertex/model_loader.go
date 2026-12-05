// 对应 app/vertex/model_loader.py：远程 vertexModels.json 的拉取 / 解析 / 缓存
// （full-jitter 退避重试）。

package vertex

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/stealth"
)

// modelsConfig 对应 Dict[str, List[str]] 形态的模型配置。
type modelsConfig struct {
	VertexModels        []string
	VertexExpressModels []string
}

type modelCatalog struct {
	sync.Mutex
	url        string
	models     *modelsConfig
	loading    *modelLoad
	failedURL  string
	retryAfter time.Time
}

type modelLoad struct {
	url         string
	done        chan struct{}
	result      *modelsConfig
	interrupted bool
}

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

func fetchModelsPage(ctx context.Context, address string) (*modelsConfig, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	resp, err := httpx.Do(ctx, req, 10*time.Second)
	if err != nil {
		return nil, err
	}
	raw, err := httpx.ReadAllLimit(resp, 1<<20)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateText(string(raw), 200))
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}
	if invalid := validateModelsPayload(data); invalid != "" {
		return nil, fmt.Errorf("%s", invalid)
	}
	payload := data.(map[string]any)
	models := &modelsConfig{
		VertexModels:        stringList(payload["vertex_models"]),
		VertexExpressModels: stringList(payload["vertex_express_models"]),
	}
	for i, name := range models.VertexExpressModels {
		models.VertexExpressModels[i] = expressPrefix + name
	}
	return models, nil
}

func fetchModelsConfig(ctx context.Context, address string) *modelsConfig {
	if address == "" {
		return &modelsConfig{}
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	host := modelsHost(address)
	infoLog(ctx, fmt.Sprintf("正在从 %s 获取模型配置", host))
	for attempt := 1; attempt <= 3 && ctx.Err() == nil; attempt++ {
		models, err := fetchModelsPage(ctx, address)
		if err == nil {
			return models
		}
		warnLog(ctx, fmt.Sprintf("获取 Vertex 模型配置失败 (%d/3): %v", attempt, err))
		if attempt == 3 || replaySleep(ctx, secondsDuration(stealth.FullJitterBackoff(attempt, 1, 4))) != nil {
			break
		}
	}
	return nil
}

// loadModelsConfig avoids holding the catalog lock while waiting for the
// upstream. Ordinary reads can still use the last valid catalog during refresh.
func (m *Manager) loadModelsConfig(ctx context.Context, refresh bool) *modelsConfig {
	catalog := &m.models
	for ctx.Err() == nil {
		address := m.Config().ModelsConfigURL
		catalog.Lock()
		if !refresh && catalog.url == address && catalog.models != nil {
			models := catalog.models
			catalog.Unlock()
			return models
		}
		if pending := catalog.loading; pending != nil && pending.url == address {
			catalog.Unlock()
			select {
			case <-pending.done:
				if pending.interrupted {
					continue
				}
				return pending.result
			case <-ctx.Done():
				return nil
			}
		}
		if !refresh && catalog.failedURL == address && time.Now().Before(catalog.retryAfter) {
			catalog.Unlock()
			return nil
		}
		load := &modelLoad{url: address, done: make(chan struct{})}
		catalog.loading = load
		catalog.Unlock()

		if !refresh {
			infoLog(ctx, "模型缓存为空，正在获取配置")
		}
		load.result = fetchModelsConfig(ctx, address)
		load.interrupted = load.result == nil && ctx.Err() != nil

		catalog.Lock()
		if catalog.loading == load {
			catalog.loading = nil
			switch {
			case load.result != nil:
				catalog.url, catalog.models = address, load.result
				catalog.retryAfter = time.Time{}
			case !load.interrupted:
				catalog.failedURL = address
				catalog.retryAfter = time.Now().Add(30 * time.Second)
			}
		}
		close(load.done)
		catalog.Unlock()
		return load.result
	}
	return nil
}

// RefreshModelsConfigCache refreshes the current source, preserving the last
// valid catalog if the refresh fails（model_loader.py:109-121 的三条日志）。
func (m *Manager) RefreshModelsConfigCache(ctx context.Context) bool {
	infoLog(ctx, "正在刷新模型配置缓存")
	if m.loadModelsConfig(ctx, true) != nil {
		infoLog(ctx, "模型配置缓存刷新成功")
		return true
	}
	errorLog(ctx, "模型配置缓存刷新失败")
	return false
}
