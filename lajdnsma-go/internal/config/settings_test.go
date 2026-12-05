package config

import (
	"os"
	"reflect"
	"testing"
)

// loadEnvKeys 是 Load() 读取的全部环境变量，默认值测试需要先清空它们。
var loadEnvKeys = []string{
	"PASSWORD", "WEB_PASSWORD", "GEMINI_API_KEYS", "KEY_ROTATION_STRATEGY",
	"FAKE_STREAMING", "STORAGE_DIR", "ENABLE_STORAGE", "CONCURRENT_REQUESTS",
	"INCREASE_CONCURRENT_ON_FAILURE", "MAX_CONCURRENT_REQUESTS", "CACHE_EXPIRY_TIME",
	"MAX_CACHE_ENTRIES", "CALCULATE_CACHE_ENTRIES", "PRECISE_CACHE", "LOG_RETENTION_HOURS",
	"DASHBOARD_SESSION_TTL_DAYS", "DEBUG_MODE", "DEBUG_MAX_RECORDS", "DEBUG_MAX_TOTAL_MB",
	"DEBUG_CAPTURE_DIR", "ENABLE_VERTEX", "GOOGLE_CREDENTIALS_JSON", "ENABLE_VERTEX_EXPRESS",
	"VERTEX_EXPRESS_API_KEY", "SEARCH_MODE", "SEARCH_PROMPT", "RANDOM_STRING",
	"RANDOM_STRING_LENGTH", "PREFILL_FIX", "PREFILL_FIX_PROMPT", "PREFILL_FIX_STRIP_ECHO",
	"PREFILL_FIX_MODELS", "PREFILL_FIX_EXCLUDE_MODELS", "ENABLE_THINKING", "MAX_THINKING",
	"MAX_THINKING_MODEL_LEVELS", "MAX_EMPTY_RESPONSES", "PVP_MODE", "PVP_KEY",
	"PVP_MAX_RETRIES", "MAX_RETRY_NUM", "MAX_REQUESTS_PER_MINUTE", "MAX_REQUESTS_PER_DAY_PER_IP",
	"API_KEY_DAILY_LIMIT", "BLOCKED_MODELS", "WHITELIST_MODELS", "WHITELIST_USER_AGENT",
	"PUBLIC_MODE", "DASHBOARD_URL", "GITHUB_TOKEN", "GITHUB_READ_TOKEN",
	"CLAUDE_DEFAULT_MODEL", "CLAUDE_MODEL_ALIASES", "RESPONSES_DEFAULT_MODEL",
	"RESPONSES_MODEL_ALIASES", "RESPONSES_STATELESS_COMPAT", "ALLOWED_ORIGINS",
	"INVALID_API_KEYS", "DISABLED_API_KEYS", "FAKE_STREAMING_INTERVAL",
	"NONSTREAM_KEEPALIVE_ENABLED", "NONSTREAM_KEEPALIVE_INTERVAL", "BASE_DIR", "CREDENTIALS_DIR",
}

func clearLoadEnv(t *testing.T) {
	t.Helper()
	for _, key := range loadEnvKeys {
		unsetEnv(t, key)
	}
}

