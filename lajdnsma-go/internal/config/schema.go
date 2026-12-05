package config

// 设置项声明式契约：与 app/config/schema.py 的 _SPECS 表逐行对应。
// Name 同时是环境变量名与 settings.json 中的键名；Field 是 Settings 结构体字段。

import (
	"encoding/json"
	"math"
	"reflect"
	"strconv"
	"strings"
)

type Kind string

const (
	KindBool   Kind = "bool"
	KindInt    Kind = "int"
	KindFloat  Kind = "float"
	KindStr    Kind = "str"
	KindList   Kind = "list"
	KindDict   Kind = "dict"
	KindSet    Kind = "set"
	KindObject Kind = "object"
)

type Spec struct {
	Name    string
	Field   string
	Kind    Kind
	Persist bool
	HasMin  bool
	HasMax  bool
	Min     float64
	Max     float64
}

func num(name string, min, max *float64) Spec {
	s := Spec{Name: name, Field: fieldName(name), Kind: KindFloat, Persist: true}
	if min != nil {
		s.HasMin, s.Min = true, *min
	}
	if max != nil {
		s.HasMax, s.Max = true, *max
	}
	return s
}

// fieldName 把 PASSWORD / KEY_ROTATION_STRATEGY 这类下划线命名转成 Go 导出字段名。
func fieldName(name string) string {
	parts := strings.Split(strings.ToLower(name), "_")
	for i, p := range parts {
		if p == "" {
			continue
		}
		parts[i] = strings.ToUpper(p[:1]) + p[1:]
	}
	return strings.Join(parts, "")
}

