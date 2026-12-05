package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func TestProbeKeysRejectsAllFailedKeys(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(upstream.Close)
	set := gemini.BaseURL
	gemini.BaseURL = upstream.URL
	t.Cleanup(func() { gemini.BaseURL = set })

	key := "AIzaSy" + strings.Repeat("X", 33)
	t.Setenv("SKIP_CHECK_API_KEY", "false")
	t.Setenv("GEMINI_API_KEYS", key)
	t.Setenv("INVALID_API_KEYS", "")
	t.Setenv("ENABLE_STORAGE", "false")
	a := New()
	first, pending := a.ProbeKeys(t.Context())
	if first != "" || len(pending) != 0 || a.Keys.Len() != 0 {
		t.Fatal("探测失败的密钥不应进入轮换")
	}
	if config.Get().InvalidAPIKeys != key {
		t.Fatal("启动失败的密钥应能在面板重新检测")
	}
}

func TestApplicationPersistsKeyBlocksAcrossRestart(t *testing.T) {
	t.Setenv("ENABLE_STORAGE", "true")
	t.Setenv("STORAGE_DIR", t.TempDir())
	t.Setenv("DISABLED_API_KEYS", "")
	key := "AIzaSy" + strings.Repeat("Y", 33)
	New().Keys.RecordBlock(key, http.StatusForbidden, "denied")

	restarted := New()
	block, blocked := restarted.Keys.GetBlock(key)
	if !blocked || block.Status != http.StatusForbidden {
		t.Fatalf("重启后首次查询未读到禁用登记: %+v", block)
	}
	if strings.Contains(config.Get().DisabledAPIKeys, key) {
		t.Fatal("禁用登记不应存储密钥明文")
	}
}

func TestProbeKeysFindsCatalogWhenFirstKeyFails(t *testing.T) {
	badKey := "AIzaSy" + strings.Repeat("X", 33)
	goodKey := "AIzaSy" + strings.Repeat("Y", 33)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Goog-Api-Key") != goodKey {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-3-pro"}]}`))
	}))
	t.Cleanup(upstream.Close)
	baseURL := gemini.BaseURL
	gemini.BaseURL = upstream.URL
	t.Cleanup(func() { gemini.BaseURL = baseURL })
	gemini.SetAvailableModels(nil)
	t.Setenv("ENABLE_STORAGE", "false")
	t.Setenv("SKIP_CHECK_API_KEY", "true")
	t.Setenv("GEMINI_API_KEYS", badKey+","+goodKey)
	t.Setenv("DISABLED_API_KEYS", "")

	app := New()
	key, pending := app.ProbeKeys(t.Context())
	models := gemini.GetAvailableModels()
	if key != goodKey || len(pending) != 0 || !strings.Contains(strings.Join(models, ","), "gemini-3-pro") {
		t.Fatalf("startup fallback failed: selected valid key=%t, models=%v", key == goodKey, models)
	}
}

func TestProbeKeysSkipsEmptyCatalog(t *testing.T) {
	firstKey := "AIzaSy" + strings.Repeat("X", 33)
	secondKey := "AIzaSy" + strings.Repeat("Y", 33)
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("X-Goog-Api-Key") == firstKey {
			_, _ = w.Write([]byte(`{"models":[]}`))
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-3-pro"}]}`))
	}))
	t.Cleanup(upstream.Close)
	oldBase, oldModels, oldSettings, oldExtra := gemini.BaseURL, gemini.GetAvailableModels(), config.Get(), gemini.ExtraModels
	t.Cleanup(func() {
		gemini.BaseURL = oldBase
		gemini.ExtraModels = oldExtra
		config.Set(oldSettings)
		gemini.SetAvailableModels(oldModels)
	})
	gemini.BaseURL = upstream.URL
	gemini.ExtraModels = nil
	gemini.SetAvailableModels(nil)
	t.Setenv("ENABLE_STORAGE", "false")
	t.Setenv("SKIP_CHECK_API_KEY", "true")
	t.Setenv("GEMINI_API_KEYS", firstKey+","+secondKey)
	t.Setenv("INVALID_API_KEYS", "")
	t.Setenv("DISABLED_API_KEYS", "")
	t.Setenv("SEARCH_MODE", "false")

	application := New()
	selected, pending := application.ProbeKeys(t.Context())
	if selected != secondKey || len(pending) != 0 || requests.Load() != 2 {
		t.Fatalf("empty catalog blocked fallback: selected second key = %t, pending = %d, requests = %d", selected == secondKey, len(pending), requests.Load())
	}
	if got := strings.Join(gemini.GetAvailableModels(), ","); got != "gemini-3-pro" {
		t.Fatalf("models = %s", got)
	}
}

