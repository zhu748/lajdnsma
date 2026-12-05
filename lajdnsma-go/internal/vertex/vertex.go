// 对应 app/vertex/vertex_ai_init.py 与 app/vertex/main.py 的装配层：
// Manager 持有配置视图、凭证管理器与客户端池，并提供三路入口的公开 API。

package vertex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
)

// Result 是一次 Vertex 调用的结果：非流式为 Body，流式为 Stream。
type Result struct {
	StatusCode  int
	ContentType string
	Body        []byte
	Stream      io.ReadCloser
}

// Manager 对应 Python 模块级状态（app_config + credential_manager + client_pool）的聚合。
type Manager struct {
	mu          sync.RWMutex
	cfg         Config
	credentials *CredentialManager
	clients     *clientPool
	models      modelCatalog
}

// NewManager 对应模块导入期的初始化（构造配置视图、凭证管理器与客户端池）。
func NewManager() *Manager {
	manager := &Manager{clients: newClientPool()}
	manager.cfg = DefaultConfig()
	manager.credentials = newCredentialManager(context.Background(), manager.cfg.CredentialsDir, manager.cfg.CredentialsPath)
	return manager
}

// Config 返回当前配置视图的快照。
func (m *Manager) Config() Config { return m.configView(config.Get()) }

func (m *Manager) configView(settings *config.Settings) Config {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	cfg.APIKey = settings.Password
	cfg.GoogleCredentialsJSON = settings.GoogleCredentialsJSON
	cfg.EnableVertex = settings.EnableVertex
	cfg.EnableVertexExpress = settings.EnableVertexExpress
	cfg.ExpressAPIKeys = parseExpressKeys(settings.VertexExpressAPIKey)
	cfg.FakeStreaming = settings.FakeStreaming
	cfg.FakeStreamingInterval = settings.FakeStreamingInterval
	cfg.PrefillFix = settings.PrefillFix
	cfg.PrefillFixPrompt = settings.PrefillFixPrompt
	cfg.PrefillFixStripEcho = settings.PrefillFixStripEcho
	cfg.PrefillFixModels = settings.PrefillFixModels
	cfg.PrefillFixExcludeModels = settings.PrefillFixExcludeModels
	return cfg
}

type requestConfigKey struct{}

func (m *Manager) requestConfig(ctx context.Context) Config {
	if cfg, ok := ctx.Value(requestConfigKey{}).(Config); ok {
		return cfg
	}
	return m.Config()
}

// CredentialManager 返回凭证管理器（对应 get_credential_manager 的模块级单例）。
func (m *Manager) CredentialManager() *CredentialManager {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.credentials
}

// setCredentialManager 替换凭证管理器（测试与自定义装配用）。
func (m *Manager) setCredentialManager(manager *CredentialManager) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.credentials = manager
}

// ReloadConfig 对应 config.reload_config：重新从主配置与环境变量读取。
func (m *Manager) ReloadConfig() error {
	m.mu.Lock()
	m.cfg = DefaultConfig()
	cfg := m.cfg
	m.mu.Unlock()
	cfg.logReloaded(context.Background())
	return nil
}

// Enabled 对应 main.py 的分流条件：
// settings.ENABLE_VERTEX 或（ENABLE_VERTEX_EXPRESS 且有 Express 密钥）。
func (m *Manager) Enabled() bool {
	cfg := m.Config()
	if cfg.EnableVertex {
		return true
	}
	return cfg.EnableVertexExpress && len(cfg.ExpressAPIKeys) > 0
}

