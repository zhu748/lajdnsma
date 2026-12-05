// config_updates_test.go 覆盖 POST /update-config 的分发与参数校验
// （表驱动，全部断言 1:1 复刻 Python 的中文错误文案）。
package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
)

// lastRecorder 保存最近一次调用的响应，供 check 断言响应字段。
var lastRecorder *httptest.ResponseRecorder

// callUpdateConfig 直接调用 /update-config 处理器，返回响应与错误。
func callUpdateConfig(t *testing.T, h *Handler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/update-config", nil)
	rec := httptest.NewRecorder()
	if err := h.handleUpdateConfig(rec, req, body); err != nil {
		writeAPIFailure(rec, err)
	}
	lastRecorder = rec
	return rec
}

func TestUpdateConfigDispatch(t *testing.T) {
	tests := []struct {
		name       string
		body       map[string]any
		wantStatus int
		wantDetail string
		wantMsg    string
		check      func(t *testing.T, s *config.Settings)
	}{
		{
			name:       "未知配置项",
			body:       map[string]any{"key": "nope", "value": 1},
			wantStatus: http.StatusBadRequest,
			wantDetail: "不支持的配置项：nope",
		},
		{
			name:       "键名为空",
			body:       map[string]any{"key": "", "value": 1},
			wantStatus: http.StatusBadRequest,
			wantDetail: "配置项键名必须为非空字符串",
		},
		{
			name:       "键名不是字符串",
			body:       map[string]any{"key": 7, "value": 1},
			wantStatus: http.StatusBadRequest,
			wantDetail: "配置项键名必须为非空字符串",
		},
		{
			name:       "整数配置被拒绝（0）",
			body:       map[string]any{"key": "max_retry_num", "value": 0},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：最大重试次数必须大于0，应为整数",
		},
		{
			name:       "整数配置被拒绝（bool）",
			body:       map[string]any{"key": "max_retry_num", "value": true},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：最大重试次数必须大于0，应为整数",
		},
		{
			name:       "整数配置被拒绝（小数）",
			body:       map[string]any{"key": "max_retry_num", "value": 3.5},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：最大重试次数必须大于0，应为整数",
		},
		{
			name:       "整数配置接受数字字符串",
			body:       map[string]any{"key": "concurrent_requests", "value": "7"},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 concurrent_requests 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if s.ConcurrentRequests != 7 {
					t.Fatalf("ConcurrentRequests = %d, want 7", s.ConcurrentRequests)
				}
			},
		},
		{
			name:       "布尔配置被拒绝",
			body:       map[string]any{"key": "fake_streaming", "value": "yes"},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：应为布尔值",
		},
		{
			name:       "布尔配置成功",
			body:       map[string]any{"key": "fake_streaming", "value": false},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 fake_streaming 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if s.FakeStreaming {
					t.Fatal("FakeStreaming 应为 false")
				}
			},
		},
		{
			name:       "浮点配置被拒绝",
			body:       map[string]any{"key": "fake_streaming_interval", "value": 0},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：假流式间隔必须大于0，应为有限数字",
		},
		{
			name:       "浮点配置成功",
			body:       map[string]any{"key": "fake_streaming_interval", "value": 0.5},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 fake_streaming_interval 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if s.FakeStreamingInterval != 0.5 {
					t.Fatalf("FakeStreamingInterval = %v, want 0.5", s.FakeStreamingInterval)
				}
			},
		},
		{
			name:       "调试记录上限超范围",
			body:       map[string]any{"key": "debug_max_records", "value": 20000},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数超出范围：调试会话保存数量不能超过 10000",
		},
		{
			name:       "调试抓包上限过小",
			body:       map[string]any{"key": "debug_max_total_mb", "value": 5},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：调试抓包容量上限必须为不小于 10 的整数（MB），应为整数",
		},
		{
			name:       "思考等级必须是对象",
			body:       map[string]any{"key": "max_thinking_model_levels", "value": []any{}},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：max_thinking_model_levels 应为 JSON 对象（模型名 → 等级）",
		},
		{
			// Python 对「字符串但不在合法级别内」的取值会继续走 int 转换，
			// 因此报的是 budget 文案；类型不符（bool/对象）才报「思考等级值无效」。
			name:       "思考等级字符串非法",
			body:       map[string]any{"key": "max_thinking_model_levels", "value": map[string]any{"m": "ultra"}},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：模型 m 的 budget 必须为不小于 -1 的整数，应为整数",
		},
		{
			name:       "思考等级类型不符",
			body:       map[string]any{"key": "max_thinking_model_levels", "value": map[string]any{"m": true}},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "模型 m 的思考等级值无效：应为 minimal/low/medium/high、off、dynamic 或数字",
		},
		{
			name:       "思考等级成功（含数字 budget）",
			body:       map[string]any{"key": "max_thinking_model_levels", "value": map[string]any{"m": "LOW", "n": 1024}},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 max_thinking_model_levels 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if got := s.MaxThinkingModelLevels["m"]; got != "low" {
					t.Fatalf("m = %v, want low", got)
				}
				if got := s.MaxThinkingModelLevels["n"]; got != 1024 {
					t.Fatalf("n = %v, want 1024", got)
				}
			},
		},
		{
			name:       "密钥轮换策略非法",
			body:       map[string]any{"key": "key_rotation_strategy", "value": "random"},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "不支持的 key_rotation_strategy 值：random（仅支持 'fill' 或 'polling'）",
		},
		{
			name:       "密钥轮换策略归一化",
			body:       map[string]any{"key": "key_rotation_strategy", "value": " POLLING "},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 key_rotation_strategy 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if s.KeyRotationStrategy != "polling" {
					t.Fatalf("KeyRotationStrategy = %q, want polling", s.KeyRotationStrategy)
				}
			},
		},
		{
			name:       "PVP 模式类型错误",
			body:       map[string]any{"key": "pvp_mode", "value": "true"},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：pvp_mode 应为布尔值",
		},
		{
			name:       "PVP 密钥类型错误",
			body:       map[string]any{"key": "pvp_key", "value": 123},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：pvp_key 应为字符串",
		},
		{
			name:       "PVP 重试次数下限",
			body:       map[string]any{"key": "pvp_max_retries", "value": 0},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：PVP 最大重试次数必须大于等于 1，应为整数",
		},
		{
			name:       "GitHub Token 过短",
			body:       map[string]any{"key": "github_token", "value": "short"},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数格式错误：GitHub Token 长度应在 20 到 255 之间",
		},
		{
			name:       "GitHub Token 含空白",
			body:       map[string]any{"key": "github_token", "value": "has space here 1234567890"},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数格式错误：GitHub Token 不能包含空格或换行",
		},
		{
			name:       "GitHub Token 非法字符",
			body:       map[string]any{"key": "github_token", "value": "ghp_abc!defghijklmnopqrstu"},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数格式错误：GitHub Token 只能包含字母、数字、下划线和连字符",
		},
		{
			name:       "Google 凭证类型错误",
			body:       map[string]any{"key": "google_credentials_json", "value": 123},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：Google Credentials JSON 应为字符串",
		},
		{
			name:       "Google 凭证管理器未初始化",
			body:       map[string]any{"key": "google_credentials_json", "value": `{"type":"service_account"}`},
			wantStatus: http.StatusServiceUnavailable,
			wantDetail: "凭证管理器尚未初始化",
		},
		{
			name:       "API 密钥类型错误",
			body:       map[string]any{"key": "gemini_api_keys", "value": 123},
			wantStatus: http.StatusUnprocessableEntity,
			wantDetail: "参数类型错误：API密钥应为逗号分隔的字符串",
		},
		{
			name:       "API 密钥为空",
			body:       map[string]any{"key": "gemini_api_keys", "value": " , ,"},
			wantStatus: http.StatusBadRequest,
			wantDetail: "未提供有效的API密钥",
		},
		{
			name:       "联网搜索模式成功",
			body:       map[string]any{"key": "search_mode", "value": true},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 search_mode 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if !s.Search.SearchMode {
					t.Fatal("SearchMode 应为 true")
				}
			},
		},
		{
			name:       "联网搜索提示成功",
			body:       map[string]any{"key": "search_prompt", "value": "自定义提示"},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 search_prompt 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if s.Search.SearchPrompt != "自定义提示" {
					t.Fatalf("SearchPrompt = %q", s.Search.SearchPrompt)
				}
			},
		},
		{
			name:       "Vertex 开关成功",
			body:       map[string]any{"key": "enable_vertex", "value": true},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 enable_vertex 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if !s.EnableVertex {
					t.Fatal("EnableVertex 应为 true")
				}
			},
		},
		{
			name:       "调试模式成功",
			body:       map[string]any{"key": "debug_mode", "value": true},
			wantStatus: http.StatusOK,
			wantMsg:    "配置项 debug_mode 已更新",
			check: func(t *testing.T, s *config.Settings) {
				if !s.DebugMode {
					t.Fatal("DebugMode 应为 true")
				}
			},
		},
		{
			name:       "GitHub Token 保存成功",
			body:       map[string]any{"key": "github_token", "value": "ghp_abcdefghijklmnopqrstuvwxyz"},
			wantStatus: http.StatusOK,
			wantMsg:    "GitHub Token 已保存",
			check: func(t *testing.T, s *config.Settings) {
				// Python 不把 token 写进 settings，而是交给 deploy_info 的运行时/文件/环境变量。
				payload := decodeJSON(t, lastRecorder)
				if payload["github_token_source"] != "runtime" {
					t.Fatalf("github_token_source = %v, want runtime", payload["github_token_source"])
				}
				if payload["github_token_set"] != true {
					t.Fatalf("github_token_set = %v, want true", payload["github_token_set"])
				}
				hint, _ := payload["github_token_hint"].(string)
				if hint == "" || strings.Contains(hint, "abcdefghijkl") {
					t.Fatalf("hint 泄露或为空: %q", hint)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testSettings(t, func(s *config.Settings) {
				s.EnableStorage = false
				s.StorageDir = ""
				s.GithubToken = ""
			})
			h := newTestHandler()
			rec := callUpdateConfig(t, h, tc.body)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantDetail != "" {
				if got := detailOf(t, rec); got != tc.wantDetail {
					t.Fatalf("detail = %q, want %q", got, tc.wantDetail)
				}
				return
			}
			payload := decodeJSON(t, rec)
			if payload["status"] != "success" {
				t.Fatalf("status 字段 = %v", payload["status"])
			}
			if tc.wantMsg != "" && payload["message"] != tc.wantMsg {
				t.Fatalf("message = %q, want %q", payload["message"], tc.wantMsg)
			}
			if tc.check != nil {
				tc.check(t, config.Get())
			}
		})
	}
}

