package config

import (
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// Settings 是全部运行配置的不可变快照。字段顺序与 Specs 表一致，
// 通过 config.Get() 读取、config.Update() 修改（复制后整体替换，避免数据竞争）。
type Settings struct {
	Password                string
	WebPassword             string
	GeminiAPIKeys           string
	InvalidAPIKeys          string
	GoogleCredentialsJSON   string
	VertexExpressAPIKey     string
	GithubToken             string
	StorageDir              string
	EnableStorage           bool
	BaseDir                 string
	CredentialsDir          string
	WhitelistModels         []string
	BlockedModels           []string
	WhitelistUserAgent      []string
	PublicMode              bool
	DashboardURL            string
	DebugCaptureDir         string
	DashboardSessionTTLDays int
	AllowedOrigins          []string
	AllowedOriginsStr       string
	TrustedProxies          []string

	KeyRotationStrategy         string
	FakeStreaming               bool
	FakeStreamingInterval       float64
	NonstreamKeepaliveEnabled   bool
	NonstreamKeepaliveInterval  float64
	ConcurrentRequests          int
	IncreaseConcurrentOnFailure int
	MaxConcurrentRequests       int
	CacheExpiryTime             int
	MaxCacheEntries             int
	CalculateCacheEntries       int
	PreciseCache                bool
	LogRetentionHours           float64
	DebugMode                   bool
	DebugMaxRecords             int
	DebugMaxTotalMB             int
	EnableVertex                bool
	EnableVertexExpress         bool
	Search                      SearchConfig
	RandomString                bool
	RandomStringLength          int
	PrefillFix                  bool
	PrefillFixPrompt            string
	PrefillFixStripEcho         bool
	PrefillFixModels            []string
	PrefillFixExcludeModels     []string
	EnableThinking              bool
	MaxThinking                 bool
	MaxThinkingModelLevels      map[string]any
	MaxEmptyResponses           int
	PvpMode                     bool
	PvpKey                      string
	PvpMaxRetries               int
	MaxRetryNum                 int
	MaxRequestsPerMinute        int
	MaxRequestsPerDayPerIP      int
	APIKeyDailyLimit            int
	ClaudeDefaultModel          string
	ClaudeModelAliases          map[string]any
	ClaudeModelAliasesOrder     []string
	ResponsesDefaultModel       string
	ResponsesModelAliases       map[string]any
	ResponsesModelAliasesOrder  []string
	ResponsesStatelessCompat    bool
	DisabledAPIKeys             string
}

type SearchConfig struct {
	SearchMode   bool   `json:"search_mode"`
	SearchPrompt string `json:"search_prompt"`
}

const DefaultPrefillPrompt = "Continue the immediately preceding assistant response. Output only its continuation; do not repeat, explain, or restart it."
const DefaultSearchPrompt = "（使用搜索工具联网搜索，需要在content中结合搜索内容）"

var current atomic.Pointer[Settings]
var updateMu sync.Mutex

// Get 返回当前配置快照（只读，不要修改其中的切片/映射）。
func Get() *Settings {
	if s := current.Load(); s != nil {
		return s
	}
	s := Load()
	if current.CompareAndSwap(nil, s) {
		return s
	}
	return current.Load()
}

// Set 替换当前快照（应由 Update 调用）。
func Set(s *Settings) {
	updateMu.Lock()
	defer updateMu.Unlock()
	current.Store(s)
}

// Update 复制当前快照、应用 fn、再整体替换，返回新快照。
func Update(fn func(s *Settings)) *Settings {
	updateMu.Lock()
	defer updateMu.Unlock()
	s := Get().Clone()
	fn(s)
	current.Store(s)
	return s
}

// Clone 深拷贝切片与映射，其余字段值拷贝。
func (s *Settings) Clone() *Settings {
	c := *s
	c.WhitelistModels = cloneStrings(s.WhitelistModels)
	c.BlockedModels = cloneStrings(s.BlockedModels)
	c.WhitelistUserAgent = cloneStrings(s.WhitelistUserAgent)
	c.AllowedOrigins = cloneStrings(s.AllowedOrigins)
	c.TrustedProxies = cloneStrings(s.TrustedProxies)
	c.PrefillFixModels = cloneStrings(s.PrefillFixModels)
	c.PrefillFixExcludeModels = cloneStrings(s.PrefillFixExcludeModels)
	c.MaxThinkingModelLevels = cloneMap(s.MaxThinkingModelLevels)
	c.ClaudeModelAliases = cloneMap(s.ClaudeModelAliases)
	c.ClaudeModelAliasesOrder = cloneStrings(s.ClaudeModelAliasesOrder)
	c.ResponsesModelAliases = cloneMap(s.ResponsesModelAliases)
	c.ResponsesModelAliasesOrder = cloneStrings(s.ResponsesModelAliasesOrder)
	return &c
}

func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string(nil), in...)
}

