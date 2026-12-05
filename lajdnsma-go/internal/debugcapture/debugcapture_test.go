package debugcapture

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
)

// 本文件覆盖调试抓包的对外语义：请求 ID 校验、文件名清洗、仓库的保存/限额驱逐/读取/删除，
// 以及 SSE 负载聚合与 TXT 导出。逐项对照 Python 的
// app/observability/debug_capture/{store,serializer,txt_exporter}.py。

func withCaptureConfig(t *testing.T, mutate func(s *config.Settings)) {
	t.Helper()
	saved := config.Get()
	s := saved.Clone()
	mutate(s)
	config.Set(s)
	t.Cleanup(func() { config.Set(saved) })
}

func TestIsValidRequestID(t *testing.T) {
	// Python 的正则是 ^[A-Za-z0-9_-]{1,64}$（比“12 位小写十六进制”宽松得多）。
	valid := []string{"0123456789ab", "ffffffffffff", "000000000000", "0123456789ABC", "a-b_c", strings.Repeat("a", 64)}
	for _, id := range valid {
		if !IsValidRequestID(id) {
			t.Fatalf("IsValidRequestID(%q) = false，应为 true", id)
		}
	}
	invalid := []string{"", "../etc/passwd", strings.Repeat("a", 65), "abc.def", "0123 456789ab", "0123456789ab\n"}
	for _, id := range invalid {
		if IsValidRequestID(id) {
			t.Fatalf("IsValidRequestID(%q) = true，应为 false", id)
		}
	}
}

func TestSanitizeFilenameSegment(t *testing.T) {
	cases := []struct{ in, fallback, want string }{
		{"gemini-2.5-flash", "", "gemini-2.5-flash"},
		{"../../etc/passwd", "", "etc_passwd"},
		{"a/b\\c:d", "", "a_b_c_d"},
		{"   ", "fallback", "fallback"},
		{"", "", "unknown"},
	}
	for _, tc := range cases {
		if got := SanitizeFilenameSegment(tc.in, tc.fallback); got != tc.want {
			t.Fatalf("SanitizeFilenameSegment(%q, %q) = %q, want %q", tc.in, tc.fallback, got, tc.want)
		}
	}
}

func TestStoreSaveLoadDelete(t *testing.T) {
	dir := t.TempDir()
	withCaptureConfig(t, func(s *config.Settings) {
		s.DebugMode = true
		s.DebugCaptureDir = dir
		s.DebugMaxRecords = 10
	})

	store := NewStore()
	if store.Save("aaaaaaaaaaaa", map[string]any{"request_id": "aaaaaaaaaaaa", "path": "/v1/chat/completions"}, map[string]any{"path": "/v1/chat/completions", "created_at": "2026-01-01T00:00:00.000+00:00"}) != true {
		t.Fatal("Save 应成功")
	}
	if !store.Save("bbbbbbbbbbbb", map[string]any{"request_id": "bbbbbbbbbbbb"}, map[string]any{"path": "/v1/responses"}) {
		t.Fatal("第二次 Save 应成功")
	}
	if got := store.Count(); got != 2 {
		t.Fatalf("Count = %d, want 2", got)
	}
	if !store.HasRecord("aaaaaaaaaaaa") || !store.HasRecord("bbbbbbbbbbbb") {
		t.Fatal("HasRecord 应命中两条记录")
	}
	if got := store.TotalBytes(); got <= 0 {
		t.Fatalf("TotalBytes = %d, want > 0", got)
	}

	meta := store.ListMetadata()
	records, _ := meta["records"].([]map[string]any)
	if len(records) != 2 {
		t.Fatalf("ListMetadata records = %d, want 2", len(records))
	}
	// 索引最新在前（与 Python 的 insert(0) 一致）。
	if records[0]["request_id"] != "bbbbbbbbbbbb" || records[1]["request_id"] != "aaaaaaaaaaaa" {
		t.Fatalf("records 顺序 = %v/%v", records[0]["request_id"], records[1]["request_id"])
	}

	raw, ok := store.readRecord("aaaaaaaaaaaa")
	if !ok || !strings.Contains(string(raw), "/v1/chat/completions") {
		t.Fatalf("readRecord = %q ok=%v", string(raw), ok)
	}
	path, gotMeta, ok := store.GetRecordFile("aaaaaaaaaaaa")
	if !ok || !strings.HasSuffix(path, "aaaaaaaaaaaa.json") {
		t.Fatalf("GetRecordFile = %q ok=%v", path, ok)
	}
	if gotMeta["path"] != "/v1/chat/completions" {
		t.Fatalf("GetRecordFile meta = %+v", gotMeta)
	}

	if got := store.DeleteFromStore([]string{"aaaaaaaaaaaa", "missing00000"}); got != 1 {
		t.Fatalf("DeleteFromStore = %d, want 1", got)
	}
	if store.HasRecord("aaaaaaaaaaaa") || !store.HasRecord("bbbbbbbbbbbb") {
		t.Fatal("删除后记录状态不对")
	}
	if got := store.Clear(); got != 1 {
		t.Fatalf("Clear = %d, want 1", got)
	}
	if got := store.Count(); got != 0 {
		t.Fatalf("Clear 后 Count = %d", got)
	}
}