func TestWaitBackgroundCancelsDeferredProbe(t *testing.T) {
	started := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	t.Cleanup(upstream.Close)
	oldBase, oldSettings := gemini.BaseURL, config.Get()
	t.Cleanup(func() {
		gemini.BaseURL = oldBase
		config.Set(oldSettings)
	})
	gemini.BaseURL = upstream.URL
	t.Setenv("ENABLE_STORAGE", "false")
	t.Setenv("SKIP_CHECK_API_KEY", "false")
	t.Setenv("GEMINI_API_KEYS", "")
	application := New()
	application.Keys.SetKeys(nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	application.StartBackground(ctx)
	application.StartDeferredKeyCheck(ctx, []string{"synthetic-pending"})
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("deferred probe did not start")
	}
	canceled, cancelWait := context.WithCancel(t.Context())
	cancelWait()
	if err := application.WaitBackground(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting before shutdown returned %v", err)
	}

	cancel()
	shutdown, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	if err := application.WaitBackground(shutdown); err != nil {
		t.Fatal(err)
	}
	if application.Keys.Len() != 0 {
		t.Error("canceled probe changed the key pool")
	}
}

func TestProbeKeysRecoversAfterTemporaryUpstreamFailure(t *testing.T) {
	key := "AIzaSy" + strings.Repeat("Z", 33)
	var healthy atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-flash"}]}`))
	}))
	t.Cleanup(upstream.Close)
	baseURL, models := gemini.BaseURL, gemini.GetAvailableModels()
	gemini.BaseURL = upstream.URL
	gemini.SetAvailableModels(nil)
	t.Cleanup(func() {
		gemini.BaseURL = baseURL
		gemini.SetAvailableModels(models)
	})
	t.Setenv("SKIP_CHECK_API_KEY", "false")
	t.Setenv("GEMINI_API_KEYS", key)
	t.Setenv("INVALID_API_KEYS", "")
	t.Setenv("DISABLED_API_KEYS", "")
	t.Setenv("ENABLE_STORAGE", "false")
	a := New()

	first, pending := a.ProbeKeys(t.Context())
	if first != "" || len(pending) != 1 || pending[0] != key || a.Keys.Len() != 1 || config.Get().InvalidAPIKeys != "" {
		t.Fatal("temporary startup failure should leave the key in the pool and queue a recheck")
	}
	healthy.Store(true)
	a.CheckRemainingKeys(t.Context(), pending)
	if got := strings.Join(gemini.GetAvailableModels(), ","); got != "gemini-2.5-flash" {
		t.Fatalf("background check did not recover the model catalog: %q", got)
	}
}

func TestRecoverModelCatalogAfterTemporaryFailure(t *testing.T) {
	var requests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch requests.Add(1) {
		case 1, 3:
			http.Error(w, "temporary", http.StatusServiceUnavailable)
		case 2:
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-3-pro"}]}`))
		default:
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-3-flash"}]}`))
		}
	}))
	t.Cleanup(upstream.Close)
	baseURL := gemini.BaseURL
	models := gemini.GetAvailableModels()
	settings := config.Get()
	t.Cleanup(func() {
		config.Set(settings)
		gemini.BaseURL = baseURL
		gemini.SetAvailableModels(models)
	})
	t.Setenv("ENABLE_STORAGE", "false")
	t.Setenv("SEARCH_MODE", "false")
	gemini.BaseURL = upstream.URL
	gemini.SetAvailableModels(nil)

	a := New()
	a.Keys.AddKeys("catalog-test-key")
	a.recoverModelCatalog(t.Context())
	if len(gemini.GetAvailableModels()) != 0 {
		t.Fatal("503 should leave the catalog empty")
	}
	a.recoverModelCatalog(t.Context())
	if got := gemini.GetAvailableModels(); len(got) == 0 || got[0] != "gemini-3-pro" {
		t.Fatalf("catalog after recovery = %v", got)
	}
	a.recoverModelCatalog(t.Context())
	if requests.Load() != 2 {
		t.Fatalf("healthy catalog made extra requests: %d", requests.Load())
	}
	a.modelCatalogTTL = 0
	a.recoverModelCatalog(t.Context())
	if !gemini.HasAvailableModel("gemini-3-pro", false) {
		t.Fatal("failed refresh replaced the last working catalog")
	}
	a.recoverModelCatalog(t.Context())
	if !gemini.HasAvailableModel("gemini-3-flash", false) || gemini.HasAvailableModel("gemini-3-pro", false) {
		t.Fatalf("stale catalog was not replaced: %v", gemini.GetAvailableModels())
	}
}
