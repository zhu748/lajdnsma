// model_mapping_test.go 覆盖 model_mapping.py 的校验与两个更新端点。
package dashboard

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
)

// withModels 临时替换可用模型列表。
func withModels(t *testing.T, models ...string) {
	t.Helper()
	previous := gemini.GetAvailableModels()
	gemini.SetAvailableModels(models)
	t.Cleanup(func() { gemini.SetAvailableModels(previous) })
}

func TestValidateModelMapping(t *testing.T) {
	withModels(t, "gemini-2.5-pro", "gemini-2.5-flash")
	h := newTestHandler()

	tests := []struct {
		name        string
		defaultVal  any
		aliases     any
		wantDetail  string
		wantDefault string
		wantAlias   map[string]any
	}{
		{
			name:       "默认模型必须是字符串",
			defaultVal: 123,
			wantDetail: "Responses default model must be a string",
		},
		{
			name:       "默认模型必须可用",
			defaultVal: "gpt-4o",
			wantDetail: "Responses default model is not in available models",
		},
		{
			name:       "别名必须是对象",
			defaultVal: "",
			aliases:    []any{},
			wantDetail: "Responses model aliases must be an object",
		},
		{
			name:       "别名不能含空白",
			defaultVal: "",
			aliases:    map[string]any{"a b": "gemini-2.5-pro"},
			wantDetail: "Alias a b must not contain whitespace",
		},
		{
			name:       "别名不能与真实模型冲突",
			defaultVal: "",
			aliases:    map[string]any{"gemini-2.5-pro": "gemini-2.5-flash"},
			wantDetail: "Alias gemini-2.5-pro conflicts with an available model",
		},
		{
			name:       "别名目标必须可用",
			defaultVal: "",
			aliases:    map[string]any{"fast": "gpt-4o"},
			wantDetail: "Alias fast target model is not in available models",
		},
		{
			name:        "成功并去除空白",
			defaultVal:  " gemini-2.5-pro ",
			aliases:     map[string]any{" fast ": " gemini-2.5-flash ", "": "x"},
			wantDefault: "gemini-2.5-pro",
			wantAlias:   map[string]any{"fast": "gemini-2.5-flash"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotDefault, gotAliases, err := h.validateModelMapping(tc.defaultVal, tc.aliases, "Responses")
			if tc.wantDetail != "" {
				if err == nil {
					t.Fatal("应返回错误")
				}
				var apiErr *apiError
				if !asAPIError(err, &apiErr) {
					t.Fatalf("err 类型 = %T", err)
				}
				if apiErr.status != http.StatusUnprocessableEntity {
					t.Fatalf("status = %d, want 422", apiErr.status)
				}
				if apiErr.detail != tc.wantDetail {
					t.Fatalf("detail = %v, want %q", apiErr.detail, tc.wantDetail)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected err: %v", err)
			}
			if gotDefault != tc.wantDefault {
				t.Fatalf("default = %q, want %q", gotDefault, tc.wantDefault)
			}
			if len(gotAliases) != len(tc.wantAlias) {
				t.Fatalf("aliases = %v, want %v", gotAliases, tc.wantAlias)
			}
			for key, want := range tc.wantAlias {
				if gotAliases[key] != want {
					t.Fatalf("aliases[%q] = %v, want %v", key, gotAliases[key], want)
				}
			}
		})
	}
}

func TestUpdateModelMappingEndpoints(t *testing.T) {
	tests := []struct {
		name       string
		call       func(h *Handler, w http.ResponseWriter, r *http.Request, body map[string]any) error
		defaultKey string
		aliasKey   string
		wantMsg    string
		prefix     string
	}{
		{
			name: "responses",
			call: func(h *Handler, w http.ResponseWriter, r *http.Request, body map[string]any) error {
				return h.handleUpdateResponsesModelMapping(w, r, body)
			},
			defaultKey: "responses_default_model",
			aliasKey:   "responses_model_aliases",
			wantMsg:    "Responses model mapping updated",
			prefix:     "responses",
		},
		{
			name: "claude",
			call: func(h *Handler, w http.ResponseWriter, r *http.Request, body map[string]any) error {
				return h.handleUpdateClaudeModelMapping(w, r, body)
			},
			defaultKey: "claude_default_model",
			aliasKey:   "claude_model_aliases",
			wantMsg:    "Claude model mapping updated",
			prefix:     "claude",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			testSettings(t, func(s *config.Settings) {
				s.ResponsesDefaultModel = ""
				s.ResponsesModelAliases = nil
				s.ClaudeDefaultModel = ""
				s.ClaudeModelAliases = nil
			})
			withModels(t, "gemini-2.5-pro", "gemini-2.5-flash")
			h := newTestHandler()

			rec := newRecorder()
			body := map[string]any{
				"default_model": "gemini-2.5-pro",
				"aliases":       map[string]any{"fast": "gemini-2.5-flash"},
			}
			if err := tc.call(h, rec, httptest.NewRequest(http.MethodPost, "/", nil), body); err != nil {
				writeAPIFailure(rec, err)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d (body=%s)", rec.Code, rec.Body.String())
			}
			payload := decodeJSON(t, rec)
			if payload["status"] != "success" || payload["message"] != tc.wantMsg {
				t.Fatalf("payload = %v", payload)
			}
			if payload[tc.defaultKey] != "gemini-2.5-pro" {
				t.Fatalf("%s = %v", tc.defaultKey, payload[tc.defaultKey])
			}
			aliases, ok := payload[tc.aliasKey].(map[string]any)
			if !ok || aliases["fast"] != "gemini-2.5-flash" {
				t.Fatalf("%s = %v", tc.aliasKey, payload[tc.aliasKey])
			}

			settings := config.Get()
			if tc.prefix == "responses" {
				if settings.ResponsesDefaultModel != "gemini-2.5-pro" {
					t.Fatalf("ResponsesDefaultModel = %q", settings.ResponsesDefaultModel)
				}
				if settings.ResponsesModelAliases["fast"] != "gemini-2.5-flash" {
					t.Fatalf("ResponsesModelAliases = %v", settings.ResponsesModelAliases)
				}
			} else {
				if settings.ClaudeDefaultModel != "gemini-2.5-pro" {
					t.Fatalf("ClaudeDefaultModel = %q", settings.ClaudeDefaultModel)
				}
				if settings.ClaudeModelAliases["fast"] != "gemini-2.5-flash" {
					t.Fatalf("ClaudeModelAliases = %v", settings.ClaudeModelAliases)
				}
			}
		})
	}
}