func TestStoreEvictsOldestBeyondMaxRecords(t *testing.T) {
	dir := t.TempDir()
	withCaptureConfig(t, func(s *config.Settings) {
		s.DebugMode = true
		s.DebugCaptureDir = dir
		s.DebugMaxRecords = 2
	})
	store := NewStore()
	ids := []string{"111111111111", "222222222222", "333333333333"}
	for _, id := range ids {
		if !store.Save(id, map[string]any{"request_id": id}, map[string]any{"path": "/v1/messages"}) {
			t.Fatalf("Save(%s) 失败", id)
		}
	}
	if got := store.Count(); got != 2 {
		t.Fatalf("Count = %d, want 2（超出 DEBUG_MAX_RECORDS 应驱逐最旧）", got)
	}
	if store.HasRecord("111111111111") {
		t.Fatal("最旧记录应被驱逐")
	}
	if !store.HasRecord("222222222222") || !store.HasRecord("333333333333") {
		t.Fatal("新记录应保留")
	}
	// 索引文件持久化：新仓库从磁盘恢复同样两条。
	reloaded := NewStore()
	if got := reloaded.Count(); got != 2 {
		t.Fatalf("重新加载后 Count = %d, want 2", got)
	}
}

func TestAssembleSSEText(t *testing.T) {
	raw := strings.Join([]string{
		`data: {"candidates":[{"content":{"parts":[{"text":"你好"}]}}]}`,
		``,
		`data: {"candidates":[{"content":{"parts":[{"text":"，世界"}]},"finishReason":"STOP"}]}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")
	assembled := AssembleSSEText(raw)
	if assembled == nil {
		t.Fatal("AssembleSSEText 返回 nil")
	}
	if got := get(assembled, "text"); got != "你好，世界" {
		t.Fatalf("聚合正文 = %v", got)
	}
	if got := get(assembled, "finish_reason"); got != "STOP" {
		t.Fatalf("聚合结束原因 = %v", got)
	}
}

func TestFormatRecordAsTxt(t *testing.T) {
	dir := t.TempDir()
	withCaptureConfig(t, func(s *config.Settings) {
		s.DebugMode = true
		s.DebugCaptureDir = dir
	})
	store := NewStore()
	doc := map[string]any{
		"summary": map[string]any{
			"request_id":      "cccccccccccc",
			"captured_at":     "2026-01-01T00:00:00.000+00:00",
			"method":          "POST",
			"path":            "/v1/chat/completions",
			"protocol":        "openai",
			"backend":         "AI Studio",
			"source":          "上游",
			"requested_model": "gemini-2.5-flash",
			"model":           "gemini-2.5-flash",
			"outcome":         "成功",
			"status_code":     200,
		},
		"client_request":  map[string]any{"body": map[string]any{"model": "gemini-2.5-flash", "stream": false}},
		"client_response": map[string]any{"status": 200, "media_type": "application/json"},
		"model_response":  map[string]any{"text": "你好，世界"},
	}
	if !store.Save("cccccccccccc", doc, map[string]any{"path": "/v1/chat/completions", "created_at": doc["created_at"]}) {
		t.Fatal("Save 失败")
	}
	path, _, ok := store.GetRecordFile("cccccccccccc")
	if !ok {
		t.Fatal("GetRecordFile 失败")
	}
	txt, err := FormatRecordAsTxt(path)
	if err != nil {
		t.Fatalf("FormatRecordAsTxt: %v", err)
	}
	for _, want := range []string{"cccccccccccc", "/v1/chat/completions", "gemini-2.5-flash"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("TXT 导出缺少 %q：\n%s", want, txt)
		}
	}
	// 字节版本与文件版本一致。
	raw, _ := store.readRecord("cccccccccccc")
	if fromBytes, err := FormatRecordBytesAsTxt(raw); err != nil || fromBytes != txt {
		t.Fatalf("FormatRecordBytesAsTxt 不一致: %v", err)
	}
}

func TestStoreLoadsIndexFromFallbackDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TMPDIR", root)
	t.Setenv("TMP", root)
	t.Setenv("TEMP", root)
	withCaptureConfig(t, func(s *config.Settings) {
		s.DebugCaptureDir = FallbackCaptureDir()
		s.DebugMaxRecords = 10
	})
	const id = "aaaaaaaaaaaa"
	store := NewStore()
	if !store.Save(id, map[string]any{"text": "first capture"}, nil) {
		t.Fatal("could not write the first capture")
	}

	desired := filepath.Join(root, "regular-file")
	if err := os.WriteFile(desired, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	config.Update(func(s *config.Settings) { s.DebugCaptureDir = desired })

	restarted := NewStore()
	if restarted.Count() != 1 || !restarted.HasRecord(id) {
		t.Fatal("fallback index was lost after restart")
	}
	if !restarted.Save(id, map[string]any{"text": strings.Repeat("x", 256)}, nil) {
		t.Fatal("could not replace the first capture")
	}
	info, err := os.Stat(recordPath(FallbackCaptureDir(), id))
	if err != nil {
		t.Fatal(err)
	}
	if restarted.Count() != 1 || restarted.TotalBytes() != info.Size() {
		t.Fatalf("after replacement: count=%d, bytes=%d want 1, %d",
			restarted.Count(), restarted.TotalBytes(), info.Size())
	}
	if got := restarted.DeleteFromStore([]string{id, id}); got != 1 ||
		restarted.Count() != 0 || restarted.TotalBytes() != 0 {
		t.Fatalf("after deletion: deleted=%d, count=%d, bytes=%d",
			got, restarted.Count(), restarted.TotalBytes())
	}
}

func TestStoreKeepsQuotaEntryWhenDeletionFails(t *testing.T) {
	dir := t.TempDir()
	withCaptureConfig(t, func(s *config.Settings) { s.DebugCaptureDir = dir })
	const id = "aaaaaaaaaaaa"
	store := NewStore()
	if !store.Save(id, map[string]any{"text": "saved capture"}, nil) {
		t.Fatal("could not save capture")
	}
	before := store.TotalBytes()
	path := recordPath(dir, id)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "retained"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if deleted := store.DeleteFromStore([]string{id}); deleted != 0 ||
		store.Count() != 1 || store.TotalBytes() != before {
		t.Fatalf("failed deletion changed the index: deleted=%d, count=%d, bytes=%d",
			deleted, store.Count(), store.TotalBytes())
	}
}