var Specs = []Spec{
	// ---- 敏感凭据与环境专属（永不持久化到 settings.json） ----
	{Name: "PASSWORD", Field: "Password", Kind: KindStr},
	{Name: "WEB_PASSWORD", Field: "WebPassword", Kind: KindStr},
	{Name: "GEMINI_API_KEYS", Field: "GeminiAPIKeys", Kind: KindStr},
	{Name: "INVALID_API_KEYS", Field: "InvalidAPIKeys", Kind: KindStr},
	{Name: "GOOGLE_CREDENTIALS_JSON", Field: "GoogleCredentialsJSON", Kind: KindStr},
	{Name: "VERTEX_EXPRESS_API_KEY", Field: "VertexExpressAPIKey", Kind: KindStr},
	{Name: "GITHUB_TOKEN", Field: "GithubToken", Kind: KindStr},
	{Name: "STORAGE_DIR", Field: "StorageDir", Kind: KindStr},
	{Name: "ENABLE_STORAGE", Field: "EnableStorage", Kind: KindBool},
	{Name: "BASE_DIR", Field: "BaseDir", Kind: KindObject},
	{Name: "CREDENTIALS_DIR", Field: "CredentialsDir", Kind: KindStr},
	{Name: "WHITELIST_MODELS", Field: "WhitelistModels", Kind: KindSet},
	{Name: "BLOCKED_MODELS", Field: "BlockedModels", Kind: KindSet},
	{Name: "WHITELIST_USER_AGENT", Field: "WhitelistUserAgent", Kind: KindSet},
	{Name: "PUBLIC_MODE", Field: "PublicMode", Kind: KindBool},
	{Name: "DASHBOARD_URL", Field: "DashboardURL", Kind: KindStr},
	{Name: "DEBUG_CAPTURE_DIR", Field: "DebugCaptureDir", Kind: KindStr},
	{Name: "DASHBOARD_SESSION_TTL_DAYS", Field: "DashboardSessionTTLDays", Kind: KindInt},
	{Name: "ALLOWED_ORIGINS", Field: "AllowedOrigins", Kind: KindList},
	{Name: "ALLOWED_ORIGINS_STR", Field: "AllowedOriginsStr", Kind: KindStr},
	// ---- 可持久化运行配置（显式白名单） ----
	{Name: "KEY_ROTATION_STRATEGY", Field: "KeyRotationStrategy", Kind: KindStr, Persist: true},
	{Name: "FAKE_STREAMING", Field: "FakeStreaming", Kind: KindBool, Persist: true},
	num("FAKE_STREAMING_INTERVAL", floatPtr(0.0001), nil),
	{Name: "NONSTREAM_KEEPALIVE_ENABLED", Field: "NonstreamKeepaliveEnabled", Kind: KindBool, Persist: true},
	num("NONSTREAM_KEEPALIVE_INTERVAL", floatPtr(0.0001), nil),
	{Name: "CONCURRENT_REQUESTS", Field: "ConcurrentRequests", Kind: KindInt, Persist: true, HasMin: true, Min: 1},
	{Name: "INCREASE_CONCURRENT_ON_FAILURE", Field: "IncreaseConcurrentOnFailure", Kind: KindInt, Persist: true, HasMin: true, Min: 0},
	{Name: "MAX_CONCURRENT_REQUESTS", Field: "MaxConcurrentRequests", Kind: KindInt, Persist: true, HasMin: true, Min: 1},
	{Name: "CACHE_EXPIRY_TIME", Field: "CacheExpiryTime", Kind: KindInt, Persist: true, HasMin: true, Min: 0},
	{Name: "MAX_CACHE_ENTRIES", Field: "MaxCacheEntries", Kind: KindInt, Persist: true, HasMin: true, Min: 0},
	{Name: "CALCULATE_CACHE_ENTRIES", Field: "CalculateCacheEntries", Kind: KindInt, Persist: true, HasMin: true, Min: 0},
	{Name: "PRECISE_CACHE", Field: "PreciseCache", Kind: KindBool, Persist: true},
	num("LOG_RETENTION_HOURS", floatPtr(0), nil),
	{Name: "DEBUG_MODE", Field: "DebugMode", Kind: KindBool, Persist: true},
	{Name: "DEBUG_MAX_RECORDS", Field: "DebugMaxRecords", Kind: KindInt, Persist: true, HasMin: true, Min: 1, HasMax: true, Max: 10000},
	{Name: "DEBUG_MAX_TOTAL_MB", Field: "DebugMaxTotalMB", Kind: KindInt, Persist: true, HasMin: true, Min: 10, HasMax: true, Max: 10240},
	{Name: "ENABLE_VERTEX", Field: "EnableVertex", Kind: KindBool, Persist: true},
	{Name: "ENABLE_VERTEX_EXPRESS", Field: "EnableVertexExpress", Kind: KindBool, Persist: true},
	{Name: "search", Field: "Search", Kind: KindDict, Persist: true},
	{Name: "RANDOM_STRING", Field: "RandomString", Kind: KindBool, Persist: true},
	{Name: "RANDOM_STRING_LENGTH", Field: "RandomStringLength", Kind: KindInt, Persist: true, HasMin: true, Min: 1},
	{Name: "PREFILL_FIX", Field: "PrefillFix", Kind: KindBool, Persist: true},
	{Name: "PREFILL_FIX_PROMPT", Field: "PrefillFixPrompt", Kind: KindStr, Persist: true},
	{Name: "PREFILL_FIX_STRIP_ECHO", Field: "PrefillFixStripEcho", Kind: KindBool, Persist: true},
	{Name: "PREFILL_FIX_MODELS", Field: "PrefillFixModels", Kind: KindList, Persist: true},
	{Name: "PREFILL_FIX_EXCLUDE_MODELS", Field: "PrefillFixExcludeModels", Kind: KindList, Persist: true},
	{Name: "ENABLE_THINKING", Field: "EnableThinking", Kind: KindBool, Persist: true},
	{Name: "MAX_THINKING", Field: "MaxThinking", Kind: KindBool, Persist: true},
	{Name: "MAX_THINKING_MODEL_LEVELS", Field: "MaxThinkingModelLevels", Kind: KindDict, Persist: true},
	{Name: "MAX_EMPTY_RESPONSES", Field: "MaxEmptyResponses", Kind: KindInt, Persist: true, HasMin: true, Min: 0},
	{Name: "PVP_MODE", Field: "PvpMode", Kind: KindBool, Persist: true},
	{Name: "PVP_KEY", Field: "PvpKey", Kind: KindStr, Persist: true},
	{Name: "PVP_MAX_RETRIES", Field: "PvpMaxRetries", Kind: KindInt, Persist: true, HasMin: true, Min: 1},
	{Name: "MAX_RETRY_NUM", Field: "MaxRetryNum", Kind: KindInt, Persist: true, HasMin: true, Min: 1},
	{Name: "MAX_REQUESTS_PER_MINUTE", Field: "MaxRequestsPerMinute", Kind: KindInt, Persist: true, HasMin: true, Min: 1},
	{Name: "MAX_REQUESTS_PER_DAY_PER_IP", Field: "MaxRequestsPerDayPerIP", Kind: KindInt, Persist: true, HasMin: true, Min: 1},
	{Name: "API_KEY_DAILY_LIMIT", Field: "APIKeyDailyLimit", Kind: KindInt, Persist: true, HasMin: true, Min: 0},
	{Name: "CLAUDE_DEFAULT_MODEL", Field: "ClaudeDefaultModel", Kind: KindStr, Persist: true},
	{Name: "CLAUDE_MODEL_ALIASES", Field: "ClaudeModelAliases", Kind: KindDict, Persist: true},
	{Name: "RESPONSES_DEFAULT_MODEL", Field: "ResponsesDefaultModel", Kind: KindStr, Persist: true},
	{Name: "RESPONSES_MODEL_ALIASES", Field: "ResponsesModelAliases", Kind: KindDict, Persist: true},
	{Name: "RESPONSES_STATELESS_COMPAT", Field: "ResponsesStatelessCompat", Kind: KindBool, Persist: true},
	{Name: "DISABLED_API_KEYS", Field: "DisabledAPIKeys", Kind: KindStr, Persist: true},
}

