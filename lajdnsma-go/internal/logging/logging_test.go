package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

func newTestManager() (*Manager, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	return NewManager(buf), buf
}

func TestLevelFromString(t *testing.T) {
	tests := []struct {
		in   string
		want Level
	}{
		{in: "debug", want: Debug},
		{in: "DEBUG", want: Debug},
		{in: " info ", want: Info},
		{in: "warning", want: Warning},
		{in: "warn", want: Warning},
		{in: "error", want: Error},
		{in: "critical", want: Critical},
		{in: "", want: Info},
		{in: "nope", want: Info},
	}
	for _, tc := range tests {
		if got := LevelFromString(tc.in); got != tc.want {
			t.Fatalf("LevelFromString(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestTypeLabel(t *testing.T) {
	tests := map[string]string{
		"stream":      "流式",
		"non-stream":  "非流式",
		"fake-stream": "伪流式",
		"switch_key":  "密钥切换",
		"vertex":      "Vertex",
		"other":       "other",
	}
	for in, want := range tests {
		if got := TypeLabel(in); got != want {
			t.Fatalf("TypeLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatEntry(t *testing.T) {
	const createdNS = int64(1767227045000000000) // 2026-01-01T03:04:05Z
	ts := time.Unix(0, createdNS).In(location()).Format("2006-01-02 15:04:05")
	base := func(level, key, rt, model string, status any, msg string) string {
		return "[" + ts + "] [" + level + "] [" + key + "]-" + rt + "-[" + model + "]-" + sprint(status) + ": " + msg
	}

	tests := []struct {
		name  string
		entry Entry
		want  string
	}{
		{
			name: "plain",
			entry: Entry{CreatedNS: createdNS, Level: "INFO", Key: "key1", RequestType: "stream",
				Model: "gemini-2.5-flash", StatusCode: 200, Message: "hello"},
			want: base("信息", "key1", "流式", "gemini-2.5-flash", 200, "hello"),
		},
		{
			name: "nil status",
			entry: Entry{CreatedNS: createdNS, Level: "INFO", Key: "", RequestType: "",
				Model: "", StatusCode: nil, Message: "m"},
			want: base("信息", "", "", "", nil, "m"),
		},
		{
			name: "error detail",
			entry: Entry{CreatedNS: createdNS, Level: "ERROR", Message: "m", StatusCode: 500,
				ErrorMessage: "boom", Fields: map[string]any{"error_message": "boom"}},
			want: base("错误", "", "", "", 500, "m") + "｜错误详情：boom",
		},
		{
			name: "empty error detail suppressed",
			entry: Entry{CreatedNS: createdNS, Level: "ERROR", Message: "m",
				ErrorMessage: "", Fields: map[string]any{"error_message": ""}},
			want: base("错误", "", "", "", nil, "m"),
		},
		{
			name: "request id and path",
			entry: Entry{CreatedNS: createdNS, Level: "INFO", Message: "m",
				Fields: map[string]any{"request_id": "R1", "path": "/v1/chat"}},
			want: base("信息", "", "", "", nil, "m") + "｜请求编号 R1｜路径 /v1/chat",
		},
		{
			name: "request id without path",
			entry: Entry{CreatedNS: createdNS, Level: "INFO", Message: "m",
				Fields: map[string]any{"request_id": "R1"}},
			want: base("信息", "", "", "", nil, "m") + "｜请求编号 R1｜路径 ",
		},
		{
			name: "attempt and reason",
			entry: Entry{CreatedNS: createdNS, Level: "WARNING", Message: "m",
				Fields: map[string]any{"attempt_id": "A1", "reason": "quota"}},
			want: base("警告", "", "", "", nil, "m") + "｜上游尝试 A1｜原因 quota",
		},
		{
			name: "previews",
			entry: Entry{CreatedNS: createdNS, Level: "INFO", Message: "m",
				Fields: map[string]any{"response_preview": map[string]any{"a": 1}, "reasoning_preview": "think"}},
			want: base("信息", "", "", "", nil, "m") + "\n  返回预览：{\"a\":1}\n  思考预览：\"think\"",
		},
		{
			name: "all segments",
			entry: Entry{CreatedNS: createdNS, Level: "CRITICAL", Key: "k", RequestType: "vertex",
				Model: "m1", StatusCode: 429, Message: "msg", ErrorMessage: "e",
				Fields: map[string]any{
					"error_message": "e", "request_id": "R", "path": "/p",
					"attempt_id": "A", "reason": "r", "response_preview": []any{1, 2},
				}},
			want: base("严重错误", "k", "Vertex", "m1", 429, "msg") + "｜错误详情：e｜请求编号 R｜路径 /p｜上游尝试 A｜原因 r\n  返回预览：[1,2]",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatEntry(tc.entry); got != tc.want {
				t.Fatalf("FormatEntry = %q, want %q", got, tc.want)
			}
		})
	}
}

// sprint 复刻 Python 的 "%(status_code)s"：缺省（nil）输出空串而不是 "<nil>"。
func sprint(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func TestLogFieldsEntry(t *testing.T) {
	m, buf := newTestManager()
	e := m.LogFields(Info, "hello", map[string]any{
		"key": "k", "request_type": "stream", "model": "m", "status_code": 200,
	})
	if e.Seq != 1 || e.Level != "INFO" || e.LevelLabel != "信息" {
		t.Fatalf("entry = %#v", e)
	}
	if e.RequestTypeLabel != "流式" || e.Key != "k" || e.Model != "m" {
		t.Fatalf("entry fields = %#v", e)
	}
	if e.CreatedNS <= 0 || e.Timestamp == "" {
		t.Fatalf("timestamp = %q created = %d", e.Timestamp, e.CreatedNS)
	}
	if !strings.HasSuffix(e.Formatted, "[信息] [k]-流式-[m]-200: hello") {
		t.Fatalf("formatted = %q", e.Formatted)
	}
	if got := strings.TrimRight(buf.String(), "\n"); got != e.Formatted {
		t.Fatalf("buffer = %q, want %q", got, e.Formatted)
	}

	e = m.LogFields(Warning, "warn", nil)
	if e.LevelLabel != "警告" || e.Seq != 2 || e.Fields == nil {
		t.Fatalf("second entry = %#v", e)
	}
	e = m.LogFields(Critical, "crit", map[string]any{"status_code": "500"})
	if e.LevelLabel != "严重错误" || e.StatusCode != "500" {
		t.Fatalf("third entry = %#v", e)
	}
}

type fakeReport struct {
	rid, path, model, attempt string
}

func (f fakeReport) LogContext() (string, string, string, string) {
	return f.rid, f.path, f.model, f.attempt
}

func TestLogWithReportContext(t *testing.T) {
	m, _ := newTestManager()
	ctx := WithReport(context.Background(), fakeReport{rid: "R", path: "/p", model: "m", attempt: "A"})

	e := m.Log(ctx, Info, "x")
	for k, want := range map[string]any{"request_id": "R", "path": "/p", "model": "m"} {
		if e.Fields[k] != want {
			t.Fatalf("field %s = %v, want %v", k, e.Fields[k], want)
		}
	}
	if _, ok := e.Fields["attempt_id"]; ok {
		t.Fatalf("attempt_id must not be filled without upstream_attempt_id: %#v", e.Fields)
	}

	e = m.Log(ctx, Info, "x", "upstream_attempt_id", "u1")
	if e.Fields["attempt_id"] != "A" {
		t.Fatalf("attempt_id = %v", e.Fields["attempt_id"])
	}
	if !strings.Contains(e.Formatted, "｜上游尝试 A") {
		t.Fatalf("formatted = %q", e.Formatted)
	}

	e = m.Log(ctx, Info, "x", "request_id", "mine")
	if e.Fields["request_id"] != "mine" {
		t.Fatalf("explicit field must win: %#v", e.Fields)
	}
}

func TestLogRedaction(t *testing.T) {
	m, _ := newTestManager()
	e := m.LogFields(Info, "call with Bearer sk-secret-token failed", map[string]any{
		"error_message": "key AIza123456789012345678901234567890",
	})
	if strings.Contains(e.Message, "sk-secret-token") || !strings.Contains(e.Message, "[已隐藏]") {
		t.Fatalf("message not redacted: %q", e.Message)
	}
	if strings.Contains(e.Formatted, "AIza123456789012345678901234567890") {
		t.Fatalf("formatted not redacted: %q", e.Formatted)
	}
}

func TestGetFeedCursorGapAndCapacity(t *testing.T) {
	m, _ := newTestManager()
	for i := 0; i < 3; i++ {
		m.LogFields(Info, "x", nil)
	}
	feed := m.GetFeed(0, 24)
	if feed.Cursor != 3 || feed.Capacity != FeedCapacity || feed.RetentionHours != 24 {
		t.Fatalf("feed = %#v", feed)
	}
	if len(feed.Logs) != 3 || feed.Gap {
		t.Fatalf("logs = %d gap = %v", len(feed.Logs), feed.Gap)
	}
	// Python: oldest_timestamp 直接复用最早一条日志的 timestamp 字符串。
	if feed.OldestTimestamp == nil || *feed.OldestTimestamp != feed.Logs[0].Timestamp {
		t.Fatalf("oldest = %q want %q", *feed.OldestTimestamp, feed.Logs[0].Timestamp)
	}
	if _, err := time.Parse("2006-01-02 15:04:05", feed.Logs[0].Timestamp); err != nil {
		t.Fatalf("timestamp 格式应与 Python 一致（YYYY-MM-DD HH:MM:SS）：%q", feed.Logs[0].Timestamp)
	}
	if got := m.GetFeed(2, 24); len(got.Logs) != 1 || got.Logs[0].Seq != 3 {
		t.Fatalf("after=2 logs = %#v", got.Logs)
	}
	if got := m.GetFeed(3, 24); len(got.Logs) != 0 || got.Logs == nil {
		t.Fatalf("after=cursor logs = %#v", got.Logs)
	}
	if got := m.GetFeedForInstance(2, "previous-process", 24); len(got.Logs) != 3 || got.Gap {
		t.Fatalf("foreign cursor feed = %#v", got)
	}

	// 清空后 seq 继续增长，旧 cursor 落在窗口之前时标记 gap。
	m.ClearAll("")
	m.LogFields(Info, "y", nil)
	m.LogFields(Info, "y", nil)
	got := m.GetFeed(1, 24)
	if !got.Gap {
		t.Fatalf("expected gap, feed = %#v", got)
	}
	if len(got.Logs) != 2 {
		t.Fatalf("logs = %#v", got.Logs)
	}

	// cursor 比当前 seq 还新（来自旧实例）时从 0 重放。
	stale := m.GetFeed(999, 24)
	if len(stale.Logs) != 2 || stale.Gap {
		t.Fatalf("stale cursor feed = %#v", stale)
	}
}

func TestGetFeedEmpty(t *testing.T) {
	m, _ := newTestManager()
	feed := m.GetFeed(0, 0)
	if feed.OldestTimestamp != nil || feed.Gap || len(feed.Logs) != 0 {
		t.Fatalf("empty feed = %#v", feed)
	}
	if feed.InstanceID != m.InstanceID() || feed.Capacity != FeedCapacity {
		t.Fatalf("feed meta = %#v", feed)
	}
}

func TestPanelAndFeedCapacity(t *testing.T) {
	m, _ := newTestManager()
	m.out = io.Discard
	for i := 0; i < FeedCapacity+5; i++ {
		m.LogFields(Debug, "x", nil)
	}
	if got := len(m.Snapshot()); got != PanelCapacity {
		t.Fatalf("panel len = %d, want %d", got, PanelCapacity)
	}
	feed := m.GetFeed(0, 0)
	if len(feed.Logs) != FeedCapacity {
		t.Fatalf("feed len = %d, want %d", len(feed.Logs), FeedCapacity)
	}
	if feed.Logs[0].Seq != 6 {
		t.Fatalf("oldest seq = %d, want 6", feed.Logs[0].Seq)
	}
	delta := m.GetFeed(feed.Cursor-2, 0)
	if len(delta.Logs) != 2 || delta.Logs[0].Seq != feed.Cursor-1 || delta.Logs[1].Seq != feed.Cursor || delta.OldestSequence != 6 {
		t.Fatalf("wrapped feed delta = %#v", delta)
	}
}

func TestPurgeExpired(t *testing.T) {
	now := time.Now().UnixNano()
	old := now - int64(3*time.Hour)
	m := &Manager{
		out:        io.Discard,
		loc:        time.UTC,
		instanceID: "inst",
		panel:      entryRing{entries: []Entry{{Seq: 1, CreatedNS: old}, {Seq: 2, CreatedNS: now}}},
		feed:       entryRing{entries: []Entry{{Seq: 2, CreatedNS: now}, {Seq: 1, CreatedNS: old}}, start: 1},
	}
	if got := m.PurgeExpired(0); got != 0 {
		t.Fatalf("hours=0 removed %d", got)
	}
	if got := m.PurgeExpired(-1); got != 0 {
		t.Fatalf("negative hours removed %d", got)
	}
	if got := m.PurgeExpired(1); got != 2 {
		t.Fatalf("removed = %d, want 2", got)
	}
	if m.panel.len() != 1 || m.feed.len() != 1 {
		t.Fatalf("panel = %d feed = %d", m.panel.len(), m.feed.len())
	}
	if m.feed.at(0).Seq != 2 {
		t.Fatalf("kept seq = %d", m.feed.at(0).Seq)
	}
}

func TestLogJSONPreservesTimestampAndSkipsUnsupportedFields(t *testing.T) {
	const timestamp = int64(1796486400000000001)
	entry := Entry{
		CreatedNS: timestamp,
		Fields: map[string]any{
			"request_id":    "audit-request",
			"invalid_field": func() {},
		},
	}
	body, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		CreatedNS int64  `json:"created_ns"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil || decoded.CreatedNS != timestamp ||
		decoded.RequestID != "audit-request" || bytes.Contains(body, []byte("invalid_field")) {
		t.Fatalf("log JSON = %s, error = %v", body, err)
	}
}

func TestClearAll(t *testing.T) {
	m, _ := newTestManager()
	m.LogFields(Info, "a", nil)
	m.LogFields(Info, "b", nil)
	before := m.InstanceID()
	m.ClearAll("cleared")
	if m.InstanceID() == before {
		t.Fatal("instance id must rotate")
	}
	feed := m.GetFeed(0, 0)
	if len(feed.Logs) != 1 || feed.Logs[0].Message != "cleared" || feed.Logs[0].Seq != 3 {
		t.Fatalf("feed after clear = %#v", feed.Logs)
	}
	if feed.InstanceID != m.InstanceID() {
		t.Fatalf("feed instance = %q, manager = %q", feed.InstanceID, m.InstanceID())
	}

	m.ClearAll("")
	if len(m.Snapshot()) != 0 || len(m.GetFeed(0, 0).Logs) != 0 {
		t.Fatal("clear without reason must leave no entries")
	}
}

func TestEntryMarshalJSON(t *testing.T) {
	e := Entry{
		Seq: 7, CreatedNS: 1, Timestamp: "ts", Level: "INFO", LevelLabel: "信息",
		Key: "k", RequestType: "stream", RequestTypeLabel: "流式", Model: "m",
		StatusCode: 200, Message: "msg", ErrorMessage: "e",
		Fields: map[string]any{"request_id": "R", "custom": 5, "key": "ignored", "status_code": 999},
	}
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("marshal error: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}
	if got["request_id"] != "R" || got["custom"] != float64(5) {
		t.Fatalf("flattened fields missing: %s", b)
	}
	if got["key"] != "k" || got["status_code"] != float64(200) {
		t.Fatalf("flattened fields must not override structured fields: %s", b)
	}
	if _, ok := got["Fields"]; ok {
		t.Fatalf("Fields must not be serialized: %s", b)
	}
}

func TestLogByLevelUsesDefault(t *testing.T) {
	old := Default
	Default = NewManager(io.Discard)
	t.Cleanup(func() { Default = old })
	e := LogByLevel(context.Background(), "warning", "w", "key", "k")
	if e.Level != "WARNING" || e.LevelLabel != "警告" {
		t.Fatalf("entry = %#v", e)
	}
	Infof(context.Background(), "i")
	if got := len(Default.Snapshot()); got != 2 {
		t.Fatalf("default snapshot = %d", got)
	}
}

// TestVertexPanelIsSeparate 对应 Python 的 log_manager 与 vertex_log_manager
// 两个独立 200 条缓冲：Vertex 日志不得挤掉普通请求日志。
func TestVertexPanelIsSeparate(t *testing.T) {
	m := NewManager(io.Discard)
	for i := 0; i < PanelCapacity+50; i++ {
		m.LogFields(Info, "请求日志", map[string]any{"n": i})
	}
	for i := 0; i < 5; i++ {
		m.LogFields(Info, "Vertex 日志", map[string]any{"request_type": "vertex", "n": i})
	}
	snap := m.Snapshot()
	var plain, vertex int
	for _, e := range snap {
		if e.RequestType == "vertex" {
			vertex++
		} else {
			plain++
		}
	}
	if plain != PanelCapacity {
		t.Errorf("普通日志条数 = %d, want %d（不应被 Vertex 挤占）", plain, PanelCapacity)
	}
	if vertex != 5 {
		t.Errorf("Vertex 日志条数 = %d, want 5", vertex)
	}

	// 清空要覆盖两个缓冲。
	m.ClearAll("")
	if got := len(m.Snapshot()); got != 0 {
		t.Errorf("ClearAll 后仍有 %d 条", got)
	}

	// 按时间淘汰也要覆盖两个缓冲：直接写入两条过期日志。
	m.mu.Lock()
	old := time.Now().Add(-48 * time.Hour).UnixNano()
	m.panel.push(Entry{CreatedNS: old}, PanelCapacity)
	m.vertexPanel.push(Entry{CreatedNS: old}, PanelCapacity)
	m.feed.push(Entry{CreatedNS: old}, FeedCapacity)
	m.mu.Unlock()
	if n := m.PurgeExpired(1); n != 3 {
		t.Errorf("PurgeExpired 清理 %d 条, want 3", n)
	}
	if got := len(m.Snapshot()); got != 0 {
		t.Errorf("PurgeExpired 后仍有 %d 条", got)
	}
}
