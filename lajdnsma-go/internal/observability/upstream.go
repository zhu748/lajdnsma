package observability

import (
	"context"
	"errors"
	"fmt"
	"io"

	"lajdnsma-go/internal/core"
)

// 本文件对应 app/utils/upstream_reporting.py：上游调用观测、请求参数记录与 SDK 调用跟踪。

// Attempt 对应 upstream_reporting.Attempt：一次上游调用的观测句柄；ctx 中没有报告时为空句柄。
type Attempt struct {
	report *RequestReport
	record *AttemptRecord
}

// NewAttempt 对应 Attempt(backend, model="", key="", streaming=False)：报告取自 ctx。
// 返回后调用方应用 ObserveUpstream(ctx, attempt.ID()) 把尝试标记为当前尝试（对应 _current_attempt.set）。
func NewAttempt(ctx context.Context, backend, model, key string, streaming bool) *Attempt {
	a := &Attempt{report: ReportFrom(ctx)}
	if a.report != nil {
		a.record = a.report.BeginAttempt(ctx, backend, model, key, streaming)
	}
	return a
}

// BeginUpstream 组合 NewAttempt 与 ObserveUpstream，返回携带当前尝试 ID 的新 ctx 与尝试句柄。
func BeginUpstream(ctx context.Context, backend, model, key string, streaming bool) (context.Context, *Attempt) {
	attempt := NewAttempt(ctx, backend, model, key, streaming)
	if attempt.ID() != "" {
		ctx = ObserveUpstream(ctx, attempt.ID())
	}
	return ctx, attempt
}

// Report 返回所属报告。
func (a *Attempt) Report() *RequestReport {
	if a == nil {
		return nil
	}
	return a.report
}

// Record 返回尝试记录（空句柄为 nil）。
func (a *Attempt) Record() *AttemptRecord {
	if a == nil {
		return nil
	}
	return a.record
}

// ID 返回尝试 ID；空句柄返回空串。
func (a *Attempt) ID() string {
	if a == nil || a.record == nil {
		return ""
	}
	return a.record.AttemptID
}