var SpecByName = func() map[string]Spec {
	m := make(map[string]Spec, len(Specs))
	for _, s := range Specs {
		m[s.Name] = s
	}
	return m
}()

// Persistable 返回可持久化设置名（有序）。
func Persistable() []string {
	var out []string
	for _, s := range Specs {
		if s.Persist {
			out = append(out, s.Name)
		}
	}
	return out
}

func (s Spec) value(st *Settings) reflect.Value {
	return reflect.ValueOf(st).Elem().FieldByName(s.Field)
}

// Get 以 JSON 兼容的形式返回设置值（list/set → []string，dict → map[string]any）。
func (s Spec) Get(st *Settings) any {
	v := s.value(st)
	if !v.IsValid() {
		return nil
	}
	switch v.Kind() {
	case reflect.Slice:
		if v.IsNil() {
			return []string{}
		}
	case reflect.Map:
		if v.IsNil() {
			return map[string]any{}
		}
	}
	return v.Interface()
}

// Normalize 按 Kind 规范化来自 JSON / 面板的值；ok=false 表示类型或范围无效。
func (s Spec) Normalize(value any) (any, bool) {
	switch s.Kind {
	case KindBool:
		b, ok := toBool(value)
		return b, ok
	case KindInt:
		n, ok := toInt(value)
		if !ok {
			return nil, false
		}
		if s.HasMin && float64(n) < s.Min || s.HasMax && float64(n) > s.Max {
			return nil, false
		}
		return n, true
	case KindFloat:
		f, ok := toFloat(value)
		if !ok || math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, false
		}
		if s.HasMin && f < s.Min || s.HasMax && f > s.Max {
			return nil, false
		}
		return f, true
	case KindStr:
		str, ok := value.(string)
		return str, ok
	case KindList, KindSet:
		items, ok := toStrList(value)
		return items, ok
	case KindDict:
		if m, ok := value.(map[string]any); ok {
			return m, true
		}
		return nil, false
	}
	return nil, false
}

