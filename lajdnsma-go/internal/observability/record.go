package observability

import (
	"context"
	"net/http"

	"lajdnsma-go/internal/debugcapture"
)

type requestCapture struct {
	*debugcapture.Record
}

func (c *requestCapture) EnsureAttempt(attempt *AttemptRecord) {
	c.Record.EnsureAttempt(map[string]any{
		"attempt_id": attempt.AttemptID, "number": attempt.Number,
		"backend": attempt.Backend, "model": attempt.Model, "key": attempt.Key,
		"streaming": attempt.Streaming,
	})
}

func (c *requestCapture) FinishAttempt(attempt *AttemptRecord, err error) {
	c.Record.FinishAttempt(map[string]any{
		"attempt_id": attempt.AttemptID, "started_ms": attempt.StartedMS, "ended_ms": floatPtrAny(attempt.EndedMS),
		"outcome": attempt.Outcome, "reason": strPtrAny(attempt.Reason), "status_code": intPtrAny(attempt.StatusCode),
	}, err)
}

func captureAttempt(ctx context.Context) (*requestCapture, string) {
	id := AttemptFrom(ctx)
	if report := ReportFrom(ctx); report != nil && id != "" {
		return report.DebugCaptureInstance(), id
	}
	return nil, ""
}

// RecordUpstreamRequest 保存当前上游尝试的请求。
func RecordUpstreamRequest(ctx context.Context, method, url string, headers map[string]string, body any) {
	if capture, id := captureAttempt(ctx); capture != nil {
		capture.Record.RecordUpstreamRequest(id, method, url, headers, body)
	}
}

// RecordHTTPResponseMeta 保存当前上游尝试的 HTTP 响应状态和请求头。
func RecordHTTPResponseMeta(ctx context.Context, resp *http.Response) {
	if capture, id := captureAttempt(ctx); capture != nil {
		capture.RecordUpstreamResponseMeta(id, resp.StatusCode, headerMap(resp.Header))
	}
}

// RecordHTTPResponseError 保存当前上游尝试的 HTTP 错误响应。
func RecordHTTPResponseError(ctx context.Context, resp *http.Response, body []byte) {
	if capture, id := captureAttempt(ctx); capture != nil {
		capture.Record.RecordUpstreamError(id, resp.StatusCode, headerMap(resp.Header), "HTTPStatusError", resp.Status, body)
	}
}

// RecordUpstreamResponseBody 保存当前上游尝试的响应或流式分片。
func RecordUpstreamResponseBody(ctx context.Context, body any, isStream bool) {
	if capture, id := captureAttempt(ctx); capture != nil {
		capture.Record.RecordUpstreamResponseBody(id, body, isStream)
	}
}

// RecordUpstreamError 保存当前上游尝试的错误。
func RecordUpstreamError(ctx context.Context, statusCode *int, headers map[string]string, errorType, errorMessage string, rawBody any) {
	if capture, id := captureAttempt(ctx); capture != nil {
		status := 0
		if statusCode != nil {
			status = *statusCode
		}
		capture.Record.RecordUpstreamError(id, status, headers, errorType, errorMessage, rawBody)
	}
}

// DebugModeEnabled 返回运行时调试开关。
func DebugModeEnabled() bool { return debugcapture.IsDebugModeEnabled() }
