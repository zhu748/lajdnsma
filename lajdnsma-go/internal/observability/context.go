// Package observability 对应 Python 侧：
//   - app/observability/context.py（请求报告 / 上游尝试上下文，本文件）
//   - app/utils/request_registry.py（registry.go）
//   - app/utils/request_reporting.py（report.go、middleware.go）
//   - app/utils/upstream_reporting.py（upstream.go）
//   - app/observability/payload_inspector.py（payload_inspector.go）
//
// Python 用 ContextVar（current_request_report / current_upstream_attempt）承载“当前请求报告”与
// “当前上游尝试”；Go 中二者都放在 context.Context 里，并实现 logging.ReportSource，
// 使 logging.Default.Log 自动补齐 request_id / path / model / attempt_id。
package observability

import (
	"context"

	"lajdnsma-go/internal/logging"
)

type ctxKey struct{}

// reportCtx 对应 current_request_report + current_upstream_attempt 两个 ContextVar 的当前值。
type reportCtx struct {
	report    *RequestReport
	attemptID string
}

func reportCtxFrom(ctx context.Context) *reportCtx {
	if ctx == nil {
		return nil
	}
	rc, _ := ctx.Value(ctxKey{}).(*reportCtx)
	return rc
}

// reportSource 是挂在 ctx 上、供 logging 读取的报告视图；attemptID 非空表示处于该上游尝试内部。
type reportSource struct {
	report    *RequestReport
	attemptID string
}

func (s reportSource) LogContext() (requestID, path, model, attemptID string) {
	if s.report != nil {
		requestID, path, model, _ = s.report.LogContext()
	}
	return requestID, path, model, s.attemptID
}

// UpdateEvent 供 logging 在写日志前回调（Python log() 会先执行 report.update_event(final_extra)）。
// logging.Manager.Log 目前只读取 LogContext；接入本方法后，经 logging.Infof 写出的日志也能驱动报告状态
// （model / cache_hit / coalesced / retry_delay / key_decision / model_fallback / usage_metadata 等）。
func (s reportSource) UpdateEvent(extra map[string]any) {
	if s.report != nil {
		s.report.UpdateEvent(extra)
	}
}

// LogContext 实现 logging.ReportSource：返回 request_id / path / model；裸报告不带 attempt_id
// （Python 只有进入 observe_upstream 装饰的上游调用后才设置 current_upstream_attempt）。
func (r *RequestReport) LogContext() (requestID, path, model, attemptID string) {
	if r == nil {
		return "", "", "", ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requestID, r.path, r.model, ""
}

// WithReport 对应 _current_request_report.set(report)：把请求报告挂到 ctx，
// 其后的 logging 调用自动带上 request_id / path / model。report 为 nil 时视为“无报告”。
func WithReport(ctx context.Context, report *RequestReport) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	src := reportSource{report: report}
	if report == nil {
		// 避免把类型化 nil 指针塞进接口：reportSource 自身对 nil 报告安全。
		src = reportSource{}
	}
	ctx = context.WithValue(ctx, ctxKey{}, &reportCtx{report: report})
	return logging.WithReport(ctx, src)
}

// ReportFrom 对应 get_current_request_report()。
func ReportFrom(ctx context.Context) *RequestReport {
	if rc := reportCtxFrom(ctx); rc != nil {
		return rc.report
	}
	return nil
}

// ObserveUpstream 对应 _current_attempt.set(attempt.record)：把 attemptID 标记为 ctx 中的当前上游尝试。
// 其后的日志自动附带 attempt_id，RecordRequestParams 会把参数写入该尝试记录。attemptID 为空表示清除。
func ObserveUpstream(ctx context.Context, attemptID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	var report *RequestReport
	if rc := reportCtxFrom(ctx); rc != nil {
		report = rc.report
	}
	src := reportSource{report: report, attemptID: attemptID}
	ctx = context.WithValue(ctx, ctxKey{}, &reportCtx{report: report, attemptID: attemptID})
	return logging.WithReport(ctx, src)
}

// AttemptFrom 对应 get_current_attempt()：返回当前上游尝试 ID（不在上游调用内时为空）。
func AttemptFrom(ctx context.Context) string {
	if rc := reportCtxFrom(ctx); rc != nil {
		return rc.attemptID
	}
	return ""
}

// setDefaultField 对应 final_extra.setdefault(key, value)；value 为空时不设置。
func setDefaultField(fields map[string]any, key string, value any) {
	if s, ok := value.(string); ok && s == "" {
		return
	}
	if _, exists := fields[key]; !exists {
		fields[key] = value
	}
}

// mergeExtra 对应 logging._merge_extra：extra 与 kwargs 合并（kwargs 覆盖），再以当前报告补默认字段。
func mergeExtra(ctx context.Context, extra map[string]any, kv []any) map[string]any {
	final := map[string]any{}
	for k, v := range extra {
		final[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		if k, ok := kv[i].(string); ok {
			final[k] = kv[i+1]
		}
	}
	if report := ReportFrom(ctx); report != nil {
		rid, path, model, _ := report.LogContext()
		setDefaultField(final, "request_id", rid)
		setDefaultField(final, "path", path)
		setDefaultField(final, "model", model)
		if aid := AttemptFrom(ctx); aid != "" {
			setDefaultField(final, "attempt_id", aid)
		}
	}
	return final
}

// Log 对应 app/utils/logging.py 的 log(level, message, extra=None, **kwargs)：
// 合并 extra 与 kwargs、以当前报告补默认字段、先把最终字段交给 report.update_event，再写日志。
// extra 与 kv 中的键按 Python 的 REPORT_FIELDS 语义原样进入日志条目。
func Log(ctx context.Context, level logging.Level, message string, extra map[string]any, kv ...any) logging.Entry {
	fields := mergeExtra(ctx, extra, kv)
	if report := ReportFrom(ctx); report != nil {
		report.UpdateEvent(fields)
	}
	return logging.Default.LogFields(level, message, fields)
}

// Debugf / Infof / Warnf / Errorf 是 logging 同名函数的“带报告联动”版本：
// 与 Python log() 一致，会先用日志字段驱动 report.update_event，再写日志。
func Debugf(ctx context.Context, msg string, kv ...any) logging.Entry {
	return Log(ctx, logging.Debug, msg, nil, kv...)
}

func Infof(ctx context.Context, msg string, kv ...any) logging.Entry {
	return Log(ctx, logging.Info, msg, nil, kv...)
}

func Warnf(ctx context.Context, msg string, kv ...any) logging.Entry {
	return Log(ctx, logging.Warning, msg, nil, kv...)
}

func Errorf(ctx context.Context, msg string, kv ...any) logging.Entry {
	return Log(ctx, logging.Error, msg, nil, kv...)
}

// RecordResponseUsage 对应 logging.record_response_usage：只向当前请求补充用量，不额外输出日志。
func RecordResponseUsage(ctx context.Context, usageMetadata map[string]any) {
	report := ReportFrom(ctx)
	if report == nil {
		return
	}
	if usageMetadata == nil {
		report.SetAuthoritativeUsageEmpty()
		return
	}
	if _, ok := any(usageMetadata).(map[string]any); ok {
		report.UpdateEvent(map[string]any{"usage_metadata": usageMetadata})
	}
}