// ValidateLoaded 对应 SettingSpec.validate_loaded：只接受 JSON 原生类型（不做字符串宽松转换）。
func (s Spec) ValidateLoaded(value any) (any, bool) {
	switch s.Kind {
	case KindBool:
		b, ok := value.(bool)
		return b, ok
	case KindInt:
		switch v := value.(type) {
		case float64:
			if v != math.Trunc(v) || math.Abs(v) > 1<<53 {
				return nil, false
			}
			n := int64(v)
			if s.HasMin && float64(n) < s.Min || s.HasMax && float64(n) > s.Max {
				return nil, false
			}
			return int(n), true
		case json.Number:
			n, err := strconv.ParseInt(string(v), 10, 64)
			if err != nil {
				return nil, false
			}
			if s.HasMin && float64(n) < s.Min || s.HasMax && float64(n) > s.Max {
				return nil, false
			}
			return int(n), true
		}
		return nil, false
	case KindFloat:
		var f float64
		switch v := value.(type) {
		case float64:
			f = v
		case json.Number:
			var err error
			if f, err = v.Float64(); err != nil {
				return nil, false
			}
		default:
			return nil, false
		}
		if math.IsInf(f, 0) || math.IsNaN(f) {
			return nil, false
		}
		if s.HasMin && f < s.Min || s.HasMax && f > s.Max {
			return nil, false
		}
		return f, true
	case KindStr:
		str, ok := value.(string)
		return str, ok
	case KindList, KindSet:
		arr, ok := value.([]any)
		if !ok {
			return nil, false
		}
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			str, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, str)
		}
		return out, true
	case KindDict:
		m, ok := value.(map[string]any)
		return m, ok
	}
	return nil, false
}

// Set 写入已规范化（Normalize 或 ValidateLoaded）的值。
func (s Spec) Set(st *Settings, value any) bool {
	v := s.value(st)
	if !v.IsValid() || !v.CanSet() {
		return false
	}
	switch s.Kind {
	case KindBool, KindStr, KindInt, KindFloat:
		if value == nil {
			return false
		}
		rv := reflect.ValueOf(value)
		if !rv.Type().AssignableTo(v.Type()) {
			if rv.Type().ConvertibleTo(v.Type()) && rv.Kind() != reflect.String {
				rv = rv.Convert(v.Type())
			} else {
				return false
			}
		}
		v.Set(rv)
	case KindList, KindSet:
		items, ok := value.([]string)
		if !ok {
			return false
		}
		v.Set(reflect.ValueOf(append([]string(nil), items...)))
	case KindDict:
		if s.Field == "Search" {
			m, ok := value.(SearchConfig)
			if !ok {
				return false
			}
			v.Set(reflect.ValueOf(m))
			return true
		}
		m, ok := value.(map[string]any)
		if !ok {
			return false
		}
		cp := make(map[string]any, len(m))
		for k, val := range m {
			cp[k] = val
		}
		v.Set(reflect.ValueOf(cp))
	}
	return true
}

func toBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	}
	return false, false
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			return int(x), true
		}
		return 0, false
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n), true
		}
		if f, err := x.Float64(); err == nil && f == math.Trunc(f) {
			return int(f), true
		}
		return 0, false
	case string:
		if n, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil && n == math.Trunc(n) {
			return int(n), true
		}
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	}
	return 0, false
}

func toStrList(v any) ([]string, bool) {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...), true
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	}
	return nil, false
}

// ValidatePersisted 对应 validate_persisted_value：未知名称允许（调用方忽略），不可持久化的项拒绝。
func ValidatePersisted(name string) bool {
	sp, ok := SpecByName[name]
	return !ok || sp.Persist
}

// FieldName 返回设置名对应的 Go 字段名（供测试与调试）。
func FieldName(name string) string { return fieldName(name) }
