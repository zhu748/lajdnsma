// Package logging 对应 app/utils/logging.py：面板日志环、全局 feed、格式化输出。
package logging

import (
	"context"
	crand "crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"lajdnsma-go/internal/redact"
)

type Level int

const (
	Debug Level = iota
	Info
	Warning
	Error
	Critical
)

var levelLabels = map[Level]string{Debug: "调试", Info: "信息", Warning: "警告", Error: "错误", Critical: "严重错误"}
var levelNames = map[Level]string{Debug: "DEBUG", Info: "INFO", Warning: "WARNING", Error: "ERROR", Critical: "CRITICAL"}

var typeLabels = map[string]string{
	"stream": "流式", "non-stream": "非流式", "fake-stream": "伪流式", "switch_key": "密钥切换", "vertex": "Vertex",
}

// TypeLabel 返回请求类型的中文标签。
func TypeLabel(rt string) string {
	if l, ok := typeLabels[rt]; ok {
		return l
	}
	return rt
}

// LevelFromString 解析 "debug"/"info"/"warning"/"error"/"critical"。
func LevelFromString(s string) Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return Debug
	case "warning", "warn":
		return Warning
	case "error":
		return Error
	case "critical":
		return Critical
	default:
		return Info
	}
}

// ReportSource 由 observability 报告实现，日志自动合并其 request_id/path/model/attempt_id。
type ReportSource interface {
	LogContext() (requestID, path, model, attemptID string)
}

type ctxKey struct{}

// WithReport 把请求报告挂到 ctx。
func WithReport(ctx context.Context, src ReportSource) context.Context {
	return context.WithValue(ctx, ctxKey{}, src)
}

func reportFrom(ctx context.Context) ReportSource {
	if ctx == nil {
		return nil
	}
	if src, ok := ctx.Value(ctxKey{}).(ReportSource); ok {
		return src
	}
	return nil
}

// Entry 是单条日志；Fields 保存 REPORT_FIELDS 中的报告字段（JSON 中平铺）。
type Entry struct {
	Seq              int64          `json:"seq"`
	CreatedNS        int64          `json:"created_ns"`
	Timestamp        string         `json:"timestamp"`
	Level            string         `json:"level"`
	LevelLabel       string         `json:"level_label"`
	Key              string         `json:"key"`
	RequestType      string         `json:"request_type"`
	RequestTypeLabel string         `json:"request_type_label"`
	Model            string         `json:"model"`
	StatusCode       any            `json:"status_code"`
	Message          string         `json:"message"`
	ErrorMessage     any            `json:"error_message"`
	Formatted        string         `json:"formatted"`
	Fields           map[string]any `json:"-"`
}

const (
	PanelCapacity = 200
	FeedCapacity  = 1000
)

type Manager struct {
	mu          sync.Mutex
	panel       []Entry
	vertexPanel []Entry
	feed        []Entry
	seq         int64
	instanceID  string
	out         io.Writer
	loc         *time.Location
}

func NewManager(out io.Writer) *Manager {
	if out == nil {
		out = os.Stderr
	}
	loc, err := time.LoadLocation(tzName())
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}
	return &Manager{out: out, loc: loc, instanceID: randomHex(12)}
}

func tzName() string {
	if tz := os.Getenv("TZ"); tz != "" {
		return tz
	}
	return "Asia/Shanghai"
}

func randomHex(n int) string {
	const digits = "0123456789abcdef"
	raw := make([]byte, n)
	if _, err := crand.Read(raw); err != nil {
		for i := range raw {
			raw[i] = byte(time.Now().UnixNano() >> (uint(i) % 8))
		}
	}
	b := make([]byte, n)
	for i, v := range raw {
		b[i] = digits[int(v)%16]
	}
	return string(b)
}

// Default 是进程级日志管理器。
var Default = NewManager(os.Stderr)

// InstanceID 返回当前日志实例标识（清空日志后变化）。
func (m *Manager) InstanceID() string { return m.instanceID }

// Log 写一条日志：kv 为交替的 "键", 值；ctx 中的请求报告补齐 request_id/path/model/attempt_id。
func (m *Manager) Log(ctx context.Context, level Level, msg string, kv ...any) Entry {
	fields := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok {
			continue
		}
		fields[k] = kv[i+1]
	}
	if src := reportFrom(ctx); src != nil {
		rid, path, model, aid := src.LogContext()
		setDefault(fields, "request_id", rid)
		setDefault(fields, "path", path)
		setDefault(fields, "model", model)
		if _, hasUpstream := fields["upstream_attempt_id"]; hasUpstream {
			setDefault(fields, "attempt_id", aid)
		}
		if observer, ok := src.(interface{ UpdateEvent(map[string]any) }); ok {
			observer.UpdateEvent(fields)
		}
	}
	return m.LogFields(level, msg, fields)
}

