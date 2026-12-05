package observability

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/debugcapture"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// 本文件对应 app/utils/request_reporting.py。

// MaxCaptureBytes 对应 MAX_CAPTURE_BYTES：单次请求响应抓取缓冲上限（按字符计）。
const MaxCaptureBytes = 2 * 1024 * 1024

// maxTimelineEntries / maxAttempts 对应 timeline 与 attempts 各自的保留上限。
const (
	maxTimelineEntries = 100
	maxAttempts        = 100
)

// FinishLabels 对应 FINISH_LABELS：结束原因 → 面板文案。
var FinishLabels = map[string]string{
	"stop":              "正常结束",
	"end_turn":          "正常结束",
	"tool_calls":        "调用工具",
	"tool_use":          "调用工具",
	"length":            "达到输出上限",
	"max_tokens":        "达到输出上限",
	"max_output_tokens": "达到输出上限",
	"safety":            "安全限制",
	"content_filter":    "内容限制",
	"recitation":        "引用限制",
	"error":             "上游错误",
	"completed":         "正常结束",
	"incomplete":        "响应不完整",
	"failed":            "请求失败",
}

// usageNames 是 usage 字典的四个固定键。
var usageNames = []string{"input_tokens", "output_tokens", "reasoning_tokens", "total_tokens"}

// TokenUsage 对应报告中的 usage 字典：四个键恒存在，未知时为 nil（Python None）。
type TokenUsage struct {
	InputTokens     *int `json:"input_tokens"`
	OutputTokens    *int `json:"output_tokens"`
	ReasoningTokens *int `json:"reasoning_tokens"`
	TotalTokens     *int `json:"total_tokens"`
}

// ToMap 返回与 Python dict 形态一致的映射（未知值为 nil）。
func (u TokenUsage) ToMap() map[string]any {
	return map[string]any{
		"input_tokens":     intPtrAny(u.InputTokens),
		"output_tokens":    intPtrAny(u.OutputTokens),
		"reasoning_tokens": intPtrAny(u.ReasoningTokens),
		"total_tokens":     intPtrAny(u.TotalTokens),
	}
}

