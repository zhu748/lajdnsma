// api_keys_test.go 覆盖 api_keys.py 的密钥标识解析、导出/清除与启用。
package dashboard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/redact"
)

// callBody 直接调用写接口处理器（绕过 RequireBodyPassword）。
func callBody(t *testing.T, fn bodyEndpoint, h *Handler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	rec := newRecorder()
	req := reqWithJSONBody(t, body)
	if err := fn(rec, req, body); err != nil {
		writeAPIFailure(rec, err)
	}
	return rec
}

func TestResolveKeyByID(t *testing.T) {
	key := "AIzaSyDummyKeyForTestingOnly_1234567890"
	other := "AIzaSyOtherKeyForTestingOnly_0987654321"
	h := newTestHandler()
	h.keys().SetKeys([]string{key, other})

	decimal := redact.KeyID(key) // key#123456
	hexForm := fmt.Sprintf("%06x", redact.KeyHash(key))
	bareDecimal := decimal[len("key#"):]

	tests := []struct {
		name    string
		keyID   string
		wantKey string
		wantOK  bool
	}{
		{name: "带前缀十进制", keyID: decimal, wantKey: key, wantOK: true},
		{name: "裸十进制", keyID: bareDecimal, wantKey: key, wantOK: true},
		{name: "十六进制", keyID: hexForm, wantKey: key, wantOK: true},
		{name: "大写前缀", keyID: "KEY#" + bareDecimal, wantKey: key, wantOK: true},
		{name: "前后空白", keyID: "  " + decimal + "  ", wantKey: key, wantOK: true},
		{name: "未知标识", keyID: "key#999999", wantOK: false},
		{name: "非数字", keyID: "key#zzz", wantOK: false},
		{name: "空字符串", keyID: "", wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := h.resolveKeyByID(tc.keyID)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (got %q)", ok, tc.wantOK, got)
			}
			if tc.wantOK && got != tc.wantKey {
				t.Fatalf("key = %q, want %q", got, tc.wantKey)
			}
		})
	}
}

func TestAPIKeyDetail(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	key := "AIzaSyDummyKeyForTestingOnly_1234567890"
	h := newTestHandler()
	h.keys().SetKeys([]string{key})

	rec := callBody(t, h.handleAPIKeyDetail, h, map[string]any{"key_id": redact.KeyID(key)})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["status"] != "success" || payload["key"] != key {
		t.Fatalf("payload = %v", payload)
	}
	if payload["key_id"] != redact.KeyID(key) {
		t.Fatalf("key_id = %v", payload["key_id"])
	}

	rec = callBody(t, h.handleAPIKeyDetail, h, map[string]any{"key_id": ""})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("空 key_id status = %d, want 422", rec.Code)
	}
	if got := detailOf(t, rec); got != "缺少密钥标识 key_id" {
		t.Fatalf("detail = %q", got)
	}

	rec = callBody(t, h.handleAPIKeyDetail, h, map[string]any{"key_id": "key#999999"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("未知 key_id status = %d, want 404", rec.Code)
	}
	if got := detailOf(t, rec); got != "未找到该密钥，可能已被移除或服务已重启，请刷新面板后重试" {
		t.Fatalf("detail = %q", got)
	}
}

func TestAPIKeyEnable(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	key := "AIzaSyDummyKeyForTestingOnly_1234567890"
	h := newTestHandler()
	h.keys().SetKeys([]string{key})
	h.keys().RecordBlock(key, http.StatusUnauthorized, "上游返回 401")

	other := "another-key-for-enabling-test"
	h.keys().RecordFailureKind(key, "dead")
	h.keys().RecordFailureKind(other, "quota")

	if !h.keys().IsBlocked(key) {
		t.Fatal("前置条件：密钥应处于禁用状态")
	}

	rec := callBody(t, h.handleAPIKeyEnable, h, map[string]any{"key_id": redact.KeyID(key)})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["status"] != "success" {
		t.Fatalf("payload = %v", payload)
	}
	if payload["was_disabled"] != true {
		t.Fatalf("was_disabled = %v, want true", payload["was_disabled"])
	}
	if h.keys().IsBlocked(key) {
		t.Fatal("启用后密钥不应再被禁用")
	}

	if h.keys().FailureKind(key) != "transient" || h.keys().FailureKind(other) != "quota" {
		t.Fatal("only the chosen key's failure state should be reset")
	}

	// 再次启用：was_disabled 为 false。
	rec = callBody(t, h.handleAPIKeyEnable, h, map[string]any{"key_id": redact.KeyID(key)})
	payload = decodeJSON(t, rec)
	if payload["was_disabled"] != false {
		t.Fatalf("第二次 was_disabled = %v, want false", payload["was_disabled"])
	}
}