func TestUpdateModelMappingRejects(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	withModels(t, "gemini-2.5-pro")
	h := newTestHandler()

	rec := newRecorder()
	err := h.handleUpdateResponsesModelMapping(rec, httptest.NewRequest(http.MethodPost, "/", nil),
		map[string]any{"default_model": "gpt-4o"})
	if err == nil {
		t.Fatal("应返回错误")
	}
	writeAPIFailure(rec, err)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := detailOf(t, rec); got != "Responses default model is not in available models" {
		t.Fatalf("detail = %q", got)
	}
}

func TestModelMappingSaveFailureKeepsCurrentMapping(t *testing.T) {
	const oldModel, newModel = "gemini-2.5-flash", "gemini-2.5-pro"
	withModels(t, oldModel, newModel)
	blockedPath := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blockedPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	testSettings(t, func(s *config.Settings) {
		s.EnableStorage = true
		s.StorageDir = blockedPath
		s.ResponsesDefaultModel = oldModel
		s.ResponsesModelAliases = map[string]any{"existing": oldModel}
	})

	h := newTestHandler()
	rec := callBody(t, h.handleUpdateResponsesModelMapping, h, map[string]any{
		"default_model": newModel,
		"aliases":       map[string]any{"new": newModel},
	})
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("write failure returned HTTP %d, want 500", rec.Code)
	}
	settings := config.Get()
	if settings.ResponsesDefaultModel != oldModel || settings.ResponsesModelAliases["existing"] != oldModel || len(settings.ResponsesModelAliases) != 1 {
		t.Fatal("failed write changed the live model mapping")
	}
}