func intPtrAny(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func (u *TokenUsage) fieldPtr(name string) *int {
	switch name {
	case "input_tokens":
		return u.InputTokens
	case "output_tokens":
		return u.OutputTokens
	case "reasoning_tokens":
		return u.ReasoningTokens
	case "total_tokens":
		return u.TotalTokens
	}
	return nil
}

// maxAssign 对应 usage[key] = max(usage[key] or 0, value)。
func (u *TokenUsage) maxAssign(name string, value int) {
	switch name {
	case "input_tokens":
		u.InputTokens = maxIntPtr(u.InputTokens, value)
	case "output_tokens":
		u.OutputTokens = maxIntPtr(u.OutputTokens, value)
	case "reasoning_tokens":
		u.ReasoningTokens = maxIntPtr(u.ReasoningTokens, value)
	case "total_tokens":
		u.TotalTokens = maxIntPtr(u.TotalTokens, value)
	}
}

func maxIntPtr(p *int, v int) *int {
	if p != nil && *p >= v {
		return p
	}
	n := v
	return &n
}

// getOrZero 对应 usage.get(key) or 0。
func (u *TokenUsage) getOrZero(name string) int {
	if p := u.fieldPtr(name); p != nil {
		return *p
	}
	return 0
}

// tokenCounts 对应 completed_upstream_usage：四个键恒为整数。
type tokenCounts struct{ input, output, reasoning, total int64 }

func (c *tokenCounts) add(name string, v int64) {
	switch name {
	case "input_tokens":
		c.input += v
	case "output_tokens":
		c.output += v
	case "reasoning_tokens":
		c.reasoning += v
	case "total_tokens":
		c.total += v
	}
}

func (c *tokenCounts) get(name string) int64 {
	switch name {
	case "input_tokens":
		return c.input
	case "output_tokens":
		return c.output
	case "reasoning_tokens":
		return c.reasoning
	case "total_tokens":
		return c.total
	}
	return 0
}

// AttemptRecord 对应 begin_attempt 产出的上游尝试记录（JSON 键与 Python 一致）。
// reason / status_code / error / observation_incomplete / params 为按需出现的键；
// 上游调用结束后 status_code 与 error 必然存在（未知时为 null / ""）。
type AttemptRecord struct {
	AttemptID             string         `json:"attempt_id"`
	Backend               string         `json:"backend"`
	Number                int            `json:"number"`
	Model                 string         `json:"model"`
	Key                   string         `json:"key"`
	Streaming             bool           `json:"streaming"`
	StartedMS             float64        `json:"started_ms"`
	EndedMS               *float64       `json:"ended_ms"`
	FirstOutputMS         *float64       `json:"first_output_ms"`
	FirstTextMS           *float64       `json:"first_text_ms"`
	Outcome               string         `json:"outcome"`
	Usage                 TokenUsage     `json:"usage"`
	ContentSeen           bool           `json:"content_seen"`
	ResponseSeen          bool           `json:"response_seen"`
	FinishSeen            bool           `json:"finish_seen"`
	Reason                *string        `json:"reason,omitempty"`
	StatusCode            *int           `json:"status_code,omitempty"`
	Error                 *string        `json:"error,omitempty"`
	ObservationIncomplete bool           `json:"observation_incomplete,omitempty"`
	Params                map[string]any `json:"params,omitempty"`

	// ended 表示 end_attempt 已执行：此后 status_code / error 键必然出现。
	ended bool
}

// MarshalJSON 保证调用结束后 "status_code": null 也出现在输出里（对应 Python 字典键恒存在）。
func (a AttemptRecord) MarshalJSON() ([]byte, error) {
	type alias AttemptRecord
	if a.ended && a.StatusCode == nil {
		raw, err := json.Marshal((*alias)(&a))
		if err != nil {
			return nil, err
		}
		m := map[string]json.RawMessage{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		m["status_code"] = json.RawMessage("null")
		return json.Marshal(m)
	}
	return json.Marshal((*alias)(&a))
}

func (a *AttemptRecord) copy() *AttemptRecord {
	c := *a
	return &c
}

// RequestReport 对应 request_reporting.RequestReport：单个入站 HTTP 请求的观测报告。
// 所有可变状态受 mu 保护；不得在持有 mu 期间写日志（日志会回调 LogContext / UpdateEvent）。
type RequestReport struct {
	mu sync.Mutex

	started               time.Time
	receivedAt            string
	stage                 string
	outcome               string
	backend               string
	requestedModel        any   // 对应 requested_model（保留请求体中的原值，可能是非字符串）
	requestStream         *bool // 对应 request_stream：nil 表示尚未解析到请求体
	timeline              []map[string]any
	attempts              []*AttemptRecord
	attemptCount          int
	upstreamActive        int
	firstOutputMS         *float64
	firstTextMS           *float64
	upstreamFirstOutputMS *float64
	upstreamFirstTextMS   *float64
	authoritativeUsage    *TokenUsage
	completedUpstream     tokenCounts
	completedUnknown      int
	endedAt               *string // 对应 ended_at：emit() 时写入

	// requestID / path 构造后只读；generation 由 Registry.Start 在 Registry.mu 下写入。
	requestID  string
	path       string
	model      string
	generation int64

	status         int
	mediaType      string
	source         string
	terminalFail   bool
	upstreamError  bool
	disconnected   bool
	complete       bool
	emitted        bool
	finishedReason string

	tokens TokenUsage

	previewLimit    int
	textPreview     string
	thinkingPreview string
	textChars       int
	thinkingChars   int
	toolIDs         map[ToolID]struct{}
	responseBytes   int

	buffer           string
	bufferRunes      int
	captureTruncated bool
	decoder          captureDecoder

	params       map[string]any
	debugCapture *requestCapture
	registry     *Registry // Start 时登记的注册表；Emit / 上游尝试状态写回该注册表（nil 时为 Default）
}

// ShouldReport 对应 should_report(scope)：仅 POST 且路径命中上报清单的 HTTP 请求才生成报告。
func ShouldReport(scope HTTPScope) bool {
	if scope.Type != "http" || scope.Method != "POST" {
		return false
	}
	path := scope.Path
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages", "/embeddings"} {
		if strings.HasSuffix(path, suffix) {
			return true
		}
	}
	if path == "/api/vector/query" || path == "/api/vector/insert" {
		return true
	}
	return strings.Contains(path, "/models/") && (strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent"))
}

// NewRequestReport 对应 RequestReport(scope)，scope 为 POST path。
// protocol 非空时作为 source_protocol 参与协议标签计算（对应路由阶段 extract_request_object_params 的结果）。
func NewRequestReport(path, protocol string) *RequestReport {
	return NewRequestReportWithScope(HTTPScope{Type: "http", Method: "POST", Path: path}, protocol)
}

// NewRequestReportWithScope 对应 RequestReport(scope)；protocol 为路由阶段已知的目标协议，可为空。
func NewRequestReportWithScope(scope HTTPScope, protocol string) *RequestReport {
	r := &RequestReport{
		started:      time.Now(),
		receivedAt:   utcNow(),
		stage:        "已接收",
		backend:      "待路由",
		requestID:    randomHex(12),
		path:         scope.Path,
		source:       "上游",
		previewLimit: previewLimit(),
		toolIDs:      map[ToolID]struct{}{},
		generation:   -1,
	}
	if strings.Contains(scope.Path, "/models/") {
		r.model = strings.SplitN(scope.Path[strings.Index(scope.Path, "/models/")+len("/models/"):], ":", 2)[0]
	}
	r.params = defaultRequestParams(scope.Path)
	if protocol != "" {
		r.params["protocol"] = protocolLabelFromPath("", protocol)
	}
	if scope.Type == "http" && DebugModeEnabled() {
		r.debugCapture = &requestCapture{debugcapture.NewRecord(r.requestID, scope.Method, scope.Path, scope.QueryString, scope.Headers)}
	}
	return r
}

// previewLimit 对应 _preview_limit()。
func previewLimit() int {
	raw := os.Getenv("LOG_RESPONSE_PREVIEW_CHARS")
	if raw == "" {
		return 200
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 200
	}
	return max(0, min(4096, n))
}

// ---- 只读访问器 ----

// RequestID 返回 request_id。
func (r *RequestReport) RequestID() string { return r.requestID }

// Path 返回请求路径。
func (r *RequestReport) Path() string { return r.path }

// Generation 返回 Start 时登记的统计周期代号（-1 表示尚未 Start）。
func (r *RequestReport) Generation() int64 { return r.generation }

// Model 返回当前模型名。
func (r *RequestReport) Model() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.model
}

// Stage 返回当前阶段。
func (r *RequestReport) Stage() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stage
}

