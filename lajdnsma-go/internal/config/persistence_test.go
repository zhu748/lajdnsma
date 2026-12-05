package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// isolateStorage 把 STORAGE_DIR 指向临时目录并打开持久化开关，返回该目录。
func isolateStorage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("STORAGE_DIR", dir)
	t.Setenv("ENABLE_STORAGE", "true")
	return dir
}

// restoreCurrentSettings 在测试结束后恢复全局配置快照，避免污染同包其它测试。
func restoreCurrentSettings(t *testing.T) {
	t.Helper()
	previous := Get()
	t.Cleanup(func() { Set(previous) })
}

func writeSettingsFile(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "settings.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写入测试用 settings.json 失败: %v", err)
	}
	return path
}

func assertEqual[T comparable](t *testing.T, label string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func assertSliceEqual(t *testing.T, label string, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %#v, want %#v", label, got, want)
	}
}

func TestSettingsPath(t *testing.T) {
	s := &Settings{StorageDir: filepath.Join("tmp", "storage")}
	want := filepath.Join("tmp", "storage", "settings.json")
	assertEqual(t, "SettingsPath", SettingsPath(s), want)
}

func TestSaveDisabledDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STORAGE_DIR", dir)
	t.Setenv("ENABLE_STORAGE", "false")
	restoreCurrentSettings(t)

	s := Load()
	if s.EnableStorage {
		t.Fatal("ENABLE_STORAGE=false 时 Load() 仍开启持久化")
	}
	Set(s)
	if err := Save(); err != nil {
		t.Fatalf("禁用持久化时 Save() 返回错误: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("禁用持久化时不应写文件，stat err = %v", err)
	}
}

func TestSaveCreatesStorageDirAndLeavesNoTempFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "deeper")
	t.Setenv("STORAGE_DIR", dir)
	t.Setenv("ENABLE_STORAGE", "true")
	restoreCurrentSettings(t)

	s := Load()
	Set(s)
	if err := Save(); err != nil {
		t.Fatalf("Save() 错误: %v", err)
	}
	path := filepath.Join(dir, "settings.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("settings.json 未生成: %v", err)
	}
	tmpFiles, err := filepath.Glob(filepath.Join(dir, "*.tmp"))
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(tmpFiles) != 0 {
		t.Fatalf("Save() 残留临时文件: %v", tmpFiles)
	}
}

func TestSaveMkdirError(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("准备占位文件失败: %v", err)
	}
	// STORAGE_DIR 指向普通文件，MkdirAll 必然失败。
	t.Setenv("STORAGE_DIR", blocker)
	t.Setenv("ENABLE_STORAGE", "true")
	restoreCurrentSettings(t)
	Set(Load())

	err := Save()
	if err == nil {
		t.Fatal("Save() 未返回错误")
	}
	if !strings.Contains(err.Error(), "创建存储目录失败") {
		t.Fatalf("错误信息 = %q", err.Error())
	}
}

