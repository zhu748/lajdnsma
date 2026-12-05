package observability

import "context"

// 本文件是 debug_capture 记录原语的公开出口：未接线时全部是 no-op，
// 调用方（embedding / orchestrator / vertex）无需判断 Hook 是否为空。

// RecordUpstreamRequest 对应 record_upstream_request(method=, url=, headers=, body=)。
func RecordUpstreamRequest(ctx context.Context, method, url string, headers map[string]string, body any) {
	if HookRecordUpstreamRequest != nil {
		HookRecordUpstreamRequest(ctx, method, url, headers, body)
	}
}

// RecordUpstreamResponseBody 对应 record_upstream_response_body(body, is_stream=)。
func RecordUpstreamResponseBody(ctx context.Context, body any, isStream bool) {
	if HookRecordUpstreamResponseBody != nil {
		HookRecordUpstreamResponseBody(ctx, body, isStream)
	}
}

// RecordUpstreamError 对应 record_upstream_error(status_code=, headers=, error_type=, error_message=, raw_body=)。
func RecordUpstreamError(ctx context.Context, statusCode *int, headers map[string]string, errorType, errorMessage string, rawBody any) {
	if HookRecordUpstreamError != nil {
		HookRecordUpstreamError(ctx, statusCode, headers, errorType, errorMessage, rawBody)
	}
}

// DebugModeEnabled 对应 is_debug_mode_enabled()。
func DebugModeEnabled() bool { return isDebugModeEnabled() }
