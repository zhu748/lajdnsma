package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
)

// TestProbeKeysSkipsCheckButLoadsModels：SKIP_CHECK_API_KEY=true 时启动流程同样要加载模型列表，
// 否则所有对话请求都会因为“无效的模型”被拒绝。
func TestProbeKeysSkipsCheckButLoadsModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models" {
			http.Error(w, `{"error":{"code":404,"message":"not found","status":"NOT_FOUND"}}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"},{"name":"models/gemini-2.5-pro"}]}`))
	}))
	defer upstream.Close()

	for k, v := range map[string]string{
		"PASSWORD":              "",
		"GEMINI_API_KEYS":       "AIzaSy" + strings.Repeat("A", 33),
		"SKIP_CHECK_API_KEY":    "true",
		"ENABLE_STORAGE":        "false",
		"STORAGE_DIR":           t.TempDir(),
		"RANDOM_STRING":         "false",
		"SEARCH_MODE":           "false",
		"ENABLE_VERTEX":         "false",
		"ENABLE_VERTEX_EXPRESS": "false",
		"SAFETY_MODE":           "default",
	} {
		t.Setenv(k, v)
	}
	config.Set(config.Load())
	gemini.BaseURL = upstream.URL
	gemini.SetAvailableModels(nil)

	a := New()
	if !a.SkipKeyCheck {
		t.Fatal("SKIP_CHECK_API_KEY=true 时应跳过密钥检查")
	}
	first, pending := a.ProbeKeys(context.Background())
	if first == "" || len(pending) != 0 {
		t.Fatalf("first = %q, pending = %v", first, pending)
	}
	got := gemini.GetAvailableModels()
	want := []string{"gemini-2.5-flash", "gemini-2.5-pro"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("可用模型 = %v, want %v", got, want)
	}
}