// Observe 对应 Attempt.observe(value)：用一条上游载荷更新尝试记录。
// value 可为 map、*core.GeminiResponse 或实现 ResponseData() 的对象；embedding 列表适配器被跳过。
func (a *Attempt) Observe(ctx context.Context, value any) {
	if a == nil || a.record == nil {
		return
	}
	if isEmbeddingList(value) {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	func() {
		defer func() {
			if recover() != nil {
				a.record.ObservationIncomplete = true
			}
		}()
		a.report.ObserveAttempt(ctx, a.record, value)
	}()
}

// Finish 对应 Attempt.finish(error=None)：结算上游调用。
func (a *Attempt) Finish(ctx context.Context, err error) {
	if a == nil || a.record == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	a.report.EndAttempt(ctx, a.record, err)
}

// isEmbeddingList 对应 getattr(value, "object", None) == "list"。
func isEmbeddingList(value any) bool {
	if m, ok := value.(map[string]any); ok {
		return core.AsString(m["object"]) == "list"
	}
	return false
}

// RecordRequestParams 对应 record_request_params(updates)：把参数补充到当前报告及其当前上游尝试。
func RecordRequestParams(ctx context.Context, updates map[string]any) {
	report := ReportFrom(ctx)
	if report == nil || len(updates) == 0 {
		return
	}
	func() {
		defer func() { recover() }()
		report.RecordParams(ctx, updates, nil)
	}()
}

// RouteRequest 对应 route_request(backend, request)：写入路由字段并记录“路由确定”事件。
func RouteRequest(ctx context.Context, backend string, request *core.Request) {
	report := ReportFrom(ctx)
	if report == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	model, stream := "", false
	if request != nil {
		model = request.Model
		stream = request.Stream
	}
	report.SetRoute(backend, model, stream)
	if request != nil {
		func() {
			defer func() { recover() }()
			RecordRequestParams(ctx, extractRequestObjectParams(request))
		}()
	}
	report.Event(ctx, "路由确定", map[string]any{"backend": backend, "model": report.Model()})
}

// ---- tracked_sdk_call ----

// SDKStream 是 tracked_sdk_call 流式分支所包装的数据源。
type SDKStream interface {
	// Next 返回下一条数据；结束时返回 io.EOF。
	Next() (any, error)
	Close() error
}

// SDKCallOptions 对应 tracked_sdk_call(method, *, backend="Vertex AI", **kwargs) 的参数。
type SDKCallOptions struct {
	Backend     string         // 默认 "Vertex AI"
	Model       string         // kwargs["model"]
	Stream      bool           // kwargs["stream"]
	Config      map[string]any // kwargs["config"]
	MethodLabel string         // method 的限定名（如 "generate_content_stream"），默认 "sdk_call"
	Body        any            // 其余 kwargs（作为上游请求体记录）
}

// TrackedSDKCall 对应 tracked_sdk_call：非流式调用直接返回结果；
// 流式调用（opts.Stream 或方法名为 generate_content_stream）要求 call 返回 SDKStream，并返回包装后的 *TrackedStream。
func TrackedSDKCall(ctx context.Context, opts SDKCallOptions, call func(ctx context.Context) (any, error)) (any, error) {
	backend := opts.Backend
	if backend == "" {
		backend = "Vertex AI"
	}
	methodLabel := opts.MethodLabel
	if methodLabel == "" {
		methodLabel = "sdk_call"
	}
	streaming := opts.Stream || methodLabel == "generate_content_stream"
	attempt := NewAttempt(ctx, backend, opts.Model, "", streaming)
	if attempt.ID() != "" {
		ctx = ObserveUpstream(ctx, attempt.ID())
	}
	if opts.Config != nil {
		func() {
			defer func() { recover() }()
			RecordRequestParams(ctx, extractVertexUpstreamParams(opts.Config, opts.Model, "", false))
		}()
	}
	if HookRecordUpstreamRequest != nil {
		HookRecordUpstreamRequest(ctx, "SDK", backend+":"+methodLabel, nil, opts.Body)
	}
	finished := false
	defer func() {
		if !finished {
			if rec := recover(); rec != nil {
				attempt.Finish(ctx, fmt.Errorf("%v", rec))
				panic(rec)
			}
			attempt.Finish(ctx, nil)
		}
	}()
	result, err := call(ctx)
	if err != nil {
		recordSDKError(ctx, err)
		finished = true
		attempt.Finish(ctx, err)
		return nil, err
	}
	if !streaming {
		if HookRecordUpstreamResponseBody != nil {
			HookRecordUpstreamResponseBody(ctx, result, false)
		}
		attempt.Observe(ctx, result)
		finished = true
		attempt.Finish(ctx, nil)
		return result, nil
	}
	source, ok := result.(SDKStream)
	if !ok {
		attempt.Observe(ctx, result)
		finished = true
		attempt.Finish(ctx, nil)
		return result, nil
	}
	finished = true
	return &TrackedStream{ctx: ctx, source: source, attempt: attempt}, nil
}

// TrackedStream 对应 tracked_sdk_call 流式分支返回的 consume() 异步生成器。
type TrackedStream struct {
	ctx      context.Context
	source   SDKStream
	attempt  *Attempt
	done     bool
	finalErr error
}

// Next 读取下一条数据并观测；数据源结束（io.EOF）或出错时结算上游调用，之后继续返回同一结果。
func (s *TrackedStream) Next() (any, error) {
	if s.done {
		return nil, s.finalErr
	}
	chunk, err := s.source.Next()
	if err != nil {
		s.done = true
		s.finalErr = err
		failure := err
		if errors.Is(err, io.EOF) {
			failure = nil
		} else {
			recordSDKError(s.ctx, err)
		}
		_ = s.source.Close()
		s.attempt.Finish(s.ctx, failure)
		return nil, err
	}
	if HookRecordUpstreamResponseBody != nil {
		HookRecordUpstreamResponseBody(s.ctx, chunk, true)
	}
	s.attempt.Observe(s.ctx, chunk)
	return chunk, nil
}

// recordSDKError 对应 _record_sdk_error(fn, exc)。
func recordSDKError(ctx context.Context, exc error) {
	if HookRecordUpstreamError == nil {
		return
	}
	var statusCode *int
	if status, ok := errorStatusCode(exc); ok {
		statusCode = &status
	}
	headers, body := errorHTTPDetails(exc)
	rawBody := any(body)
	if rawBody == "" {
		rawBody = exc.Error()
	}
	HookRecordUpstreamError(ctx, statusCode, headers, errorTypeName(exc), exc.Error(), rawBody)
}

// httpErrorDetail 允许错误类型自带响应细节（对应 exc.response 的 status_code / headers / text）。
type httpErrorDetail interface {
	HTTPError() (status int, headers map[string]string, body string, ok bool)
}

func errorHTTPDetails(err error) (map[string]string, string) {
	var d httpErrorDetail
	if errors.As(err, &d) {
		if _, headers, body, ok := d.HTTPError(); ok {
			return copyStringMap(headers), body
		}
	}
	return nil, ""
}
