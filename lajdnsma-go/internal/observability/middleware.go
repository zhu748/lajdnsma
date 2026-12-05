package observability

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"lajdnsma-go/internal/core"
)

// 本文件对应 request_reporting.py 的 RequestReportingMiddleware（ASGI → net/http）。

// maxInboundBodyBytes 对应中间件里最多累积 262144 字节请求体用于解析模型与参数。
const maxInboundBodyBytes = 262144

// TrackHTTP 对应 RequestReportingMiddleware：为可上报的请求建立报告、跟踪请求体与响应，
// 请求结束时发出“请求结束：…”日志并把记录写入 Default 注册表。
func TrackHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		scope := HTTPScope{Type: "http", Method: req.Method, Path: req.URL.Path, QueryString: req.URL.RawQuery, Headers: headerMap(req.Header)}
		if !ShouldReport(scope) {
			next.ServeHTTP(w, req)
			return
		}
		report := NewRequestReportWithScope(scope, "")
		ctx := WithReport(req.Context(), report)
		req = req.WithContext(ctx)
		if req.Body != nil {
			req.Body = &trackingBody{ReadCloser: req.Body, report: report, ctx: ctx}
		}
		Default.Start(report)
		report.Event(ctx, "收到请求", nil)
		rw := &trackingResponseWriter{ResponseWriter: w, report: report, ctx: ctx}
		finish := func() {
			report.Capture(nil, true)
			disconnected := rw.writeErr != nil || req.Context().Err() != nil
			report.SetComplete(!disconnected)
			if disconnected {
				report.SetDisconnected()
			}
			report.Emit(ctx)
		}
		defer func() {
			if rec := recover(); rec != nil {
				if rec == http.ErrAbortHandler {
					report.SetDisconnected()
				} else {
					report.SetTerminalFailure()
				}
				report.Emit(ctx)
				panic(rec)
			}
		}()
		next.ServeHTTP(rw, req)
		finish()
	})
}

// headerMap 把 http.Header 转成单值映射（多值以 ", " 连接），供 debug_capture 与 HTTPScope 使用。
func headerMap(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		out[k] = strings.Join(vals, ", ")
	}
	return out
}

// trackingBody 对应 observe_receive：读取请求体时累积字节（上限 262144），
// 读完时解析 JSON 并回填 requested_model / model / request_stream 与客户端参数。
type trackingBody struct {
	io.ReadCloser
	report   *RequestReport
	ctx      context.Context
	inbound  []byte
	finished bool
}

func (b *trackingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		chunk := p[:n]
		if capture := b.report.DebugCaptureInstance(); capture != nil {
			capture.AppendClientRequestBytes(chunk)
		}
		if len(b.inbound) < maxInboundBodyBytes {
			remaining := maxInboundBodyBytes - len(b.inbound)
			if n > remaining {
				chunk = chunk[:remaining]
			}
			b.inbound = append(b.inbound, chunk...)
		}
	}
	if err == io.EOF && !b.finished {
		b.finished = true
		b.report.observeInboundBody(b.inbound)
		b.inbound = nil
	}
	return n, err
}

// observeInboundBody 对应 json.loads(inbound) + isinstance(body, dict) 分支；解析失败静默。
func (r *RequestReport) observeInboundBody(inbound []byte) {
	payload, err := core.Unmarshal(inbound)
	if err != nil {
		return
	}
	body, ok := payload.(map[string]any)
	if !ok {
		return
	}
	r.ObserveRequestBody(body, extractClientRequestParams(body, r.Path()))
}

// trackingResponseWriter 对应 observe_send：记录响应开始、抓取响应体并维护“正在输出”阶段。
type trackingResponseWriter struct {
	http.ResponseWriter
	report   *RequestReport
	ctx      context.Context
	started  bool
	writeErr error
}

// ensureStart 对应 http.response.start：写入状态、强制 x-request-id 头、记录 media_type。
func (w *trackingResponseWriter) ensureStart(status int) {
	if w.started {
		return
	}
	w.started = true
	header := w.Header()
	header.Del("X-Request-Id")
	header.Add("X-Request-Id", w.report.RequestID())
	mediaType := strings.SplitN(header.Get("Content-Type"), ";", 2)[0]
	w.report.SetStatus(status)
	w.report.SetMediaType(mediaType)
	if capture := w.report.DebugCaptureInstance(); capture != nil {
		capture.SetClientResponseStart(status, headerMap(header), mediaType)
	}
}

func (w *trackingResponseWriter) WriteHeader(status int) {
	w.ensureStart(status)
	w.ResponseWriter.WriteHeader(status)
	w.report.AfterClientSend(w.ctx)
}

func (w *trackingResponseWriter) Write(p []byte) (int, error) {
	if !w.started {
		w.ensureStart(http.StatusOK)
	}
	w.captureChunk(p, false)
	w.report.BeforeClientSend()
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		w.writeErr = err
	}
	w.report.AfterClientSend(w.ctx)
	return n, err
}

// captureChunk 对应 http.response.body：先交给 debug_capture，再交给 report.capture（异常只置 capture_truncated）。
func (w *trackingResponseWriter) captureChunk(chunk []byte, final bool) {
	if len(chunk) > 0 {
		if capture := w.report.DebugCaptureInstance(); capture != nil {
			capture.AppendClientResponseBytes(chunk)
		}
	}
	w.report.Capture(chunk, final)
}

// Flush 透传；未写头时等价于隐式 200 开始响应。
func (w *trackingResponseWriter) Flush() { _ = w.FlushError() }

func (w *trackingResponseWriter) FlushError() error {
	if !w.started {
		w.ensureStart(http.StatusOK)
	}
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.writeErr = err
	}
	return err
}

// Unwrap 供 http.ResponseController 访问底层写入器。
func (w *trackingResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// DebugCaptureInstance 返回当前请求的调试抓取器（未启用时为 nil）。
func (r *RequestReport) DebugCaptureInstance() *requestCapture {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.debugCapture
}

// BeforeClientSend 对应 send 前的检查：已有工具调用且尚未记录首个输出时间时记录之。
func (r *RequestReport) BeforeClientSend() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.toolIDs) > 0 && r.firstOutputMS == nil {
		ms := r.elapsedLocked()
		r.firstOutputMS = &ms
	}
}

// AfterClientSend 对应 send 后的检查：已有首个输出且阶段仍非输出/终态时进入“正在输出”。
func (r *RequestReport) AfterClientSend(ctx context.Context) {
	r.mu.Lock()
	outputStarted := r.firstOutputMS != nil
	switch r.stage {
	case "正在输出", "成功", "失败", "中断":
		outputStarted = false
	}
	if outputStarted {
		r.stage = "正在输出"
	}
	r.mu.Unlock()
	if outputStarted {
		r.Event(ctx, "开始返回有效内容", nil)
	}
}