func cloneMap(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Load 从环境变量构造默认配置（对应 app/config/settings.py 的模块级赋值）。
func Load() *Settings {
	s := &Settings{}
	s.Password = envStr("PASSWORD", "", true, false)
	// 对应 settings.py:23 `WEB_PASSWORD = env_str("WEB_PASSWORD", PASSWORD)`：
	// 仅在 WEB_PASSWORD 未设置时回退 PASSWORD；显式设为空串则保持空串
	//（面板密码为空 → 无法登录，与 Python fail-closed 一致）。
	s.WebPassword = envStr("WEB_PASSWORD", s.Password, true, false)
	s.GeminiAPIKeys = envStr("GEMINI_API_KEYS", "", false, false)
	s.KeyRotationStrategy = strings.ToLower(envStr("KEY_ROTATION_STRATEGY", "fill", false, true))
	s.FakeStreaming = envBool("FAKE_STREAMING", false)
	s.StorageDir = envStr("STORAGE_DIR", "/data/settings/", false, false)
	s.EnableStorage = envBool("ENABLE_STORAGE", false)
	s.ConcurrentRequests = envInt("CONCURRENT_REQUESTS", 1, intPtr(1), nil)
	s.IncreaseConcurrentOnFailure = envInt("INCREASE_CONCURRENT_ON_FAILURE", 0, intPtr(0), nil)
	s.MaxConcurrentRequests = envInt("MAX_CONCURRENT_REQUESTS", 3, intPtr(1), nil)
	s.CacheExpiryTime = envInt("CACHE_EXPIRY_TIME", 21600, intPtr(0), nil)
	s.MaxCacheEntries = envInt("MAX_CACHE_ENTRIES", 500, intPtr(0), nil)
	s.CalculateCacheEntries = envInt("CALCULATE_CACHE_ENTRIES", 6, intPtr(0), nil)
	s.PreciseCache = envBool("PRECISE_CACHE", false)
	s.LogRetentionHours = envFloat("LOG_RETENTION_HOURS", 24.0, floatPtr(0), nil)
	s.DashboardSessionTTLDays = envInt("DASHBOARD_SESSION_TTL_DAYS", 30, intPtr(1), nil)
	s.DebugMode = envBool("DEBUG_MODE", false)
	s.DebugMaxRecords = envInt("DEBUG_MAX_RECORDS", 100, intPtr(1), nil)
	s.DebugMaxTotalMB = envInt("DEBUG_MAX_TOTAL_MB", 200, intPtr(10), nil)
	s.DebugCaptureDir = envStr("DEBUG_CAPTURE_DIR", "", false, true)
	s.EnableVertex = envBool("ENABLE_VERTEX", false)
	s.GoogleCredentialsJSON = envStr("GOOGLE_CREDENTIALS_JSON", "", false, false)
	s.EnableVertexExpress = envBool("ENABLE_VERTEX_EXPRESS", false)
	s.VertexExpressAPIKey = envStr("VERTEX_EXPRESS_API_KEY", "", false, false)
	s.Search = SearchConfig{
		SearchMode:   envBool("SEARCH_MODE", false),
		SearchPrompt: envStr("SEARCH_PROMPT", DefaultSearchPrompt, true, false),
	}
	s.RandomString = envBool("RANDOM_STRING", true)
	s.RandomStringLength = envInt("RANDOM_STRING_LENGTH", 5, intPtr(1), nil)
	s.PrefillFix = envBool("PREFILL_FIX", true)
	s.PrefillFixPrompt = envStr("PREFILL_FIX_PROMPT", DefaultPrefillPrompt, true, true)
	s.PrefillFixStripEcho = envBool("PREFILL_FIX_STRIP_ECHO", true)
	s.PrefillFixModels = envCSVList("PREFILL_FIX_MODELS")
	s.PrefillFixExcludeModels = envCSVList("PREFILL_FIX_EXCLUDE_MODELS")
	s.EnableThinking = envBool("ENABLE_THINKING", true)
	s.MaxThinking = envBool("MAX_THINKING", true)
	s.MaxThinkingModelLevels = envJSONDict("MAX_THINKING_MODEL_LEVELS", true)
	s.MaxEmptyResponses = envInt("MAX_EMPTY_RESPONSES", 5, intPtr(0), nil)
	s.PvpMode = envBool("PVP_MODE", false)
	rawPvpKey := envStr("PVP_KEY", "", false, true)
	if len(rawPvpKey) >= 20 && !strings.Contains(rawPvpKey, "#") {
		rawPvpKey = rawPvpKey[len(rawPvpKey)-6:]
	}
	s.PvpKey = rawPvpKey
	s.PvpMaxRetries = envInt("PVP_MAX_RETRIES", 50, intPtr(1), nil)
	s.MaxRetryNum = envInt("MAX_RETRY_NUM", 15, intPtr(1), nil)
	s.MaxRequestsPerMinute = envInt("MAX_REQUESTS_PER_MINUTE", 30, intPtr(1), nil)
	s.MaxRequestsPerDayPerIP = envInt("MAX_REQUESTS_PER_DAY_PER_IP", 600, intPtr(1), nil)
	s.APIKeyDailyLimit = envInt("API_KEY_DAILY_LIMIT", 100, intPtr(0), nil)
	s.BlockedModels = envCSVSet("BLOCKED_MODELS", false)
	s.WhitelistModels = envCSVSet("WHITELIST_MODELS", false)
	s.WhitelistUserAgent = envCSVSet("WHITELIST_USER_AGENT", true)
	s.PublicMode = envBool("PUBLIC_MODE", false)
	s.DashboardURL = envStr("DASHBOARD_URL", "", false, false)
	s.GithubToken = envStr("GITHUB_TOKEN", "", false, true)
	if s.GithubToken == "" {
		s.GithubToken = envStr("GITHUB_READ_TOKEN", "", false, true)
	}
	s.ClaudeDefaultModel = envStr("CLAUDE_DEFAULT_MODEL", "", false, true)
	s.ClaudeModelAliases, s.ClaudeModelAliasesOrder = envJSONDictOrdered("CLAUDE_MODEL_ALIASES", false)
	s.ResponsesDefaultModel = envStr("RESPONSES_DEFAULT_MODEL", "", false, true)
	s.ResponsesModelAliases, s.ResponsesModelAliasesOrder = envJSONDictOrdered("RESPONSES_MODEL_ALIASES", false)
	s.ResponsesStatelessCompat = envBool("RESPONSES_STATELESS_COMPAT", true)
	s.AllowedOriginsStr = envStr("ALLOWED_ORIGINS", "", false, false)
	for _, origin := range strings.Split(s.AllowedOriginsStr, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			s.AllowedOrigins = append(s.AllowedOrigins, origin)
		}
	}
	s.TrustedProxies = envCSVList("TRUSTED_PROXIES")
	s.InvalidAPIKeys = envStr("INVALID_API_KEYS", "", false, false)
	s.DisabledAPIKeys = envStr("DISABLED_API_KEYS", "", false, false)
	s.FakeStreamingInterval = envFloat("FAKE_STREAMING_INTERVAL", 1.0, floatPtr(0.05), nil)
	s.NonstreamKeepaliveEnabled = envBool("NONSTREAM_KEEPALIVE_ENABLED", false)
	s.NonstreamKeepaliveInterval = envFloat("NONSTREAM_KEEPALIVE_INTERVAL", 5.0, floatPtr(0.1), nil)
	s.BaseDir = os.Getenv("BASE_DIR")
	s.CredentialsDir = envStr("CREDENTIALS_DIR", "", false, false)
	return s
}

// WebPasswordMatches 对应 verify_web_password：空密码视为未设置（永不匹配）。
func (s *Settings) WebPasswordMatches(candidate string) bool {
	return candidate != "" && s.WebPassword != "" && candidate == s.WebPassword
}

// ToMap 导出全部设置为 JSON 兼容映射；redact 为 true 时隐藏密钥类字段。
func (s *Settings) ToMap(redact bool) map[string]any {
	out := make(map[string]any, len(Specs))
	for _, sp := range Specs {
		v := sp.Get(s)
		if redact {
			switch sp.Name {
			case "PASSWORD", "WEB_PASSWORD", "GEMINI_API_KEYS", "GOOGLE_CREDENTIALS_JSON", "VERTEX_EXPRESS_API_KEY", "GITHUB_TOKEN", "PVP_KEY", "DISABLED_API_KEYS", "INVALID_API_KEYS":
				if str, ok := v.(string); ok && str != "" {
					v = ""
				}
			}
		}
		out[sp.Name] = v
	}
	return out
}