// UpdateConfig 对应 config.update_config：热更新单项配置。
func (m *Manager) UpdateConfig(ctx context.Context, name string, value any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch name {
	case "VERTEX_API_KEY":
		if text, ok := value.(string); ok {
			config.Update(func(s *config.Settings) { s.Password = text })
		}
		infoLog(ctx, "API 密钥已更新")
	case "GOOGLE_CREDENTIALS_JSON":
		if text, ok := value.(string); ok {
			config.Update(func(s *config.Settings) { s.GoogleCredentialsJSON = text })
		}
		infoLog(ctx, "Google JSON 凭证已更新")
	case "VERTEX_PROJECT_ID":
		if text, ok := value.(string); ok {
			m.cfg.ProjectID = text
		}
		infoLog(ctx, fmt.Sprintf("项目编号已更新为：%v", value))
	case "VERTEX_LOCATION":
		if text, ok := value.(string); ok {
			m.cfg.Location = text
		}
		infoLog(ctx, fmt.Sprintf("服务区域已更新为：%v", value))
	case "VERTEX_MODELS_CONFIG_URL":
		if text, ok := value.(string); ok {
			m.cfg.ModelsConfigURL = text
		}
		infoLog(ctx, "模型配置地址已更新")
	case "VERTEX_EXPRESS_API_KEY":
		text, _ := value.(string)
		config.Update(func(s *config.Settings) { s.VertexExpressAPIKey = text })
		infoLog(ctx, fmt.Sprintf("Vertex Express 密钥已更新，当前共 %d 个", len(parseExpressKeys(text))))
	case "FAKE_STREAMING":
		flag, _ := value.(bool)
		config.Update(func(s *config.Settings) { s.FakeStreaming = flag })
		infoLog(ctx, fmt.Sprintf("伪流式开关已更新为：%s", pyBool(flag)))
	case "FAKE_STREAMING_INTERVAL":
		interval, _ := core.AsFloat(value)
		config.Update(func(s *config.Settings) { s.FakeStreamingInterval = interval })
		infoLog(ctx, fmt.Sprintf("伪流式保活间隔已更新为：%s 秒", pyFloat(interval)))
	default:
		warnLog(ctx, fmt.Sprintf("未知配置项：%s", name))
	}
	return nil
}

// ErrNoCredentials 表示初始化时没有任何可用凭证。
var ErrNoCredentials = errors.New("vertex: no credentials available")

// Init loads credentials and warms the model catalog in the background when usable.
func (m *Manager) Init(ctx context.Context) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			errorLog(ctx, fmt.Sprintf("Vertex 凭证初始化发生严重错误：%v", recovered))
			err = fmt.Errorf("vertex init failed: %v", recovered)
		}
	}()

	manager := m.CredentialManager()
	if manager == nil {
		infoLog(ctx, "正在创建凭证管理器")
		manager = newCredentialManager(ctx, m.Config().CredentialsDir, m.Config().CredentialsPath)
		m.setCredentialManager(manager)
	} else {
		infoLog(ctx, "使用传入的凭证管理器")
	}

	cfg := m.Config()
	if cfg.GoogleCredentialsJSON != "" {
		jsonList := parseMultipleJSONCredentials(ctx, cfg.GoogleCredentialsJSON)
		successCount := manager.loadCredentialsFromJSONList(ctx, jsonList)
		infoLog(ctx, fmt.Sprintf("从 GOOGLE_CREDENTIALS_JSON 新增 %d 个凭证", successCount))
	} else {
		infoLog(ctx, "GOOGLE_CREDENTIALS_JSON 未配置或为空")
	}

	hasServiceAccount := manager.refreshCredentialsList(ctx)
	hasExpressKey := len(cfg.ExpressAPIKeys) > 0
	if hasServiceAccount || hasExpressKey {
		go m.RefreshModelsConfigCache(ctx)
	}
	if !hasServiceAccount {
		if hasExpressKey {
			return nil
		}
		errorLog(ctx, "处理完全部来源后仍无可用凭证")
		return ErrNoCredentials
	}

	totalCreds := manager.GetTotalCredentials()
	infoLog(ctx, fmt.Sprintf("凭证管理器当前有 %d 个可用凭证", totalCreds))
	infoLog(ctx, "正在加载服务账号并预热客户端")

	credential, tempProjectID := manager.GetRandomCredentials(ctx)
	if credential != nil && tempProjectID != "" {
		client := m.acquireServiceAccountClient(cfg, tempProjectID, credential, vertexDefaultLocation)
		client.release()
		infoLog(ctx, fmt.Sprintf("项目 %s 的凭证已加载，客户端已初始化", tempProjectID))
		return nil
	}
	if totalCreds > 0 {
		warnLog(ctx, fmt.Sprintf("管理器报告有 %d 个凭证，但无法取出供验证的凭证，请检查配置", totalCreds))
		return nil
	}
	errorLog(ctx, "已尝试全部凭证来源，仍无可用凭证")
	return ErrNoCredentials
}