func setDefault(m map[string]any, k string, v string) {
	if v == "" {
		return
	}
	if _, ok := m[k]; !ok {
		m[k] = v
	}
}

// LogFields 写一条带报告字段的日志。
func (m *Manager) LogFields(level Level, msg string, fields map[string]any) Entry {
	if fields == nil {
		fields = map[string]any{}
	}
	msg = redact.RedactLogText(msg)
	for k, v := range fields {
		if s, ok := v.(string); ok {
			fields[k] = redact.RedactLogText(s)
		}
	}
	e := Entry{
		CreatedNS:    time.Now().UnixNano(),
		Timestamp:    time.Now().In(m.loc).Format("2006-01-02 15:04:05"),
		Level:        levelNames[level],
		LevelLabel:   levelLabels[level],
		Key:          strField(fields, "key"),
		RequestType:  strField(fields, "request_type"),
		Model:        strField(fields, "model"),
		StatusCode:   fields["status_code"],
		Message:      msg,
		ErrorMessage: fields["error_message"],
		Fields:       fields,
	}
	e.RequestTypeLabel = TypeLabel(e.RequestType)
	e.Formatted = FormatEntry(e)
	m.mu.Lock()
	m.seq++
	e.Seq = m.seq
	// Python 有两个独立的 200 条环形缓冲（logging.py:72 的 LogManager 与
	// vertex_log_manager），面板接口把两者合并后再取尾部（dashboard/stats.py:61）。
	// 共用一个缓冲会让 Vertex 启动期的日志把请求日志挤掉。
	if e.RequestType == "vertex" {
		m.vertexPanel = append(m.vertexPanel, e)
		if len(m.vertexPanel) > PanelCapacity {
			m.vertexPanel = m.vertexPanel[len(m.vertexPanel)-PanelCapacity:]
		}
	} else {
		m.panel = append(m.panel, e)
		if len(m.panel) > PanelCapacity {
			m.panel = m.panel[len(m.panel)-PanelCapacity:]
		}
	}
	m.feed = append(m.feed, e)
	if len(m.feed) > FeedCapacity {
		m.feed = m.feed[len(m.feed)-FeedCapacity:]
	}
	m.mu.Unlock()
	if m.out != nil {
		fmt.Fprintln(m.out, e.Formatted)
	}
	return e
}

func strField(m map[string]any, k string) string {
	if v, ok := m[k]; ok {
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	return ""
}

// levelLabelName 复刻 Python LEVEL_LABELS.get(level, level)：
// 已知级别渲染中文标签，未知级别原样返回。
func levelLabelName(level string) string {
	switch level {
	case "DEBUG":
		return "调试"
	case "INFO":
		return "信息"
	case "WARNING":
		return "警告"
	case "ERROR":
		return "错误"
	case "CRITICAL":
		return "严重错误"
	default:
		return level
	}
}

// FormatEntry 对应 format_log_message。
func FormatEntry(e Entry) string {
	var b strings.Builder
	ts := time.Unix(0, e.CreatedNS).In(location()).Format("2006-01-02 15:04:05")
	status := ""
	if e.StatusCode != nil {
		status = fmt.Sprint(e.StatusCode)
	}
	fmt.Fprintf(&b, "[%s] [%s] [%s]-%s-[%s]-%s: %s", ts, levelLabelName(e.Level), e.Key, TypeLabel(e.RequestType), e.Model, status, e.Message)
	if e.ErrorMessage != nil {
		if s := fmt.Sprint(e.ErrorMessage); s != "" && s != "<nil>" {
			b.WriteString("｜错误详情：")
			b.WriteString(s)
		}
	}
	rid, path := strField(e.Fields, "request_id"), strField(e.Fields, "path")
	if rid != "" {
		fmt.Fprintf(&b, "｜请求编号 %s｜路径 %s", rid, path)
	}
	if aid := strField(e.Fields, "attempt_id"); aid != "" {
		b.WriteString("｜上游尝试 ")
		b.WriteString(aid)
	}
	if reason := strField(e.Fields, "reason"); reason != "" {
		b.WriteString("｜原因 ")
		b.WriteString(reason)
	}
	if p := e.Fields["response_preview"]; p != nil {
		fmt.Fprintf(&b, "\n  返回预览：%s", previewJSON(p))
	}
	if p := e.Fields["reasoning_preview"]; p != nil {
		fmt.Fprintf(&b, "\n  思考预览：%s", previewJSON(p))
	}
	return b.String()
}

func previewJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}

