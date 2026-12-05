// stats_test.go 覆盖 stats.py 的聚合端点、summary 白名单与 /logs 分页。
package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// getEndpoint 发起一次 GET 请求（绕过 tokenProtected，直接测处理器）。
func getEndpoint(t *testing.T, fn http.HandlerFunc, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := newRecorder()
	fn(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestLogsFeedPagination(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.LogRetentionHours = 24 })
	h := newTestHandler()

	for _, msg := range []string{"分页测试-1", "分页测试-2", "分页测试-3"} {
		logging.Default.Log(context.Background(), logging.Info, msg)
	}

	rec := getEndpoint(t, h.handleLogs, "/api/logs?after=0")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	payload := decodeJSON(t, rec)
	for _, key := range []string{"instance_id", "cursor", "gap", "capacity", "oldest_timestamp", "retention_hours", "logs"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("缺少字段 %q: %v", key, payload)
		}
	}
	cursor := int64(payload["cursor"].(float64))
	if cursor <= 0 {
		t.Fatalf("cursor = %d", cursor)
	}
	allLogs, _ := payload["logs"].([]any)
	if len(allLogs) == 0 {
		t.Fatal("logs 不应为空")
	}
	if payload["gap"] != false {
		t.Fatalf("after=0 时 gap 应为 false，实际 %v", payload["gap"])
	}

	// 用当前游标再取：没有新日志。
	rec = getEndpoint(t, h.handleLogs, "/api/logs?after="+itoa(cursor))
	payload = decodeJSON(t, rec)
	if logs, _ := payload["logs"].([]any); len(logs) != 0 {
		t.Fatalf("after=cursor 应返回空，实际 %d 条", len(logs))
	}

	// 新增一条后，从旧游标只能看到这一条。
	logging.Default.Log(context.Background(), logging.Info, "分页测试-4")
	rec = getEndpoint(t, h.handleLogs, "/api/logs?after="+itoa(cursor))
	payload = decodeJSON(t, rec)
	logs, _ := payload["logs"].([]any)
	if len(logs) != 1 {
		t.Fatalf("新增后应返回 1 条，实际 %d", len(logs))
	}
	entry, _ := logs[0].(map[string]any)
	if entry["message"] != "分页测试-4" {
		t.Fatalf("message = %v", entry["message"])
	}

	// 非法 after：FastAPI 形状的 422。
	rec = getEndpoint(t, h.handleLogs, "/api/logs?after=abc")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("非法 after status = %d, want 422", rec.Code)
	}
	rec = getEndpoint(t, h.handleLogs, "/api/logs?after=-1")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("负数 after status = %d, want 422", rec.Code)
	}
}

func TestDashboardDataSummary(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.MaxRetryNum = 3
		s.DebugMode = false
	})
	h := newTestHandler()
	h.keys().SetKeys([]string{"key-a"})

	rec := getEndpoint(t, h.handleDashboardData, "/api/dashboard-data?summary=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)

	for key := range payload {
		if !summaryFields[key] {
			t.Fatalf("summary 返回了未列入白名单的字段 %q", key)
		}
	}
	if _, ok := payload["monitor"]; ok {
		t.Fatal("summary 不应包含 monitor")
	}
	if _, ok := payload["logs"]; ok {
		t.Fatal("summary 不应包含 logs")
	}
	if payload["key_count"] != float64(1) {
		t.Fatalf("key_count = %v", payload["key_count"])
	}
}

func TestDashboardDataFull(t *testing.T) {
	testSettings(t, func(s *config.Settings) {
		s.MaxRetryNum = 3
		s.EnableVertex = true
		s.PvpKey = "key#123456"
	})
	h := newTestHandler()
	key := "AIzaSyDummyKeyForTestingOnly_1234567890"
	h.keys().SetKeys([]string{key})
	h.keys().RecordBlock(key, http.StatusUnauthorized, "上游返回 401")

	rec := getEndpoint(t, h.handleDashboardData, "/api/dashboard-data")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)

	for _, key := range []string{"monitor", "logs", "api_key_stats", "available_models",
		"calls_time_series", "tokens_time_series", "stats_period_started_at", "current_time",
		"disabled_key_count", "cache_entries", "active_count", "debug_capture_count"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("缺少字段 %q", key)
		}
	}
	if payload["disabled_key_count"] != float64(1) {
		t.Fatalf("disabled_key_count = %v", payload["disabled_key_count"])
	}
	if payload["enable_vertex"] != true {
		t.Fatalf("enable_vertex = %v", payload["enable_vertex"])
	}
	if payload["pvp_key"] != "key#123456" {
		t.Fatalf("pvp_key = %v", payload["pvp_key"])
	}

	statsList, _ := payload["api_key_stats"].([]any)
	if len(statsList) != 1 {
		t.Fatalf("api_key_stats 条数 = %d", len(statsList))
	}
	entry, _ := statsList[0].(map[string]any)
	if entry["disabled"] != true {
		t.Fatalf("disabled = %v", entry["disabled"])
	}
	if entry["disabled_status"] != float64(http.StatusUnauthorized) {
		t.Fatalf("disabled_status = %v", entry["disabled_status"])
	}
	if entry["disabled_reason"] != "上游返回 401" {
		t.Fatalf("disabled_reason = %v", entry["disabled_reason"])
	}
	if entry["api_key"] != redact.KeyID(key) {
		t.Fatalf("api_key = %v, want %v", entry["api_key"], redact.KeyID(key))
	}
	for _, field := range []string{"calls_24h", "total_tokens", "limit", "usage_percent", "model_stats"} {
		if _, ok := entry[field]; !ok {
			t.Fatalf("api_key_stats 缺少字段 %q", field)
		}
	}
}

func TestRuntimeData(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	h := newTestHandler()

	rec := getEndpoint(t, h.handleRuntimeData, "/api/runtime-data")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	payload := decodeJSON(t, rec)
	for _, key := range []string{"instance_id", "scope", "active_count", "requests", "cursor"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("runtime-data 缺少字段 %q: %v", key, payload)
		}
	}

	rec = getEndpoint(t, h.handleRuntimeData, "/api/runtime-data?after=oops")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("非法 after status = %d, want 422", rec.Code)
	}
}

func TestResetStatsAndClearLogs(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	h := newTestHandler()

	rec := callBody(t, h.handleResetStats, h, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	payload := decodeJSON(t, rec)
	if payload["message"] != "API调用统计数据已重置" {
		t.Fatalf("message = %v", payload["message"])
	}

	logging.Default.Log(context.Background(), logging.Info, "待清空")
	rec = callBody(t, h.handleClearLogs, h, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	payload = decodeJSON(t, rec)
	if payload["message"] != "运行日志已清空" {
		t.Fatalf("message = %v", payload["message"])
	}
}