func (r *RequestReport) stageLocked() string { return r.stage }

// Source 返回结果来源（"上游" / "缓存" / "复用"）。
func (r *RequestReport) Source() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.source
}

// Outcome 返回最终结果；请求结束前为空串。
func (r *RequestReport) Outcome() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.outcome
}

// Status 返回响应状态码。
func (r *RequestReport) Status() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// TextPreview 返回已捕获的正文预览（未脱敏）。
func (r *RequestReport) TextPreview() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.textPreview
}

// ReasoningPreview 返回已捕获的思考预览（未脱敏）。
func (r *RequestReport) ReasoningPreview() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.thinkingPreview
}

// TextChars 返回正文累计字符数。
func (r *RequestReport) TextChars() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.textChars
}

// ReasoningChars 返回思考内容累计字符数。
func (r *RequestReport) ReasoningChars() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.thinkingChars
}

// ToolCallCount 返回去重后的工具调用次数。
func (r *RequestReport) ToolCallCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.toolIDs)
}

// FinishReason 返回上游给出的结束原因。
func (r *RequestReport) FinishReason() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.finishedReason
}

// Usage 返回当前用量快照（未做权威 / 成功尝试回退）。
func (r *RequestReport) Usage() TokenUsage {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tokens
}

// Params 返回请求参数的深拷贝。
func (r *RequestReport) Params() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.params == nil {
		return nil
	}
	return deepCopyValue(r.params).(map[string]any)
}

// Attempts 返回上游尝试记录的拷贝。
func (r *RequestReport) Attempts() []*AttemptRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*AttemptRecord, len(r.attempts))
	for i, a := range r.attempts {
		out[i] = a.copy()
	}
	return out
}