func TestExportValidAPIKeys(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	h := newTestHandler()

	rec := callBody(t, h.handleExportValidAPIKeys, h, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	payload := decodeJSON(t, rec)
	if payload["message"] != "当前没有有效的API密钥" {
		t.Fatalf("message = %v", payload["message"])
	}
	if keys, ok := payload["keys"].([]any); !ok || len(keys) != 0 {
		t.Fatalf("keys = %v", payload["keys"])
	}

	h.keys().SetKeys([]string{"key-a", "key-b"})
	rec = callBody(t, h.handleExportValidAPIKeys, h, map[string]any{})
	payload = decodeJSON(t, rec)
	if payload["message"] != "成功获取 2 个有效API密钥" {
		t.Fatalf("message = %v", payload["message"])
	}
	if payload["count"] != float64(2) {
		t.Fatalf("count = %v", payload["count"])
	}
	keys, _ := payload["keys"].([]any)
	if len(keys) != 2 || keys[0] != "key-a" || keys[1] != "key-b" {
		t.Fatalf("keys = %v", keys)
	}
}

func TestClearInvalidAPIKeys(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.InvalidAPIKeys = "" })
	h := newTestHandler()

	rec := callBody(t, h.handleClearInvalidAPIKeys, h, map[string]any{})
	payload := decodeJSON(t, rec)
	if payload["message"] != "没有失效的API密钥需要清除" {
		t.Fatalf("message = %v", payload["message"])
	}

	testSettings(t, func(s *config.Settings) { s.InvalidAPIKeys = "bad-1,bad-2" })
	rec = callBody(t, h.handleClearInvalidAPIKeys, h, map[string]any{})
	payload = decodeJSON(t, rec)
	if payload["message"] != "已成功清除 2 个失效的API密钥" {
		t.Fatalf("message = %v", payload["message"])
	}
	if config.Get().InvalidAPIKeys != "" {
		t.Fatalf("InvalidAPIKeys = %q, want 空", config.Get().InvalidAPIKeys)
	}
}

func TestTestAPIKeysConflict(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.InvalidAPIKeys = "" })
	h := newTestHandler()
	h.progress.update(func(p *testProgressSnapshot) { p.IsRunning = true })

	rec := callBody(t, h.handleTestAPIKeys, h, map[string]any{})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if got := detailOf(t, rec); got != "已有API密钥检测正在进行中" {
		t.Fatalf("detail = %q", got)
	}
}

func TestTestAPIKeysStartsWithEmptyPool(t *testing.T) {
	testSettings(t, func(s *config.Settings) { s.InvalidAPIKeys = "" })
	h := newTestHandler()

	rec := callBody(t, h.handleTestAPIKeys, h, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (body=%s)", rec.Code, rec.Body.String())
	}
	payload := decodeJSON(t, rec)
	if payload["message"] != "API密钥检测已启动，将同时检测有效密钥和无效密钥" {
		t.Fatalf("message = %v", payload["message"])
	}

	// 进度端点返回固定字段。
	progressRec := newRecorder()
	h.handleTestAPIKeysProgress(progressRec, reqWithJSONBody(t, map[string]any{}))
	progress := decodeJSON(t, progressRec)
	for _, key := range []string{"is_running", "completed", "total", "valid", "invalid", "is_completed"} {
		if _, ok := progress[key]; !ok {
			t.Fatalf("进度缺少字段 %q: %v", key, progress)
		}
	}

	// 等待后台任务收尾，避免测试间互相影响。
	waitForProgressIdle(t, h)
}