// TestSaveWritesOnlyPersistable 校验落盘白名单：凭据与存储开关永不进入 settings.json。
func TestSaveWritesOnlyPersistable(t *testing.T) {
	dir := isolateStorage(t)
	restoreCurrentSettings(t)

	s := Load()
	s.Password = "super-secret"
	s.WebPassword = "web-secret"
	s.GeminiAPIKeys = "key-a,key-b"
	s.GoogleCredentialsJSON = `{"private_key":"x"}`
	s.GithubToken = "gh-token"
	s.VertexExpressAPIKey = "vertex-key"
	s.StorageDir = dir
	s.EnableStorage = true
	s.DisabledAPIKeys = "k1,k2"
	Set(s)

	if err := Save(); err != nil {
		t.Fatalf("Save() 错误: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("读取 settings.json 失败: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("settings.json 不是合法 JSON: %v", err)
	}

	persistable := Persistable()
	if len(parsed) != len(persistable) {
		t.Errorf("落盘 %d 项，可持久化白名单有 %d 项", len(parsed), len(persistable))
	}
	for _, name := range persistable {
		if _, ok := parsed[name]; !ok {
			t.Errorf("落盘内容缺少可持久化项 %q", name)
		}
	}
	for _, name := range []string{
		"PASSWORD", "WEB_PASSWORD", "GEMINI_API_KEYS", "INVALID_API_KEYS",
		"GOOGLE_CREDENTIALS_JSON", "VERTEX_EXPRESS_API_KEY", "GITHUB_TOKEN",
		"STORAGE_DIR", "ENABLE_STORAGE", "BASE_DIR", "WHITELIST_MODELS",
		"DASHBOARD_URL", "ALLOWED_ORIGINS",
	} {
		if _, ok := parsed[name]; ok {
			t.Errorf("落盘内容包含不可持久化项 %q", name)
		}
	}
	if strings.Contains(string(raw), "super-secret") || strings.Contains(string(raw), "gh-token") {
		t.Fatal("settings.json 泄露了凭据")
	}
	if !strings.Contains(string(raw), "\n    \"CONCURRENT_REQUESTS\"") {
		t.Errorf("settings.json 未使用 4 空格缩进:\n%s", raw)
	}
}

func TestSaveLoadPersistedRoundTrip(t *testing.T) {
	dir := isolateStorage(t)
	restoreCurrentSettings(t)

	s := Load()
	s.KeyRotationStrategy = "polling"
	s.FakeStreaming = true
	s.FakeStreamingInterval = 0.25
	s.ConcurrentRequests = 4
	s.MaxConcurrentRequests = 8
	s.CacheExpiryTime = 0
	s.DebugMaxRecords = 250
	s.DebugMaxTotalMB = 512
	s.PrefillFixPrompt = "custom prompt"
	s.PrefillFixModels = []string{"m1", "m2"}
	s.PrefillFixExcludeModels = []string{"x1"}
	s.MaxThinkingModelLevels = map[string]any{"gemini-2.5-pro": float64(2)}
	s.Search = SearchConfig{SearchMode: true, SearchPrompt: "search prompt"}
	s.ClaudeModelAliases = map[string]any{"opus": "claude-x"}
	s.ResponsesStatelessCompat = false
	s.DisabledAPIKeys = "k1,k2"
	s.RandomStringLength = 9
	Set(s)
	if err := Save(); err != nil {
		t.Fatalf("Save() 错误: %v", err)
	}

	fresh := Load()
	if fresh.ConcurrentRequests == 4 {
		t.Fatal("测试前提失效：Load() 已从环境变量读到 4")
	}
	ignored, err := LoadPersisted(fresh)
	if err != nil {
		t.Fatalf("LoadPersisted() 错误: %v", err)
	}
	assertSliceEqual(t, "ignored", ignored, nil)

	assertEqual(t, "KeyRotationStrategy", fresh.KeyRotationStrategy, "polling")
	assertEqual(t, "FakeStreaming", fresh.FakeStreaming, true)
	assertEqual(t, "FakeStreamingInterval", fresh.FakeStreamingInterval, 0.25)
	assertEqual(t, "ConcurrentRequests", fresh.ConcurrentRequests, 4)
	assertEqual(t, "MaxConcurrentRequests", fresh.MaxConcurrentRequests, 8)
	assertEqual(t, "CacheExpiryTime", fresh.CacheExpiryTime, 0)
	assertEqual(t, "DebugMaxRecords", fresh.DebugMaxRecords, 250)
	assertEqual(t, "DebugMaxTotalMB", fresh.DebugMaxTotalMB, 512)
	assertEqual(t, "PrefillFixPrompt", fresh.PrefillFixPrompt, "custom prompt")
	assertSliceEqual(t, "PrefillFixModels", fresh.PrefillFixModels, []string{"m1", "m2"})
	assertSliceEqual(t, "PrefillFixExcludeModels", fresh.PrefillFixExcludeModels, []string{"x1"})
	assertEqual(t, "Search.SearchMode", fresh.Search.SearchMode, true)
	assertEqual(t, "Search.SearchPrompt", fresh.Search.SearchPrompt, "search prompt")
	assertEqual(t, "ResponsesStatelessCompat", fresh.ResponsesStatelessCompat, false)
	assertEqual(t, "DisabledAPIKeys", fresh.DisabledAPIKeys, "k1,k2")
	assertEqual(t, "RandomStringLength", fresh.RandomStringLength, 9)

	levels := fresh.MaxThinkingModelLevels
	if len(levels) != 1 {
		t.Fatalf("MaxThinkingModelLevels = %#v, want 1 项", levels)
	}
	number, ok := levels["gemini-2.5-pro"].(json.Number)
	if !ok || number.String() != "2" {
		t.Errorf("MaxThinkingModelLevels[gemini-2.5-pro] = %#v, want json.Number(2)", levels["gemini-2.5-pro"])
	}
	if !reflect.DeepEqual(fresh.ClaudeModelAliases, map[string]any{"opus": "claude-x"}) {
		t.Errorf("ClaudeModelAliases = %#v", fresh.ClaudeModelAliases)
	}
	// 落盘再读回不应恢复被排除的凭据。
	if fresh.Password != "" || fresh.GeminiAPIKeys != "" {
		t.Errorf("凭据被意外恢复: password=%q keys=%q", fresh.Password, fresh.GeminiAPIKeys)
	}
	if fresh.StorageDir != dir {
		t.Errorf("StorageDir = %q, want %q（应来自环境变量而非文件）", fresh.StorageDir, dir)
	}
}

func TestLoadPersistedDisabled(t *testing.T) {
	dir := t.TempDir()
	writeSettingsFile(t, dir, `{"CONCURRENT_REQUESTS": 9}`)

	s := &Settings{EnableStorage: false, StorageDir: dir, ConcurrentRequests: 1}
	ignored, err := LoadPersisted(s)
	if err != nil {
		t.Fatalf("禁用持久化时 LoadPersisted() 返回错误: %v", err)
	}
	assertSliceEqual(t, "ignored", ignored, nil)
	assertEqual(t, "ConcurrentRequests", s.ConcurrentRequests, 1)
}

func TestLoadPersistedMissingFile(t *testing.T) {
	s := &Settings{EnableStorage: true, StorageDir: t.TempDir(), ConcurrentRequests: 2}
	ignored, err := LoadPersisted(s)
	if err != nil {
		t.Fatalf("文件不存在时 LoadPersisted() 返回错误: %v", err)
	}
	assertSliceEqual(t, "ignored", ignored, nil)
	assertEqual(t, "ConcurrentRequests", s.ConcurrentRequests, 2)
}

func TestLoadPersistedInvalidFile(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "broken json", body: `{"CONCURRENT_REQUESTS": `},
		{name: "array root", body: `[1,2]`},
		{name: "null root", body: `null`},
		{name: "string root", body: `"text"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeSettingsFile(t, dir, tt.body)
			s := &Settings{EnableStorage: true, StorageDir: dir, ConcurrentRequests: 1}
			_, err := LoadPersisted(s)
			if err == nil {
				t.Fatal("LoadPersisted() 未返回错误")
			}
			if err.Error() != "持久化设置文件格式无效，已跳过加载" {
				t.Errorf("错误信息 = %q", err.Error())
			}
			assertEqual(t, "ConcurrentRequests", s.ConcurrentRequests, 1)
		})
	}
}

func TestLoadPersistedSkipsUnknownAndNonPersistable(t *testing.T) {
	dir := t.TempDir()
	writeSettingsFile(t, dir, `{
		"PASSWORD": "hacked",
		"GEMINI_API_KEYS": "hacked-key",
		"STORAGE_DIR": "/evil",
		"ENABLE_STORAGE": false,
		"WHITELIST_MODELS": ["evil"],
		"NOT_A_SETTING": 1,
		"CONCURRENT_REQUESTS": 7
	}`)

	s := &Settings{EnableStorage: true, StorageDir: dir, Password: "orig", ConcurrentRequests: 1}
	ignored, err := LoadPersisted(s)
	if err != nil {
		t.Fatalf("LoadPersisted() 错误: %v", err)
	}
	assertSliceEqual(t, "ignored", ignored, nil)
	assertEqual(t, "Password", s.Password, "orig")
	assertEqual(t, "StorageDir", s.StorageDir, dir)
	assertEqual(t, "EnableStorage", s.EnableStorage, true)
	assertEqual(t, "ConcurrentRequests", s.ConcurrentRequests, 7)
	if s.WhitelistModels != nil {
		t.Errorf("WhitelistModels 被文件覆盖: %#v", s.WhitelistModels)
	}
}

func TestLoadPersistedRejectsInvalidValues(t *testing.T) {
	dir := t.TempDir()
	writeSettingsFile(t, dir, `{
		"CONCURRENT_REQUESTS": 0,
		"FAKE_STREAMING": "yes",
		"DEBUG_MAX_RECORDS": 1.5,
		"DEBUG_MAX_TOTAL_MB": 20000,
		"PREFILL_FIX_MODELS": ["a", 1],
		"MAX_THINKING_MODEL_LEVELS": "nope",
		"LOG_RETENTION_HOURS": -1
	}`)

	s := &Settings{
		EnableStorage:          true,
		StorageDir:             dir,
		ConcurrentRequests:     2,
		FakeStreaming:          false,
		DebugMaxRecords:        100,
		DebugMaxTotalMB:        200,
		PrefillFixModels:       []string{"keep"},
		LogRetentionHours:      24,
		MaxThinkingModelLevels: nil,
	}
	ignored, err := LoadPersisted(s)
	if err != nil {
		t.Fatalf("LoadPersisted() 错误: %v", err)
	}
	wantIgnored := []string{
		"CONCURRENT_REQUESTS",
		"DEBUG_MAX_RECORDS",
		"DEBUG_MAX_TOTAL_MB",
		"FAKE_STREAMING",
		"LOG_RETENTION_HOURS",
		"MAX_THINKING_MODEL_LEVELS",
		"PREFILL_FIX_MODELS",
	}
	assertSliceEqual(t, "ignored", ignored, wantIgnored)

	assertEqual(t, "ConcurrentRequests", s.ConcurrentRequests, 2)
	assertEqual(t, "FakeStreaming", s.FakeStreaming, false)
	assertEqual(t, "DebugMaxRecords", s.DebugMaxRecords, 100)
	assertEqual(t, "DebugMaxTotalMB", s.DebugMaxTotalMB, 200)
	assertEqual(t, "LogRetentionHours", s.LogRetentionHours, 24.0)
	assertSliceEqual(t, "PrefillFixModels", s.PrefillFixModels, []string{"keep"})
	if s.MaxThinkingModelLevels != nil {
		t.Errorf("MaxThinkingModelLevels = %#v, want nil", s.MaxThinkingModelLevels)
	}
}

func TestLoadPersistedAcceptsNumericForms(t *testing.T) {
	dir := t.TempDir()
	writeSettingsFile(t, dir, `{
		"CACHE_EXPIRY_TIME": 120,
		"LOG_RETENTION_HOURS": 2.5,
		"FAKE_STREAMING": true,
		"PREFILL_FIX_PROMPT": "prompt",
		"PREFILL_FIX_MODELS": ["a", "b"]
	}`)

	s := &Settings{EnableStorage: true, StorageDir: dir}
	ignored, err := LoadPersisted(s)
	if err != nil {
		t.Fatalf("LoadPersisted() 错误: %v", err)
	}
	assertSliceEqual(t, "ignored", ignored, nil)
	assertEqual(t, "CacheExpiryTime", s.CacheExpiryTime, 120)
	assertEqual(t, "LogRetentionHours", s.LogRetentionHours, 2.5)
	assertEqual(t, "FakeStreaming", s.FakeStreaming, true)
	assertEqual(t, "PrefillFixPrompt", s.PrefillFixPrompt, "prompt")
	assertSliceEqual(t, "PrefillFixModels", s.PrefillFixModels, []string{"a", "b"})
}

func TestLoadPersistedSearchMergesKnownKeys(t *testing.T) {
	dir := t.TempDir()
	writeSettingsFile(t, dir, `{"search": {"search_mode": true}}`)

	s := &Settings{
		EnableStorage: true,
		StorageDir:    dir,
		Search:        SearchConfig{SearchMode: false, SearchPrompt: "keep"},
	}
	if _, err := LoadPersisted(s); err != nil {
		t.Fatalf("LoadPersisted() 错误: %v", err)
	}
	assertEqual(t, "Search.SearchMode", s.Search.SearchMode, true)
	assertEqual(t, "Search.SearchPrompt", s.Search.SearchPrompt, "keep")
}

func TestLoadAll(t *testing.T) {
	dir := isolateStorage(t)
	t.Setenv("MAX_RETRY_NUM", "7")
	writeSettingsFile(t, dir, `{"MAX_EMPTY_RESPONSES": 9}`)
	restoreCurrentSettings(t)

	s, ignored, err := LoadAll()
	if err != nil {
		t.Fatalf("LoadAll() 错误: %v", err)
	}
	assertSliceEqual(t, "ignored", ignored, nil)
	assertEqual(t, "MaxRetryNum", s.MaxRetryNum, 7)
	assertEqual(t, "MaxEmptyResponses", s.MaxEmptyResponses, 9)
	if Get() != s {
		t.Fatal("LoadAll() 未把结果设为当前快照")
	}
}

func TestLoadAllInvalidFileKeepsSnapshot(t *testing.T) {
	dir := isolateStorage(t)
	writeSettingsFile(t, dir, `{broken`)
	restoreCurrentSettings(t)

	previous := Get()
	s, _, err := LoadAll()
	if err == nil {
		t.Fatal("LoadAll() 未返回错误")
	}
	if s == nil {
		t.Fatal("LoadAll() 出错时仍应返回环境变量配置")
	}
	if Get() != previous {
		t.Fatal("LoadAll() 出错时不应替换当前快照")
	}
}

func TestLoadPersistedRestoresAliasOrder(t *testing.T) {
	dir := isolateStorage(t)
	restoreCurrentSettings(t)
	writeSettingsFile(t, dir, `{"CLAUDE_MODEL_ALIASES":{"zzz-*":"gemini-2.5-pro","aaa-*":"gemini-2.0-flash"},`+
		`"RESPONSES_MODEL_ALIASES":{"yyy-*":"gemini-2.5-pro","bbb-*":"gemini-2.0-flash"}}`)

	s := Load()
	if _, err := LoadPersisted(s); err != nil {
		t.Fatalf("LoadPersisted: %v", err)
	}
	// map 不保序，键序必须从原始 JSON 里补回（select_alias_model 依赖声明序）。
	assertSliceEqual(t, "ClaudeModelAliasesOrder", s.ClaudeModelAliasesOrder, []string{"zzz-*", "aaa-*"})
	assertSliceEqual(t, "ResponsesModelAliasesOrder", s.ResponsesModelAliasesOrder, []string{"yyy-*", "bbb-*"})
}

func TestSaveLoadPersistedKeepsAliasOrder(t *testing.T) {
	dir := isolateStorage(t)
	restoreCurrentSettings(t)

	s := Load()
	s.ClaudeModelAliases = map[string]any{"zzz-*": "gemini-2.5-pro", "aaa-*": "gemini-2.0-flash"}
	s.ClaudeModelAliasesOrder = []string{"zzz-*", "aaa-*"}
	Set(s)
	if err := Save(); err != nil {
		t.Fatalf("Save() 错误: %v", err)
	}

	// 落盘顺序必须与声明顺序一致（Go 的 map 编码恒按字典序）。
	raw, err := os.ReadFile(filepath.Join(dir, "settings.json"))
	if err != nil {
		t.Fatalf("读取 settings.json: %v", err)
	}
	text := string(raw)
	zzz, aaa := strings.Index(text, "zzz-*"), strings.Index(text, "aaa-*")
	if zzz < 0 || aaa < 0 || zzz > aaa {
		t.Fatalf("settings.json 未保留声明序（zzz=%d aaa=%d）: %s", zzz, aaa, text)
	}

	restored := Load()
	if _, err := LoadPersisted(restored); err != nil {
		t.Fatalf("LoadPersisted: %v", err)
	}
	assertSliceEqual(t, "ClaudeModelAliasesOrder", restored.ClaudeModelAliasesOrder, []string{"zzz-*", "aaa-*"})
	if restored.ClaudeModelAliases["zzz-*"] != "gemini-2.5-pro" {
		t.Fatalf("aliases = %v", restored.ClaudeModelAliases)
	}
}