var locOnce sync.Once
var locCache *time.Location

func location() *time.Location {
	locOnce.Do(func() {
		l, err := time.LoadLocation(tzName())
		if err != nil {
			l = time.FixedZone("CST", 8*3600)
		}
		locCache = l
	})
	return locCache
}

// Feed 对应 get_log_feed。
type Feed struct {
	InstanceID      string  `json:"instance_id"`
	Cursor          int64   `json:"cursor"`
	Gap             bool    `json:"gap"`
	Capacity        int     `json:"capacity"`
	OldestTimestamp *string `json:"oldest_timestamp"`
	RetentionHours  float64 `json:"retention_hours"`
	Logs            []Entry `json:"logs"`
}

// GetFeed 返回 seq > after 的日志。
func (m *Manager) GetFeed(after int64, retentionHours float64) Feed {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Python get_log_feed：cursor 来自旧实例（after > _feed_seq）时从 0 重放，避免清空/重启后永久丢日志。
	if after > m.seq {
		after = 0
	}
	f := Feed{InstanceID: m.instanceID, Cursor: m.seq, Capacity: FeedCapacity, RetentionHours: retentionHours, Logs: []Entry{}}
	if len(m.feed) > 0 {
		// Python: oldest_timestamp 直接复用最早一条日志的 timestamp 字符串。
		oldest := m.feed[0].Timestamp
		f.OldestTimestamp = &oldest
		if after > 0 && after < m.feed[0].Seq-1 {
			f.Gap = true
		}
	}
	for i := range m.feed {
		if m.feed[i].Seq > after {
			f.Logs = append(f.Logs, m.feed[i])
		}
	}
	return f
}

// Snapshot 返回面板日志副本（最新在后）。
//
// 对应 dashboard/stats.py:61 的 log_manager + vertex_log_manager 合并：两个
// 环形缓冲各自保留 PanelCapacity 条，合并后由调用方排序取尾。
func (m *Manager) Snapshot() []Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Entry, 0, len(m.panel)+len(m.vertexPanel))
	out = append(out, m.panel...)
	out = append(out, m.vertexPanel...)
	return out
}

// PurgeExpired 清理超过保留期的日志，返回清理条数。
func (m *Manager) PurgeExpired(hours float64) int {
	if hours <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-time.Duration(hours * float64(time.Hour))).UnixNano()
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.panel) + len(m.vertexPanel) + len(m.feed)
	m.panel = filterSince(m.panel, cutoff)
	m.vertexPanel = filterSince(m.vertexPanel, cutoff)
	m.feed = filterSince(m.feed, cutoff)
	return n - len(m.panel) - len(m.vertexPanel) - len(m.feed)
}

func filterSince(in []Entry, cutoff int64) []Entry {
	out := in[:0]
	for _, e := range in {
		if e.CreatedNS >= cutoff {
			out = append(out, e)
		}
	}
	return out
}

// ClearAll 清空日志并轮换 instance_id。
func (m *Manager) ClearAll(reason string) {
	m.mu.Lock()
	m.panel = nil
	m.vertexPanel = nil
	m.feed = nil
	m.instanceID = randomHex(12)
	m.mu.Unlock()
	if reason != "" {
		m.LogFields(Info, reason, nil)
	}
}

// MarshalJSON 平铺报告字段。
func (e Entry) MarshalJSON() ([]byte, error) {
	type alias Entry
	m := map[string]any{}
	b, err := json.Marshal((*alias)(&e))
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	for k, v := range e.Fields {
		if k == "key" || k == "request_type" || k == "model" || k == "status_code" || k == "error_message" {
			continue
		}
		m[k] = v
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		vb, err := json.Marshal(m[k])
		if err != nil {
			continue
		}
		sb.Write(kb)
		sb.WriteByte(':')
		sb.Write(vb)
	}
	sb.WriteByte('}')
	return []byte(sb.String()), nil
}

// 包级便捷函数（使用 Default 管理器）。
func Debugf(ctx context.Context, msg string, kv ...any) { Default.Log(ctx, Debug, msg, kv...) }
func Infof(ctx context.Context, msg string, kv ...any)  { Default.Log(ctx, Info, msg, kv...) }
func Warnf(ctx context.Context, msg string, kv ...any)  { Default.Log(ctx, Warning, msg, kv...) }
func Errorf(ctx context.Context, msg string, kv ...any) { Default.Log(ctx, Error, msg, kv...) }

// LogByLevel 是按级别名（"info" 等）写入的通用入口。
func LogByLevel(ctx context.Context, levelName, msg string, kv ...any) Entry {
	return Default.Log(ctx, LevelFromString(levelName), msg, kv...)
}