// newUpstreamHTTPClient 是池内客户端工厂（HTTP/2 复用由 httpx.NewClient 提供）。
func newUpstreamHTTPClient() *http.Client { return httpx.NewClient() }

// baseURLForLocation 返回指定 location 的 Vertex 端点。
func baseURLForLocation(location string) string {
	if location == "" || location == vertexDefaultLocation {
		return aiPlatformBaseURL
	}
	return fmt.Sprintf(regionalBaseURLTemplate, location)
}

// acquireServiceAccountClient returns a client reserved for the request.
func (m *Manager) acquireServiceAccountClient(cfg Config, projectID string, credential *Credential, location string) *vertexClient {
	if location == "" {
		location = vertexDefaultLocation
	}
	client := newServiceAccountClient(cfg, credential, "", projectID)
	if location != client.location {
		client.location = location
		client.baseURL = baseURLForLocation(location)
		client.key = poolKey{
			Kind:     "sa",
			Endpoint: client.baseURL,
			Identity: credential.identity(),
			Extra:    projectID + "|" + location,
		}
	}
	client.httpClient, client.release = m.clients.acquire(client.key, newUpstreamHTTPClient)
	return client
}

// refreshAuth 暴露 auth.refresh_auth（OpenAI Direct 路径需要原始令牌）。
func (m *Manager) refreshAuth(ctx context.Context, credential *Credential) (string, error) {
	return refreshAuth(ctx, credential)
}

// streamResult 把生产者协程包装成 SSE 流结果；release 在流关闭时执行一次。
func (m *Manager) streamResult(ctx context.Context, produce func(context.Context, io.Writer) error, release func()) *Result {
	stream := httpx.PipeStream(ctx, func(streamCtx context.Context, writer io.Writer) error {
		err := produce(streamCtx, writer)
		if err != nil && streamCtx.Err() == nil && !errors.Is(err, io.ErrClosedPipe) {
			errorLog(streamCtx, fmt.Sprintf("流式响应输出失败：%v", err))
		}
		return err
	}, release)
	return &Result{StatusCode: http.StatusOK, ContentType: "text/event-stream", Stream: stream}
}

// jsonResult 对应 JSONResponse(content=..., status_code=...)。
func jsonResult(statusCode int, payload any) *Result {
	body, err := core.MarshalJSON(payload)
	if err != nil {
		errorLog(context.Background(), fmt.Sprintf("序列化响应失败：%v", err))
		return &Result{
			StatusCode:  http.StatusInternalServerError,
			ContentType: "application/json",
			Body:        []byte(`{"error":{"message":"Internal server error","type":"server_error"}}`),
		}
	}
	return &Result{StatusCode: statusCode, ContentType: "application/json", Body: body}
}

// CloseCachedOpenAIClients 对应 close_cached_openai_clients。
func (m *Manager) CloseCachedOpenAIClients() {
	m.clients.reset("openai")
}

// ResetClientPool 对应 reset_client_pool：清空令牌缓存并退役全部客户端。
func (m *Manager) ResetClientPool(ctx context.Context) {
	clearTokenCache()
	m.clients.reset("")
	infoLog(ctx, "Vertex 客户端池已重置")
}

// Shutdown 关闭全部池内客户端（进程退出时调用）。
func (m *Manager) Shutdown() {
	m.clients.reset("")
}

// Close 对应 client_pool.shutdown() + close_async_client()：进程退出时释放全部连接。
func (m *Manager) Close() {
	m.clients.reset("")
}
