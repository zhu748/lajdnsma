package debugcapture

// 对应 app/observability/debug_capture/collector.py：
// 单次请求的调试抓包收集器与上游录制辅助函数。
// Python 通过 contextvars（get_current_request_report / get_current_attempt）定位当前抓包与上游尝试；
// Go 中 internal/logging 的 ReportSource 没有公开的 ctx 读取接口，因此录制辅助函数改为显式接收
// requestID / attemptID，由 Collector 的进行中登记表定位对应的 *Record（见 collector_api.go）。

import (
	"bytes"
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"

	"lajdnsma-go/internal/redact"
)

// Record 对应 RequestDebugCapture：单次请求的完整调试抓包收集器（仅在 DEBUG_MODE=True 时实例化）。
// 所有方法均可并发调用。
type Record struct {
	requestID     string
	method        string
	path          string
	query         string
	clientHeaders map[string]string

	clientReqChunks         [][]byte
	clientRespChunks        [][]byte
	clientResponseStatus    int
	clientResponseMediaType string
	clientResponseHeaders   map[string]string

	mu           sync.Mutex
	attemptOrder []string
	attempts     map[string]*Obj
	saved        bool

	// Go 侧扩展（Python 中分别由 finalize_and_save 的参数、模块级 _store_provider 与路径推断提供）
	store          *Store
	owner          *Collector
	sourceProtocol string
	snapshot       map[string]any
}

// NewRecord 对应 RequestDebugCapture(request_id, scope)：scope 中的 method / path / query_string /
// headers 以显式参数传入（headers 会被脱敏，query 中的敏感参数会被脱敏）。落盘使用 DefaultStore。
func NewRecord(requestID, method, path, query string, headers map[string]string) *Record {
	return newRecordWithStore(DefaultStore, requestID, method, path, query, headers)
}

func newRecordWithStore(store *Store, requestID, method, path, query string, headers map[string]string) *Record {
	if method == "" {
		method = "POST"
	}
	if store == nil {
		store = DefaultStore
	}
	r := &Record{
		requestID:     requestID,
		method:        method,
		path:          path,
		clientHeaders: redact.SanitizeHeaders(headers),
		attempts:      map[string]*Obj{},
		store:         store,
	}
	if r.clientHeaders == nil {
		r.clientHeaders = map[string]string{}
	}
	if query != "" {
		r.query = strings.TrimLeft(redact.SanitizeURL("?"+query), "?")
	}
	return r
}

// RequestID 返回请求编号。
func (r *Record) RequestID() string { return r.requestID }

// SetStore 对应 set_store_provider：指定 finalize_and_save 使用的仓库（nil 表示 DefaultStore）。
func (r *Record) SetStore(store *Store) {
	if store == nil {
		store = DefaultStore
	}
	r.mu.Lock()
	r.store = store
	r.mu.Unlock()
}

// SetSourceProtocol 指定协议标签的来源提示（对应 protocol_label_from_path 的 source_protocol 参数）；
// 为空时与 Python 一致，完全由 path 推断。
func (r *Record) SetSourceProtocol(protocol string) {
	r.mu.Lock()
	r.sourceProtocol = protocol
	r.mu.Unlock()
}

// SetSnapshot 保存 RequestReport 快照，供 Collector.Finish(requestID) 收尾时使用
// （对应 finalize_and_save(report_snapshot) 的参数）。
func (r *Record) SetSnapshot(snapshot map[string]any) {
	r.mu.Lock()
	r.snapshot = snapshot
	r.mu.Unlock()
}

// AppendClientRequestBytes 对应 append_client_request_bytes。
func (r *Record) AppendClientRequestBytes(data []byte) {
	if len(data) == 0 {
		return
	}
	chunk := append([]byte(nil), data...)
	r.mu.Lock()
	if !r.saved {
		r.clientReqChunks = append(r.clientReqChunks, chunk)
	}
	r.mu.Unlock()
}

