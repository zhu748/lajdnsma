// 对应 app/vertex/config.py：Vertex 配置视图，镜像主配置 settings 并提供
// 热更新与 Express key 解析。

package vertex

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"lajdnsma-go/internal/config"
)

const (
	// DefaultModelsConfigURL 对应 config.py 的 default_models_config_url。
	DefaultModelsConfigURL = "https://raw.githubusercontent.com/gzzhongqi/vertex2openai/refs/heads/main/vertexModels.json"
	// defaultLocation 对应 LOCATION 的环境变量默认值。
	defaultLocation = "us-central1"
	// defaultFakeStreamingInterval 对应 FAKE_STREAMING_INTERVAL 的默认值。
	defaultFakeStreamingInterval = 1.0
)

// Config 是 app.vertex.config 模块级变量的 Go 视图。
//
// 与 Python 的模块全局一一对应：
//
//	CREDENTIALS_DIR            → CredentialsDir
//	GOOGLE_CREDENTIALS_JSON    → GoogleCredentialsJSON
//	API_KEY                    → APIKey
//	PROJECT_ID                 → ProjectID
//	LOCATION                   → Location
//	MODELS_CONFIG_URL          → ModelsConfigURL
//	VERTEX_EXPRESS_API_KEY_VAL → ExpressAPIKeys
//	FAKE_STREAMING_ENABLED     → FakeStreaming
//	FAKE_STREAMING_INTERVAL_SECONDS → FakeStreamingInterval
//
// 额外字段（Python 不存在，均为可选扩展，默认值保持 Python 行为）：
//   - CredentialsPath：显式指定单个服务账号 JSON 文件；非空时只用该文件，
//     不再扫描 CredentialsDir。
//   - Obfuscation：Express 请求是否附带 SDK 兼容混淆请求头，默认 true。
type Config struct {
	ProjectID             string
	Location              string
	CredentialsDir        string
	CredentialsPath       string
	GoogleCredentialsJSON string
	APIKey                string
	ExpressAPIKeys        []string
	ModelsConfigURL       string
	FakeStreaming         bool
	FakeStreamingInterval float64
	Obfuscation           bool
	EnableVertex          bool
	EnableVertexExpress   bool
	StorageDir            string
	// 以下字段对应 settings.PREFILL_FIX*：新世代模型拒绝以 model turn 结尾的请求，
	// api_helpers 的兼容补丁按这些开关决定是否追加 user turn。
	PrefillFix              bool
	PrefillFixPrompt        string
	PrefillFixStripEcho     bool
	PrefillFixModels        []string
	PrefillFixExcludeModels []string
}

// DefaultConfig 从主配置与环境变量构造 Config（对应 config.py 的模块导入期赋值）。
func DefaultConfig() Config {
	settings := config.Get()
	credentialsDir := settings.CredentialsDir
	if credentialsDir == "" {
		credentialsDir = filepath.Join(settings.StorageDir, "credentials")
	}
	projectID := os.Getenv("VERTEX_PROJECT_ID")
	location, ok := os.LookupEnv("VERTEX_LOCATION")
	if !ok {
		location = defaultLocation
	}
	modelsConfigURL, ok := os.LookupEnv("VERTEX_MODELS_CONFIG_URL")
	if !ok {
		modelsConfigURL = DefaultModelsConfigURL
	}
	interval := settings.FakeStreamingInterval
	if interval == 0 {
		interval = defaultFakeStreamingInterval
	}
	return Config{
		ProjectID:               projectID,
		Location:                location,
		CredentialsDir:          credentialsDir,
		GoogleCredentialsJSON:   settings.GoogleCredentialsJSON,
		APIKey:                  settings.Password,
		ExpressAPIKeys:          parseExpressKeys(settings.VertexExpressAPIKey),
		ModelsConfigURL:         modelsConfigURL,
		FakeStreaming:           settings.FakeStreaming,
		FakeStreamingInterval:   interval,
		Obfuscation:             true,
		EnableVertex:            settings.EnableVertex,
		EnableVertexExpress:     settings.EnableVertexExpress,
		StorageDir:              settings.StorageDir,
		PrefillFix:              settings.PrefillFix,
		PrefillFixPrompt:        settings.PrefillFixPrompt,
		PrefillFixStripEcho:     settings.PrefillFixStripEcho,
		PrefillFixModels:        append([]string(nil), settings.PrefillFixModels...),
		PrefillFixExcludeModels: append([]string(nil), settings.PrefillFixExcludeModels...),
	}
}

// parseExpressKeys 对应 _parse_express_keys：按逗号切分并丢弃空项。
func parseExpressKeys(raw string) []string {
	if raw == "" {
		return nil
	}
	keys := make([]string, 0, 4)
	for _, key := range strings.Split(raw, ",") {
		if trimmed := strings.TrimSpace(key); trimmed != "" {
			keys = append(keys, trimmed)
		}
	}
	return keys
}

// modelsHost 对应 urlparse(MODELS_CONFIG_URL).netloc or "unknown"。
func modelsHost(raw string) string {
	if raw == "" {
		return "unknown"
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return "unknown"
	}
	return parsed.Host
}

// logInitialized 对应 config.py 导入期的那条 debug 日志。
func (c Config) logInitialized(ctx context.Context) {
	debugLog(ctx, fmt.Sprintf(
		"Vertex 配置已初始化：凭证目录=%s，模型源=%s，Express 密钥=%d，伪流式=%s",
		c.CredentialsDir, modelsHost(c.ModelsConfigURL), len(c.ExpressAPIKeys), pyBool(c.FakeStreaming),
	))
}

// logReloaded 对应 reload_config() 末尾的 debug 日志。
func (c Config) logReloaded(ctx context.Context) {
	debugLog(ctx, fmt.Sprintf(
		"Vertex 配置已重载：Express 密钥=%d，伪流式=%s（间隔 %ss）",
		len(c.ExpressAPIKeys), pyBool(c.FakeStreaming), pyFloat(c.FakeStreamingInterval),
	))
}

// resolveExpressAPIKeys 对应 resolve_express_api_keys：settings 优先，其次模块镜像。
func (c Config) resolveExpressAPIKeys() []string {
	keys := parseExpressKeys(config.Get().VertexExpressAPIKey)
	if len(keys) > 0 {
		return keys
	}
	return append([]string(nil), c.ExpressAPIKeys...)
}