func TestUpdateConfigCredentialsStub(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	replaced := false
	h := New(Deps{
		Keys: newTestHandler().keys(),
		PrepareCredentials: func(raw string) ([]map[string]any, error) {
			if raw == "bad" {
				return nil, errors.New("凭证 JSON 格式无效（位置 1）")
			}
			return []map[string]any{{"type": "service_account"}}, nil
		},
		ReplaceCredentials: func(prepared []map[string]any) error {
			replaced = true
			return nil
		},
		RefreshModels: func(_ context.Context, _ []string) error { return nil },
	})

	rec := callUpdateConfig(t, h, map[string]any{"key": "google_credentials_json", "value": "bad"})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
	if got := detailOf(t, rec); got != "凭证 JSON 格式无效（位置 1）" {
		t.Fatalf("detail = %q", got)
	}

	rec = callUpdateConfig(t, h, map[string]any{"key": "google_credentials_json", "value": `[{"type":"service_account"}]`})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if !replaced {
		t.Fatal("ReplaceCredentials 未被调用")
	}
	if got := detailOf(t, rec); got != "" {
		t.Fatalf("unexpected detail %q", got)
	}
}

func TestUpdateConfigGithubTokenClears(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.EnableStorage = true
		s.StorageDir = t.TempDir()
		s.GithubToken = ""
	})
	h := newTestHandler()

	rec := callUpdateConfig(t, h, map[string]any{"key": "github_token", "value": ""})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["message"] != "GitHub Token 已清除" {
		t.Fatalf("message = %q", payload["message"])
	}
	if payload["github_token_set"] != false {
		t.Fatalf("github_token_set = %v", payload["github_token_set"])
	}
}