// SetClientResponseStart 对应 set_client_response_start。
func (r *Record) SetClientResponseStart(status int, headers map[string]string, mediaType string) {
	h := redact.SanitizeHeaders(headers)
	if h == nil {
		h = map[string]string{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	r.clientResponseStatus = status
	r.clientResponseHeaders = h
	r.clientResponseMediaType = mediaType
}

// AppendClientResponseBytes 对应 append_client_response_bytes。
func (r *Record) AppendClientResponseBytes(data []byte) {
	if len(data) == 0 {
		return
	}
	chunk := append([]byte(nil), data...)
	r.mu.Lock()
	if !r.saved {
		r.clientRespChunks = append(r.clientRespChunks, chunk)
	}
	r.mu.Unlock()
}

// newAttemptEntry 对应 _get_or_create_attempt_locked 新建条目时的字典（键顺序与 Python 一致）。
func newAttemptEntry(attemptID string, number int64) *Obj {
	entry := NewObj()
	entry.Set("attempt_id", attemptID)
	entry.Set("attempt_number", number)
	entry.Set("backend", "")
	entry.Set("model", "")
	entry.Set("key", "")
	entry.Set("streaming", false)
	entry.Set("started_at", UTCNow())
	entry.Set("ended_at", nil)
	entry.Set("duration_ms", nil)
	entry.Set("outcome", "运行中")
	entry.Set("reason", "")
	entry.Set("status_code", nil)
	entry.Set("error", "")
	entry.Set("request", nil)
	entry.Set("response_status_code", nil)
	entry.Set("response_headers", NewObj())
	entry.Set("raw_response", nil)
	entry.Set("raw_chunks", []any{})
	entry.Set("raw_error_body", nil)
	return entry
}

func (r *Record) getOrCreateAttemptLocked(attemptID string) *Obj {
	if entry, ok := r.attempts[attemptID]; ok {
		return entry
	}
	entry := newAttemptEntry(attemptID, int64(len(r.attemptOrder)+1))
	r.attemptOrder = append(r.attemptOrder, attemptID)
	r.attempts[attemptID] = entry
	return entry
}

// EnsureAttempt 对应 ensure_attempt(attempt_record)：登记/补全一次上游尝试（键缺失时保留原值）。
func (r *Record) EnsureAttempt(record map[string]any) {
	if !truthy(record["attempt_id"]) {
		return
	}
	attemptID := pyStr(record["attempt_id"])
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	entry := r.getOrCreateAttemptLocked(attemptID)
	if v, ok := record["number"]; ok {
		entry.Set("attempt_number", v)
	}
	if v, ok := record["backend"]; ok {
		entry.Set("backend", v)
	}
	if v, ok := record["model"]; ok {
		entry.Set("model", v)
	}
	if v, ok := record["key"]; ok {
		entry.Set("key", v)
	}
	if v, ok := record["streaming"]; ok {
		entry.Set("streaming", truthy(v))
	}
}

// FinishAttempt 对应 finish_attempt(attempt_record, error)：结束一次上游尝试并记录耗时/结果/异常。
func (r *Record) FinishAttempt(record map[string]any, err error) {
	if !truthy(record["attempt_id"]) {
		return
	}
	attemptID := pyStr(record["attempt_id"])
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	entry := r.getOrCreateAttemptLocked(attemptID)
	entry.Set("ended_at", UTCNow())
	if started, ok := isNumber(record["started_ms"]); ok {
		if ended, ok2 := isNumber(record["ended_ms"]); ok2 {
			entry.Set("duration_ms", pyRound2(math.Max(0, ended-started)))
		}
	}
	if v, ok := record["outcome"]; ok {
		entry.Set("outcome", v)
	}
	if v, ok := record["reason"]; ok {
		entry.Set("reason", v)
	}
	if v := record["status_code"]; v != nil {
		entry.Set("status_code", v)
	}
	if err != nil {
		entry.Set("error", fmt.Sprintf("%s: %s", errorTypeName(err), err.Error()))
	}
}

func sanitizedHeadersObj(headers map[string]string) *Obj {
	h := redact.SanitizeHeaders(headers)
	if h == nil {
		return NewObj()
	}
	return stringMapToObj(h)
}

// RecordUpstreamRequest 对应 record_upstream_request(attempt_id, method=, url=, headers=, body=)。
// method 为空时按 "POST" 记录；body 为已解析的载荷（*Obj / map[string]any / []any / 标量），
// 传入 []byte 时视为原始 JSON 字节（非法 JSON 按 bytes 的 to_jsonable 规则记录为 base64）。
func (r *Record) RecordUpstreamRequest(attemptID, method, url string, headers map[string]string, body any) {
	if b, ok := body.([]byte); ok {
		body = parseBodyOrBytes(b)
	}
	if method == "" {
		method = "POST"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	entry := r.getOrCreateAttemptLocked(attemptID)
	req := NewObj()
	req.Set("method", method)
	req.Set("url", redact.SanitizeURL(url))
	req.Set("headers", sanitizedHeadersObj(headers))
	req.Set("body", ToJSONable(body))
	entry.Set("request", req)
}

// RecordUpstreamResponseMeta 对应 record_upstream_response_meta(attempt_id, status_code=, headers=)。
// statusCode 为 0 表示未提供（对应 None）。
func (r *Record) RecordUpstreamResponseMeta(attemptID string, statusCode int, headers map[string]string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	entry := r.getOrCreateAttemptLocked(attemptID)
	if statusCode != 0 {
		entry.Set("response_status_code", int64(statusCode))
		entry.Set("status_code", int64(statusCode))
	}
	if headers != nil {
		entry.Set("response_headers", sanitizedHeadersObj(headers))
	}
}

// RecordUpstreamResponseBody 对应 record_upstream_response_body(attempt_id, body, is_stream=)：
// 流式分片追加到 raw_chunks，非流式写入 raw_response；[]byte 视为原始 JSON 字节。
func (r *Record) RecordUpstreamResponseBody(attemptID string, body any, isStream bool) {
	if b, ok := body.([]byte); ok {
		body = parseBodyOrBytes(b)
	}
	serialized := ToJSONable(body)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	entry := r.getOrCreateAttemptLocked(attemptID)
	if isStream {
		chunks, _ := entry.Get("raw_chunks")
		entry.Set("raw_chunks", append(asList(chunks), serialized))
	} else {
		entry.Set("raw_response", serialized)
	}
}

// RecordUpstreamError 对应 record_upstream_error(attempt_id, status_code=, headers=, error_type=,
// error_message=, raw_body=)：rawBody 为错误响应原文（[]byte 按 UTF-8 解码为文本）。
func (r *Record) RecordUpstreamError(attemptID string, statusCode int, headers map[string]string, errorType, errorMessage string, rawBody any) {
	if b, ok := rawBody.([]byte); ok {
		rawBody = decodeUTF8Replace(b)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	entry := r.getOrCreateAttemptLocked(attemptID)
	if statusCode != 0 {
		entry.Set("response_status_code", int64(statusCode))
		entry.Set("status_code", int64(statusCode))
	}
	if headers != nil {
		entry.Set("response_headers", sanitizedHeadersObj(headers))
	}
	if errorType != "" || errorMessage != "" {
		entry.Set("error", strings.Trim(fmt.Sprintf("%s: %s", errorType, errorMessage), ": "))
	}
	if rawBody != nil {
		entry.Set("raw_error_body", ToJSONable(rawBody))
	}
}

// buildClientRequest 对应 _build_client_request。
func (r *Record) buildClientRequest() *Obj {
	r.mu.Lock()
	rawBytes := bytes.Join(r.clientReqChunks, nil)
	r.mu.Unlock()
	text := ""
	if len(rawBytes) > 0 {
		text = decodeUTF8Replace(rawBytes)
	}
	var parsed any
	if strings.TrimSpace(text) != "" {
		if v, err := parseJSON([]byte(text)); err == nil {
			parsed = v
		}
	}
	result := NewObj()
	result.Set("method", r.method)
	result.Set("path", r.path)
	result.Set("query", r.query)
	r.mu.Lock()
	clientHeaders := r.clientHeaders
	r.mu.Unlock()
	result.Set("headers", stringMapToObj(clientHeaders))
	result.Set("size_bytes", int64(len(rawBytes)))
	result.Set("body", parsed)
	if parsed == nil && text != "" {
		result.Set("raw_body", text)
	}
	return result
}

// buildClientResponse 对应 _build_client_response。
func (r *Record) buildClientResponse() *Obj {
	r.mu.Lock()
	rawBytes := bytes.Join(r.clientRespChunks, nil)
	mediaType := r.clientResponseMediaType
	status := r.clientResponseStatus
	headers := r.clientResponseHeaders
	r.mu.Unlock()
	text := ""
	if len(rawBytes) > 0 {
		text = decodeUTF8Replace(rawBytes)
	}
	var parsed any
	var assembled *Obj
	if mediaType == "text/event-stream" {
		assembled = AssembleSSEText(text)
	} else {
		if strings.TrimSpace(text) != "" {
			if v, err := parseJSON([]byte(text)); err == nil {
				parsed = v
			}
		}
		assembled = AssemblePayload(parsed, nil)
	}
	if headers == nil {
		headers = map[string]string{}
	}
	result := NewObj()
	result.Set("status_code", int64(status))
	result.Set("media_type", mediaType)
	result.Set("headers", stringMapToObj(headers))
	result.Set("size_bytes", int64(len(rawBytes)))
	for _, k := range []string{"text", "reasoning", "tool_calls", "finish_reason", "usage"} {
		v, _ := assembled.Get(k)
		result.Set(k, v)
	}
	result.Set("body", parsed)
	result.Set("raw_body", text)
	return result
}

// FinalizeAndSave 对应 finalize_and_save(report_snapshot)：组装完整抓包文档并写入存储；
// reportSnapshot 为 RequestReport.snapshot() 的字典（读取 received_at / ended_at / duration_ms /
// backend / requested_model / model / request_type / source / status_code / outcome /
// finish_reason / usage / params）。重复调用直接返回 true。
func (r *Record) FinalizeAndSave(reportSnapshot map[string]any) bool {
	r.mu.Lock()
	if r.saved {
		r.mu.Unlock()
		return true
	}
	r.saved = true
	store := r.store
	r.mu.Unlock()
	if r.owner != nil {
		r.owner.forget(r.requestID)
	}
	defer r.release()
	if store == nil {
		store = DefaultStore
	}
	clientRequest := r.buildClientRequest()
	clientResponse := r.buildClientResponse()

	upstreamAttempts := []any{}
	upstreamRequestBytes := 0
	var bestModelReply *Obj
	r.mu.Lock()
	orderedEntries := make([]*Obj, 0, len(r.attemptOrder))
	for _, aid := range r.attemptOrder {
		orderedEntries = append(orderedEntries, r.attempts[aid])
	}
	r.mu.Unlock()

	for _, entry := range orderedEntries {
		reqObj := get(entry, "request")
		if reqObj != nil {
			upstreamRequestBytes += len([]byte(pyDumps(get(reqObj, "body"), -1)))
		}
		rawChunks, _ := entry.Get("raw_chunks")
		assembled := AssemblePayload(get(entry, "raw_response"), asList(rawChunks))
		response := NewObj()
		response.Set("status_code", get(entry, "response_status_code"))
		response.Set("headers", getOr(entry, "response_headers", NewObj()))
		for _, k := range []string{"text", "reasoning", "tool_calls", "finish_reason", "usage"} {
			v, _ := assembled.Get(k)
			response.Set(k, v)
		}
		response.Set("raw_response", get(entry, "raw_response"))
		if truthy(rawChunks) {
			response.Set("raw_chunks", rawChunks)
		} else {
			response.Set("raw_chunks", nil)
		}
		response.Set("raw_error_body", get(entry, "raw_error_body"))
		attempt := NewObj()
		for _, k := range []string{"attempt_id", "attempt_number", "backend", "model", "key", "streaming", "started_at", "ended_at", "duration_ms", "outcome", "reason", "status_code", "error"} {
			attempt.Set(k, getOr(entry, k, nil))
		}
		attempt.Set("request", reqObj)
		attempt.Set("response", response)
		upstreamAttempts = append(upstreamAttempts, attempt)
		if get(entry, "outcome") == "完成" || (bestModelReply == nil &&
			(truthy(get(assembled, "text")) || truthy(get(assembled, "reasoning")) || truthy(get(assembled, "tool_calls")))) {
			bestModelReply = assembled
		}
	}

	if bestModelReply == nil {
		bestModelReply = NewObj()
		bestModelReply.Set("text", get(clientResponse, "text"))
		bestModelReply.Set("reasoning", get(clientResponse, "reasoning"))
		bestModelReply.Set("tool_calls", get(clientResponse, "tool_calls"))
		bestModelReply.Set("finish_reason", orElse(get(clientResponse, "finish_reason"), snapGet(reportSnapshot, "finish_reason", "")))
		bestModelReply.Set("usage", orElse(get(clientResponse, "usage"), snapGet(reportSnapshot, "usage", nil)))
	}

	modelResponse := NewObj()
	modelResponse.Set("text", get(bestModelReply, "text"))
	modelResponse.Set("reasoning", get(bestModelReply, "reasoning"))
	modelResponse.Set("tool_calls", get(bestModelReply, "tool_calls"))
	modelResponse.Set("finish_reason", orElse(get(bestModelReply, "finish_reason"), snapGet(reportSnapshot, "finish_reason", "")))
	modelResponse.Set("usage", orElse(get(bestModelReply, "usage"), snapGet(reportSnapshot, "usage", nil)))
	modelResponse.Set("text_chars", int64(pyLen(get(bestModelReply, "text"))))
	modelResponse.Set("reasoning_chars", int64(pyLen(get(bestModelReply, "reasoning"))))

	reqParams := orElse(snapGet(reportSnapshot, "params", nil), NewObj())
	summary := NewObj()
	summary.Set("request_id", r.requestID)
	summary.Set("captured_at", orElse(snapGet(reportSnapshot, "received_at", nil), UTCNow()))
	summary.Set("ended_at", orElse(snapGet(reportSnapshot, "ended_at", nil), UTCNow()))
	summary.Set("duration_ms", snapGet(reportSnapshot, "duration_ms", nil))
	summary.Set("method", r.method)
	summary.Set("path", r.path)
	r.mu.Lock()
	sourceProtocol := r.sourceProtocol
	r.mu.Unlock()
	summary.Set("protocol", ProtocolLabelFromPath(r.path, sourceProtocol))
	summary.Set("backend", snapGet(reportSnapshot, "backend", ""))
	summary.Set("requested_model", snapGet(reportSnapshot, "requested_model", ""))
	summary.Set("model", snapGet(reportSnapshot, "model", ""))
	summary.Set("request_type", snapGet(reportSnapshot, "request_type", ""))
	summary.Set("source", snapGet(reportSnapshot, "source", ""))
	summary.Set("status_code", snapGet(reportSnapshot, "status_code", int64(r.clientResponseStatus)))
	summary.Set("outcome", snapGet(reportSnapshot, "outcome", ""))
	summary.Set("finish_reason", get(modelResponse, "finish_reason"))
	summary.Set("attempt_count", int64(len(upstreamAttempts)))
	summary.Set("max_output_tokens", get(reqParams, "max_output_tokens"))
	summary.Set("thinking_label", orElse(get(reqParams, "thinking_label"), ""))
	summary.Set("search_enabled", truthy(get(reqParams, "search_enabled")))
	summary.Set("request_params", reqParams)
	summary.Set("usage", snapGet(reportSnapshot, "usage", nil))

	document := NewObj()
	document.Set("schema_version", int64(1))
	document.Set("summary", summary)
	document.Set("model_response", modelResponse)
	document.Set("upstream_attempts", upstreamAttempts)
	document.Set("client_request", clientRequest)
	document.Set("client_response", clientResponse)

	meta := NewObj()
	for _, k := range metaKeys {
		meta.Set(k, getOr(summary, k, nil))
	}
	meta.Set("response_chars", get(modelResponse, "text_chars"))
	meta.Set("reasoning_chars", get(modelResponse, "reasoning_chars"))
	meta.Set("tool_calls_count", int64(pyLen(get(modelResponse, "tool_calls"))))
	meta.Set("upstream_request_bytes", int64(upstreamRequestBytes))
	meta.Set("size_bytes", int64(0))

	return store.Save(r.requestID, document, meta)
}

// release 对应 finalize_and_save 的 finally 块：无论成功与否都释放抓包内容。
func (r *Record) release() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clientReqChunks = nil
	r.clientRespChunks = nil
	r.attempts = map[string]*Obj{}
	r.attemptOrder = nil
}

func snapGet(snapshot map[string]any, key string, def any) any {
	if v, ok := snapshot[key]; ok {
		return v
	}
	return def
}

// errorTypeName 近似 Python 的 type(error).__name__（去掉包名与指针标记）。
func errorTypeName(err error) string {
	t := reflect.TypeOf(err)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil {
		return "error"
	}
	if name := t.Name(); name != "" {
		return name
	}
	return t.String()
}