func TestLoadDefaults(t *testing.T) {
	clearLoadEnv(t)
	s := Load()

	checks := []struct {
		name string
		got  any
		want any
	}{
		{"Password", s.Password, ""},
		{"WebPassword", s.WebPassword, ""},
		{"KeyRotationStrategy", s.KeyRotationStrategy, "fill"},
		{"FakeStreaming", s.FakeStreaming, false},
		{"StorageDir", s.StorageDir, "/data/settings/"},
		{"EnableStorage", s.EnableStorage, false},
		{"ConcurrentRequests", s.ConcurrentRequests, 1},
		{"IncreaseConcurrentOnFailure", s.IncreaseConcurrentOnFailure, 0},
		{"MaxConcurrentRequests", s.MaxConcurrentRequests, 3},
		{"CacheExpiryTime", s.CacheExpiryTime, 21600},
		{"MaxCacheEntries", s.MaxCacheEntries, 500},
		{"CalculateCacheEntries", s.CalculateCacheEntries, 6},
		{"PreciseCache", s.PreciseCache, false},
		{"LogRetentionHours", s.LogRetentionHours, 24.0},
		{"DashboardSessionTTLDays", s.DashboardSessionTTLDays, 30},
		{"DebugMode", s.DebugMode, false},
		{"DebugMaxRecords", s.DebugMaxRecords, 100},
		{"DebugMaxTotalMB", s.DebugMaxTotalMB, 200},
		{"DebugCaptureDir", s.DebugCaptureDir, ""},
		{"EnableVertex", s.EnableVertex, false},
		{"EnableVertexExpress", s.EnableVertexExpress, false},
		{"Search.SearchMode", s.Search.SearchMode, false},
		{"Search.SearchPrompt", s.Search.SearchPrompt, DefaultSearchPrompt},
		{"RandomString", s.RandomString, true},
		{"RandomStringLength", s.RandomStringLength, 5},
		{"PrefillFix", s.PrefillFix, true},
		{"PrefillFixPrompt", s.PrefillFixPrompt, DefaultPrefillPrompt},
		{"PrefillFixStripEcho", s.PrefillFixStripEcho, true},
		{"EnableThinking", s.EnableThinking, true},
		{"MaxThinking", s.MaxThinking, true},
		{"MaxEmptyResponses", s.MaxEmptyResponses, 5},
		{"PvpMode", s.PvpMode, false},
		{"PvpKey", s.PvpKey, ""},
		{"PvpMaxRetries", s.PvpMaxRetries, 50},
		{"MaxRetryNum", s.MaxRetryNum, 15},
		{"MaxRequestsPerMinute", s.MaxRequestsPerMinute, 30},
		{"MaxRequestsPerDayPerIP", s.MaxRequestsPerDayPerIP, 600},
		{"APIKeyDailyLimit", s.APIKeyDailyLimit, 100},
		{"PublicMode", s.PublicMode, false},
		{"DashboardURL", s.DashboardURL, ""},
		{"GithubToken", s.GithubToken, ""},
		{"ClaudeDefaultModel", s.ClaudeDefaultModel, ""},
		{"ResponsesDefaultModel", s.ResponsesDefaultModel, ""},
		{"ResponsesStatelessCompat", s.ResponsesStatelessCompat, true},
		{"AllowedOriginsStr", s.AllowedOriginsStr, ""},
		{"InvalidAPIKeys", s.InvalidAPIKeys, ""},
		{"DisabledAPIKeys", s.DisabledAPIKeys, ""},
		{"FakeStreamingInterval", s.FakeStreamingInterval, 1.0},
		{"NonstreamKeepaliveEnabled", s.NonstreamKeepaliveEnabled, false},
		{"NonstreamKeepaliveInterval", s.NonstreamKeepaliveInterval, 5.0},
		{"BaseDir", s.BaseDir, ""},
		{"CredentialsDir", s.CredentialsDir, ""},
		{"PrefillFixModels", s.PrefillFixModels, []string{}},
		{"PrefillFixExcludeModels", s.PrefillFixExcludeModels, []string{}},
		{"BlockedModels", s.BlockedModels, []string{}},
		{"WhitelistModels", s.WhitelistModels, []string{}},
		{"WhitelistUserAgent", s.WhitelistUserAgent, []string{}},
		{"AllowedOrigins", s.AllowedOrigins, []string(nil)},
		{"MaxThinkingModelLevels", s.MaxThinkingModelLevels, map[string]any{}},
		{"ClaudeModelAliases", s.ClaudeModelAliases, map[string]any{}},
		{"ResponsesModelAliases", s.ResponsesModelAliases, map[string]any{}},
	}
	for _, check := range checks {
		if !reflect.DeepEqual(check.got, check.want) {
			t.Errorf("%s = %#v, want %#v", check.name, check.got, check.want)
		}
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	clearLoadEnv(t)
	t.Setenv("PASSWORD", `"quoted pw"`)
	t.Setenv("KEY_ROTATION_STRATEGY", "  Polling  ")
	t.Setenv("STORAGE_DIR", "/tmp/storage/")
	t.Setenv("ENABLE_STORAGE", "yes")
	t.Setenv("CONCURRENT_REQUESTS", "0")
	t.Setenv("MAX_CONCURRENT_REQUESTS", "2")
	t.Setenv("CACHE_EXPIRY_TIME", "-3")
	t.Setenv("DEBUG_MAX_TOTAL_MB", "5")
	t.Setenv("DASHBOARD_SESSION_TTL_DAYS", "0")
	t.Setenv("LOG_RETENTION_HOURS", "-2")
	t.Setenv("FAKE_STREAMING_INTERVAL", "0.001")
	t.Setenv("NONSTREAM_KEEPALIVE_INTERVAL", "0.01")
	t.Setenv("SEARCH_MODE", "true")
	t.Setenv("SEARCH_PROMPT", `"custom prompt"`)
	t.Setenv("RANDOM_STRING", "no")
	t.Setenv("RANDOM_STRING_LENGTH", "0")
	t.Setenv("PREFILL_FIX_PROMPT", "  padded prompt  ")
	t.Setenv("PREFILL_FIX_MODELS", "a, b ,, c")
	t.Setenv("MAX_THINKING_MODEL_LEVELS", `{" gemini-2.5-pro ": "2", "": "x"}`)
	t.Setenv("PVP_KEY", "abcdefghijklmnopqrstuvwx")
	t.Setenv("BLOCKED_MODELS", "X,y")
	t.Setenv("WHITELIST_MODELS", "M1,m2")
	t.Setenv("WHITELIST_USER_AGENT", "UA1, UA2")
	t.Setenv("GITHUB_READ_TOKEN", "  read-token  ")
	t.Setenv("CLAUDE_DEFAULT_MODEL", "  claude-x  ")
	t.Setenv("CLAUDE_MODEL_ALIASES", `{"opus": "claude-3-opus"}`)
	t.Setenv("RESPONSES_STATELESS_COMPAT", "false")
	t.Setenv("ALLOWED_ORIGINS", " https://a.com , , https://b.com ")
	t.Setenv("DASHBOARD_URL", "  https://dash  ")
	t.Setenv("DISABLED_API_KEYS", "k1, k2")
	t.Setenv("BASE_DIR", "/base")
	t.Setenv("CREDENTIALS_DIR", "/cred")

	s := Load()
	checks := []struct {
		name string
		got  any
		want any
	}{
		{"Password", s.Password, "quoted pw"},
		{"WebPassword falls back to Password", s.WebPassword, "quoted pw"},
		{"KeyRotationStrategy", s.KeyRotationStrategy, "polling"},
		{"StorageDir", s.StorageDir, "/tmp/storage/"},
		{"EnableStorage", s.EnableStorage, true},
		{"ConcurrentRequests clamped to 1", s.ConcurrentRequests, 1},
		{"MaxConcurrentRequests", s.MaxConcurrentRequests, 2},
		{"CacheExpiryTime clamped to 0", s.CacheExpiryTime, 0},
		{"DebugMaxTotalMB clamped to 10", s.DebugMaxTotalMB, 10},
		{"DashboardSessionTTLDays clamped to 1", s.DashboardSessionTTLDays, 1},
		{"LogRetentionHours clamped to 0", s.LogRetentionHours, 0.0},
		{"FakeStreamingInterval clamped to 0.05", s.FakeStreamingInterval, 0.05},
		{"NonstreamKeepaliveInterval clamped to 0.1", s.NonstreamKeepaliveInterval, 0.1},
		{"Search.SearchMode", s.Search.SearchMode, true},
		{"Search.SearchPrompt", s.Search.SearchPrompt, "custom prompt"},
		{"RandomString", s.RandomString, false},
		{"RandomStringLength clamped to 1", s.RandomStringLength, 1},
		{"PrefillFixPrompt trimmed", s.PrefillFixPrompt, "padded prompt"},
		{"PrefillFixModels", s.PrefillFixModels, []string{"a", "b", "c"}},
		{"MaxThinkingModelLevels", s.MaxThinkingModelLevels, map[string]any{"gemini-2.5-pro": "2"}},
		{"PvpKey keeps last 6 chars", s.PvpKey, "stuvwx"},
		{"BlockedModels keeps case", s.BlockedModels, []string{"X", "y"}},
		{"WhitelistModels keeps case", s.WhitelistModels, []string{"M1", "m2"}},
		{"WhitelistUserAgent lowercases", s.WhitelistUserAgent, []string{"ua1", "ua2"}},
		{"GithubToken from GITHUB_READ_TOKEN", s.GithubToken, "read-token"},
		{"ClaudeDefaultModel trimmed", s.ClaudeDefaultModel, "claude-x"},
		{"ClaudeModelAliases", s.ClaudeModelAliases, map[string]any{"opus": "claude-3-opus"}},
		{"ResponsesStatelessCompat", s.ResponsesStatelessCompat, false},
		{"AllowedOrigins", s.AllowedOrigins, []string{"https://a.com", "https://b.com"}},
		{"AllowedOriginsStr raw", s.AllowedOriginsStr, " https://a.com , , https://b.com "},
		{"DashboardURL raw", s.DashboardURL, "  https://dash  "},
		{"DisabledAPIKeys raw", s.DisabledAPIKeys, "k1, k2"},
		{"BaseDir", s.BaseDir, "/base"},
		{"CredentialsDir", s.CredentialsDir, "/cred"},
	}
	for _, check := range checks {
		if !reflect.DeepEqual(check.got, check.want) {
			t.Errorf("%s = %#v, want %#v", check.name, check.got, check.want)
		}
	}
}

func TestLoadPvpKeyRules(t *testing.T) {
	tests := []struct {
		name string
		env  string
		want string
	}{
		{name: "short key unchanged", env: "short", want: "short"},
		{name: "exactly 19 chars unchanged", env: "abcdefghijklmnopqrs", want: "abcdefghijklmnopqrs"},
		{name: "20 chars truncated to last 6", env: "abcdefghijklmnopqrst", want: "opqrst"},
		{name: "already hashed key unchanged", env: "key#abcdefghijklmnopqrstuv", want: "key#abcdefghijklmnopqrstuv"},
		{name: "padded then truncated", env: "  abcdefghijklmnopqrstuvwx  ", want: "stuvwx"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearLoadEnv(t)
			t.Setenv("PVP_KEY", tt.env)
			if got := Load().PvpKey; got != tt.want {
				t.Fatalf("PvpKey = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLoadGithubTokenPrecedence(t *testing.T) {
	clearLoadEnv(t)
	t.Setenv("GITHUB_READ_TOKEN", "read-only")
	if got := Load().GithubToken; got != "read-only" {
		t.Fatalf("GithubToken = %q", got)
	}
	t.Setenv("GITHUB_TOKEN", "primary")
	if got := Load().GithubToken; got != "primary" {
		t.Fatalf("GITHUB_TOKEN 未覆盖 GITHUB_READ_TOKEN: %q", got)
	}
}

func TestWebPasswordMatches(t *testing.T) {
	tests := []struct {
		name      string
		web       string
		candidate string
		want      bool
	}{
		{name: "match", web: "pw", candidate: "pw", want: true},
		{name: "mismatch", web: "pw", candidate: "other"},
		{name: "empty candidate", web: "pw", candidate: ""},
		{name: "empty password never matches", web: "", candidate: ""},
		{name: "empty password with candidate", web: "", candidate: "pw"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Settings{WebPassword: tt.web}
			if got := s.WebPasswordMatches(tt.candidate); got != tt.want {
				t.Fatalf("WebPasswordMatches(%q) = %v, want %v", tt.candidate, got, tt.want)
			}
		})
	}
}

func TestClone(t *testing.T) {
	original := &Settings{
		Password:                "pw",
		WhitelistModels:         []string{"a"},
		BlockedModels:           []string{"b"},
		WhitelistUserAgent:      []string{"ua"},
		AllowedOrigins:          []string{"https://a"},
		PrefillFixModels:        []string{"m"},
		PrefillFixExcludeModels: []string{"x"},
		MaxThinkingModelLevels:  map[string]any{"k": "v"},
		ClaudeModelAliases:      map[string]any{"opus": "claude"},
		ResponsesModelAliases:   map[string]any{"gpt": "x"},
		Search:                  SearchConfig{SearchMode: true, SearchPrompt: "sp"},
	}
	clone := original.Clone()
	if clone == original {
		t.Fatal("Clone 返回了同一个指针")
	}
	if !reflect.DeepEqual(clone, original) {
		t.Fatalf("Clone 内容不一致:\n%#v\n%#v", clone, original)
	}

	clone.WhitelistModels[0] = "changed"
	clone.PrefillFixModels[0] = "changed"
	clone.MaxThinkingModelLevels["k"] = "changed"
	clone.ClaudeModelAliases["opus"] = "changed"
	clone.Search.SearchMode = false
	if original.WhitelistModels[0] != "a" || original.PrefillFixModels[0] != "m" {
		t.Error("Clone 未深拷贝切片")
	}
	if original.MaxThinkingModelLevels["k"] != "v" || original.ClaudeModelAliases["opus"] != "claude" {
		t.Error("Clone 未深拷贝映射")
	}
	if !original.Search.SearchMode {
		t.Error("Clone 的 Search 与原始对象共享")
	}

	nilClone := (&Settings{}).Clone()
	if nilClone.WhitelistModels != nil || nilClone.MaxThinkingModelLevels != nil {
		t.Error("Clone 把 nil 切片/映射变成了非 nil")
	}
}

func TestUpdate(t *testing.T) {
	restoreCurrentSettings(t)
	base := &Settings{ConcurrentRequests: 1, WhitelistModels: []string{"a"}}
	Set(base)

	updated := Update(func(s *Settings) {
		s.ConcurrentRequests = 5
		s.WhitelistModels = append(s.WhitelistModels, "b")
	})
	if updated != Get() {
		t.Fatal("Update 未替换当前快照")
	}
	if updated.ConcurrentRequests != 5 {
		t.Errorf("ConcurrentRequests = %d", updated.ConcurrentRequests)
	}
	if !reflect.DeepEqual(updated.WhitelistModels, []string{"a", "b"}) {
		t.Errorf("WhitelistModels = %#v", updated.WhitelistModels)
	}
	if base.ConcurrentRequests != 1 || len(base.WhitelistModels) != 1 {
		t.Error("Update 修改了旧快照")
	}
}

func TestToMap(t *testing.T) {
	restoreCurrentSettings(t)
	s := &Settings{
		Password:               "pw",
		WebPassword:            "wp",
		GeminiAPIKeys:          "k1",
		InvalidAPIKeys:         "bad",
		GoogleCredentialsJSON:  `{"private_key":"x"}`,
		VertexExpressAPIKey:    "vertex",
		GithubToken:            "gh",
		PvpKey:                 "pvp",
		DisabledAPIKeys:        "disabled",
		ConcurrentRequests:     4,
		WhitelistModels:        []string{"m"},
		Search:                 SearchConfig{SearchMode: true, SearchPrompt: "sp"},
		MaxThinkingModelLevels: map[string]any{"k": "v"},
	}

	plain := s.ToMap(false)
	if len(plain) != len(Specs) {
		t.Errorf("ToMap(false) 返回 %d 项，Specs 有 %d 项", len(plain), len(Specs))
	}
	if plain["PASSWORD"] != "pw" || plain["GITHUB_TOKEN"] != "gh" {
		t.Errorf("ToMap(false) 不应脱敏: %#v", plain["PASSWORD"])
	}
	if plain["CONCURRENT_REQUESTS"] != 4 {
		t.Errorf("CONCURRENT_REQUESTS = %#v", plain["CONCURRENT_REQUESTS"])
	}
	if !reflect.DeepEqual(plain["WHITELIST_MODELS"], []string{"m"}) {
		t.Errorf("WHITELIST_MODELS = %#v", plain["WHITELIST_MODELS"])
	}
	if !reflect.DeepEqual(plain["search"], SearchConfig{SearchMode: true, SearchPrompt: "sp"}) {
		t.Errorf("search = %#v", plain["search"])
	}
	if !reflect.DeepEqual(plain["MAX_THINKING_MODEL_LEVELS"], map[string]any{"k": "v"}) {
		t.Errorf("MAX_THINKING_MODEL_LEVELS = %#v", plain["MAX_THINKING_MODEL_LEVELS"])
	}

	redacted := s.ToMap(true)
	for _, name := range []string{
		"PASSWORD", "WEB_PASSWORD", "GEMINI_API_KEYS", "GOOGLE_CREDENTIALS_JSON",
		"VERTEX_EXPRESS_API_KEY", "GITHUB_TOKEN", "PVP_KEY", "DISABLED_API_KEYS", "INVALID_API_KEYS",
	} {
		if redacted[name] != "" {
			t.Errorf("ToMap(true) 未脱敏 %s = %#v", name, redacted[name])
		}
	}
	if redacted["CONCURRENT_REQUESTS"] != 4 {
		t.Errorf("ToMap(true) 误改非敏感项 CONCURRENT_REQUESTS = %#v", redacted["CONCURRENT_REQUESTS"])
	}

	empty := (&Settings{}).ToMap(true)
	for _, name := range []string{"PASSWORD", "PVP_KEY"} {
		if empty[name] != "" {
			t.Errorf("空字段脱敏后应为空字符串: %s = %#v", name, empty[name])
		}
	}
}

func TestUpdateKeepsConcurrentChanges(t *testing.T) {
	old := Get()
	t.Cleanup(func() { Set(old) })
	Set(&Settings{})

	firstStarted := make(chan struct{})
	finishFirst := make(chan struct{})
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		Update(func(s *Settings) {
			close(firstStarted)
			<-finishFirst
			s.ConcurrentRequests = 7
		})
	}()
	<-firstStarted

	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		Update(func(s *Settings) { s.MaxRetryNum = 9 })
	}()
	close(finishFirst)
	<-firstDone
	<-secondDone

	if s := Get(); s.ConcurrentRequests != 7 || s.MaxRetryNum != 9 {
		t.Fatalf("并发设置更新丢失: concurrent=%d retries=%d", s.ConcurrentRequests, s.MaxRetryNum)
	}
}

func TestWebPasswordFallbackSemantics(t *testing.T) {
	t.Setenv("PASSWORD", "local-password")
	// 未设置 WEB_PASSWORD → 回退 PASSWORD（settings.py:23 env_str 默认值）。
	t.Setenv("WEB_PASSWORD", "")
	os.Unsetenv("WEB_PASSWORD")
	if !Load().WebPasswordMatches("local-password") {
		t.Fatal("未设置 WEB_PASSWORD 应回退 PASSWORD")
	}
	// 显式设为空串 → 保持空串（Python fail-closed：面板密码为空无法登录）。
	t.Setenv("WEB_PASSWORD", "")
	if pw := Load().WebPassword; pw != "" {
		t.Fatalf("显式空 WEB_PASSWORD 应保持空串，得到 %q", pw)
	}
}