// TestUpdateConfigPreservesAliasOrder 覆盖别名表键序：请求体里的声明顺序必须
// 存进 *ModelAliasesOrder（select_alias_model 取第一个匹配的通配模式）。
func TestUpdateConfigPreservesAliasOrder(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.ClaudeModelAliases = nil
		s.ClaudeModelAliasesOrder = nil
	})
	h := New(Deps{
		Keys:   newTestHandler().keys(),
		Models: func() []string { return []string{"gemini-2.5-pro", "gemini-2.0-flash"} },
	})

	// 声明顺序故意与字典序相反，才能验证用的是声明序而不是排序。
	raw := []byte(`{"key":"claude_model_aliases","value":{"zzz-*":"gemini-2.5-pro","aaa-*":"gemini-2.0-flash"}}`)
	body := map[string]any{
		"key": "claude_model_aliases",
		"value": map[string]any{
			"zzz-*": "gemini-2.5-pro",
			"aaa-*": "gemini-2.0-flash",
		},
	}
	req := httptest.NewRequest(http.MethodPost, "/api/update-config", nil)
	req = req.WithContext(withBody(req, body, raw))
	rec := httptest.NewRecorder()
	if err := h.handleUpdateConfig(rec, req, body); err != nil {
		writeAPIFailure(rec, err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", rec.Code, rec.Body.String())
	}

	saved := config.Get()
	if len(saved.ClaudeModelAliases) != 2 {
		t.Fatalf("aliases = %v", saved.ClaudeModelAliases)
	}
	want := []string{"zzz-*", "aaa-*"}
	if len(saved.ClaudeModelAliasesOrder) != len(want) {
		t.Fatalf("order = %v, want %v", saved.ClaudeModelAliasesOrder, want)
	}
	for i := range want {
		if saved.ClaudeModelAliasesOrder[i] != want[i] {
			t.Fatalf("order = %v, want %v", saved.ClaudeModelAliasesOrder, want)
		}
	}
}

func TestUpdateConfigDoesNotPublishFailedSave(t *testing.T) {
	old := config.Get()
	t.Cleanup(func() { config.Set(old) })
	settings := old.Clone()
	settings.EnableStorage = true
	settings.StorageDir = t.TempDir()
	config.Set(settings)
	if err := os.Mkdir(config.SettingsPath(settings), 0700); err != nil {
		t.Fatal(err)
	}
	h := New(Deps{})
	rec := callUpdateConfig(t, h, map[string]any{"key": "enable_thinking", "value": !settings.EnableThinking})
	if rec.Code != http.StatusInternalServerError || config.Get().EnableThinking != settings.EnableThinking {
		t.Fatalf("failed write changed live settings: status=%d", rec.Code)
	}
	rec = callUpdateConfig(t, h, map[string]any{"key": "vertex_express_api_key", "value": "test-key"})
	if rec.Code != http.StatusOK || config.Get().VertexExpressAPIKey != "test-key" {
		t.Fatalf("runtime setting depended on settings.json: status=%d body=%s", rec.Code, rec.Body)
	}
}
