package orchestrator

import (
	"context"
	"fmt"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// keyPreview 对应 Python 的 format_key_id / cache_key[:8]。
func keyPreview(key string) string {
	if key == "" {
		return ""
	}
	return redact.KeyID(key)
}

// cacheKeyPrefix 对应 cache_key[:8]。
func cacheKeyPrefix(cacheKey string) string {
	if len(cacheKey) <= 8 {
		return cacheKey
	}
	return cacheKey[:8]
}

// logRequestStart 对应 log_request_start。
func logRequestStart(ctx context.Context, apiKey, requestType, model, label string) {
	preview := keyPreview(apiKey)
	if label == "" {
		label = "请求开始"
	}
	logging.Infof(ctx, fmt.Sprintf("%s，使用密钥：%s", label, preview),
		"key", preview, "request_type", requestType, "model", model)
}

// logRequestSuccess 对应 log_request_success。
func logRequestSuccess(ctx context.Context, apiKey, requestType, model, label string) {
	if label == "" {
		label = "请求成功"
	}
	logging.Infof(ctx, label, "key", keyPreview(apiKey), "request_type", requestType, "model", model)
}

// logRequestFailure 对应 log_request_failure。
func logRequestFailure(ctx context.Context, apiKey, requestType, model, errorDetail, label string) {
	if label == "" {
		label = "请求失败"
	}
	logging.Errorf(ctx, fmt.Sprintf("%s: %s", label, errorDetail),
		"key", keyPreview(apiKey), "request_type", requestType, "model", model, "upstream_error", true)
}

// logEmptyResponseCount 对应 log_empty_response_count（默认标签「空响应次数」）。
func logEmptyResponseCount(ctx context.Context, apiKey, requestType, model string, count, maxCount int, label string) {
	if label == "" {
		label = "空响应次数"
	}
	logging.Warnf(ctx, fmt.Sprintf("%s: %d/%d", label, count, maxCount),
		"key", keyPreview(apiKey), "request_type", requestType, "model", model)
}

// ---- 小工具 ----

// floatPtr / intPtr 便于构造指针字面量。
func floatPtr(v float64) *float64 { return &v }

func intPtr(v int) *int { return &v }

func boolPtr(v bool) *bool { return &v }

func stringPtr(v string) *string { return &v }

// marshalString 对应 dump_json_response：序列化失败时返回空串（Python 侧会抛异常）。
func marshalString(value any) string {
	body, err := core.MarshalJSON(value)
	if err != nil {
		return ""
	}
	return string(body)
}