// MediaType 返回响应的 media_type。
func (r *RequestReport) MediaType() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.mediaType
}

func (r *RequestReport) upstreamActiveCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.upstreamActive
}

func (r *RequestReport) elapsedLocked() float64 {
	return round2(float64(time.Since(r.started).Nanoseconds()) / 1e6)
}

// Elapsed 对应 elapsed()：自请求开始经过的毫秒数（保留两位小数）。
func (r *RequestReport) Elapsed() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.elapsedLocked()
}

// ---- 状态设置（供中间件 / 路由使用）----

// SetStatus 对应 response.start 处理中的 report.status = message["status"]。
func (r *RequestReport) SetStatus(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = status
}

// SetMediaType 对应 media_type 解析结果。
func (r *RequestReport) SetMediaType(mediaType string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mediaType = mediaType
}

// SetDisconnected 对应收到 http.disconnect / 客户端断开。
func (r *RequestReport) SetDisconnected() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disconnected = true
}

// SetTerminalFailure 对应应用抛出异常：terminal_failure = True；status 为 0 时记为 500。
func (r *RequestReport) SetTerminalFailure() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.terminalFail = true
	if r.status == 0 {
		r.status = 500
	}
}

// SetComplete 对应最后一条 http.response.body 发送完成。
func (r *RequestReport) SetComplete(complete bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.complete = complete
}

// SetAuthoritativeUsageEmpty 对应 record_response_usage(None)：权威用量为全未知。
func (r *RequestReport) SetAuthoritativeUsageEmpty() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.authoritativeUsage = &TokenUsage{}
}

// SetRoute 对应 route_request 的字段写入；requested_model / model / request_stream 语义与 Python 一致。
func (r *RequestReport) SetRoute(backend, model string, stream bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.backend = backend
	if !truthy(r.requestedModel) {
		r.requestedModel = model
	}
	if model != "" {
		r.model = model
	}
	s := stream
	r.requestStream = &s
}

// ObserveRequestBody 对应 http.request 全部接收完成时对请求体的解析：
// requested_model / model / request_stream 回填，并合并 extract_client_request_params 的结果
// （经 record_params，此时 ctx 中没有当前上游尝试）。
func (r *RequestReport) ObserveRequestBody(body map[string]any, params map[string]any) {
	if body == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	requestedModel, hasModel := body["model"]
	if !hasModel {
		requestedModel = ""
	}
	r.requestedModel = requestedModel
	if !truthy(r.model) {
		r.model = pyStr(requestedModel)
	}
	stream, _ := body["stream"].(bool)
	s := stream
	r.requestStream = &s
	if len(params) > 0 {
		r.recordParamsLocked(params, nil)
	}
}

// AppendEvent 对应 append_event：向时间线追加一条事件（字符串值脱敏并截断到 400 字符）。
func (r *RequestReport) AppendEvent(label string, fields map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.appendEventLocked(label, fields)
}

func (r *RequestReport) appendEventLocked(label string, fields map[string]any) {
	entry := map[string]any{
		"label":      label,
		"elapsed_ms": r.elapsedLocked(),
		"timestamp":  utcNow(),
	}
	for k, v := range fields {
		if s, ok := v.(string); ok {
			v = runePrefix(redact.RedactLogText(s), 400)
		}
		entry[k] = v
	}
	r.timeline = append(r.timeline, entry)
	if len(r.timeline) > 100 {
		r.timeline = append([]map[string]any(nil), r.timeline[len(r.timeline)-100:]...)
	}
}

// Event 对应 event(label, **fields)：追加时间线并以 info 级别写日志
// （extra = {"event": "request_stage", "stage": <当前阶段>, **fields}）。ctx 未携带本报告时自动补挂。
func (r *RequestReport) Event(ctx context.Context, label string, fields map[string]any) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.AppendEvent(label, fields)
	if ReportFrom(ctx) != r {
		ctx = WithReport(ctx, r)
	}
	extra := map[string]any{"event": "request_stage", "stage": r.Stage()}
	for k, v := range fields {
		extra[k] = v
	}
	Log(ctx, logging.Info, label, extra)
}