func TestKeyDetectionPreservesUnverifiedState(t *testing.T) {
	const limited, denied, retrying, recovered, blocked = "limited-key", "denied-key", "retrying-key", "recovered-key", "blocked-key"
	const invalidKey, badRequest = "invalid-key", "bad-request-key"
	testSettings(t, func(s *config.Settings) {
		s.InvalidAPIKeys = retrying + "," + recovered
		s.DisabledAPIKeys = ""
	})
	withModels(t, "gemini-2.5-flash")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Goog-Api-Key") {
		case limited:
			w.WriteHeader(http.StatusTooManyRequests)
		case retrying:
			w.WriteHeader(http.StatusServiceUnavailable)
		case denied:
			w.WriteHeader(http.StatusUnauthorized)
		case invalidKey:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`)
		case badRequest:
			w.WriteHeader(http.StatusBadRequest)
		case recovered, blocked:
			w.WriteHeader(http.StatusOK)
		default:
			t.Error("unexpected key probe")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	baseURL, jitter := gemini.BaseURL, probeJitter
	gemini.BaseURL = upstream.URL
	probeJitter = func() time.Duration { return 0 }
	t.Cleanup(func() { gemini.BaseURL, probeJitter = baseURL, jitter })

	h := newTestHandler()
	h.keys().SetKeys([]string{limited, denied, blocked, invalidKey, badRequest})
	h.keys().MarkFailure(limited, http.StatusTooManyRequests, nil, "")
	h.keys().RecordBlock(blocked, http.StatusForbidden, "generation denied")
	rec := callBody(t, h.handleTestAPIKeys, h, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("start probe returned HTTP %d", rec.Code)
	}
	waitForProgressIdle(t, h)

	if keys := h.keys().Keys(); !slices.Equal(keys, []string{limited, blocked, badRequest, recovered}) {
		t.Fatal("detection removed an unverified key or failed to apply a definitive result")
	}
	if invalid := config.Get().InvalidAPIKeys; invalid != retrying+","+denied+","+invalidKey {
		t.Fatal("detection lost an unverified invalid key or failed to update invalid keys")
	}
	if !h.keys().IsCooledDown(limited) || !h.keys().IsBlocked(blocked) {
		t.Fatal("detection cleared existing upstream quota or permission state")
	}
	progress := h.progress.snapshot()
	if !progress.IsCompleted || progress.Completed != 7 || progress.Valid != 2 || progress.Invalid != 2 || progress.Unverified != 3 {
		t.Fatalf("unexpected progress: %+v", progress)
	}
}

// waitForProgressIdle 等待检测结束（空池时几乎立刻完成）。
func waitForProgressIdle(t *testing.T, h *Handler) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if !h.progress.snapshot().IsRunning {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("等待密钥检测结束超时")
}

// TestDebugValidation 覆盖 debug.py 的入参校验（不触碰真实抓包存储）。
func TestDebugValidation(t *testing.T) {
	testSettings(t, func(s *config.Settings) {})
	h := newTestHandler()

	// 非法 request_id：400。
	rec := newRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/debug/records/../download?format=json", nil)
	req.SetPathValue("request_id", "../etc")
	h.handleDebugRecordDownload(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 request_id status = %d, want 400 (body=%s)", rec.Code, rec.Body.String())
	}
	if got := detailOf(t, rec); got != "无效的请求编号" {
		t.Fatalf("detail = %q", got)
	}

	// 合法但不存在：404。
	rec = newRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/debug/records/x/download?format=json", nil)
	req.SetPathValue("request_id", "20260101-000000-abcdef")
	h.handleDebugRecordDownload(rec, req)
	if rec.Code != http.StatusNotFound && rec.Code != http.StatusBadRequest {
		t.Fatalf("未知记录 status = %d (body=%s)", rec.Code, rec.Body.String())
	}

	// 删除接口：格式合法但不存在的 id → 404；带路径分隔符的非法 id → 400。
	rec = callBody(t, h.handleDebugDelete, h, map[string]any{"request_id": "notexist"})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delete 未知 id status = %d, want 404", rec.Code)
	}
	rec = callBody(t, h.handleDebugDelete, h, map[string]any{"request_id": "bad/id"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("delete 非法 id status = %d, want 400", rec.Code)
	}

	// 导出格式非法 → 422。
	rec = newRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/debug/download-all?format=zip", nil)
	h.handleDebugDownloadAll(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("非法 format status = %d, want 422", rec.Code)
	}
}
