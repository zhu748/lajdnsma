// Package upstreamerr 对应 app/utils/error_handling.py 与 errors.py：
// 上游错误分类、客户端错误文案、错误响应体。
package upstreamerr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/stealth"
)

// Kind 描述失败来源。
type Kind string

const (
	KindHTTP    Kind = "http"
	KindTimeout Kind = "timeout"
	KindConnect Kind = "connect"
	KindOther   Kind = "other"
)

// UpstreamError 是上游请求失败；StatusCode 为 0 表示请求未得到响应。
type UpstreamError struct {
	StatusCode int
	Body       []byte
	RetryAfter string
	Kind       Kind
	Err        error
	Op         string
}

func New(status int, body []byte) *UpstreamError {
	return &UpstreamError{StatusCode: status, Body: body, Kind: KindHTTP}
}

// FromResponse keeps the status and retry hint even if reading the body failed.
func FromResponse(resp *http.Response, body []byte, readErr error) *UpstreamError {
	err := New(resp.StatusCode, body)
	err.RetryAfter = resp.Header.Get("Retry-After")
	err.Err = readErr
	return err
}

// FromGooglePayload recognizes an error carried in a successful HTTP response.
// A streamed status can arrive after the upstream has sent its response headers.
func FromGooglePayload(payload map[string]any) *UpstreamError {
	detail := core.GetMap(payload, "error")
	if len(detail) == 0 {
		return nil
	}
	status, _ := core.AsInt(detail["code"])
	if status < 400 || status > 599 {
		switch core.GetString(detail, "status") {
		case "INVALID_ARGUMENT", "FAILED_PRECONDITION", "OUT_OF_RANGE":
			status = http.StatusBadRequest
		case "UNAUTHENTICATED":
			status = http.StatusUnauthorized
		case "PERMISSION_DENIED":
			status = http.StatusForbidden
		case "NOT_FOUND":
			status = http.StatusNotFound
		case "RESOURCE_EXHAUSTED":
			status = http.StatusTooManyRequests
		case "UNAVAILABLE":
			status = http.StatusServiceUnavailable
		case "DEADLINE_EXCEEDED":
			status = http.StatusGatewayTimeout
		default:
			status = http.StatusBadGateway
		}
	}
	body, _ := json.Marshal(map[string]any{"error": detail})
	return New(status, body)
}

// Wrap 把任意错误归类为超时 / 连接 / 其他。
func Wrap(err error) *UpstreamError {
	ue := &UpstreamError{Err: err, Kind: KindOther}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		ue.Kind = KindTimeout
	case isTimeout(err):
		ue.Kind = KindTimeout
	case isConnect(err):
		ue.Kind = KindConnect
	}
	return ue
}

func isTimeout(err error) bool {
	var ne netError
	if errors.As(err, &ne) {
		return ne.Timeout()
	}
	return false
}

type netError interface {
	error
	Timeout() bool
}

func isConnect(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection refused") || strings.Contains(msg, "dial tcp") ||
		strings.Contains(msg, "no such host") || strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "tls handshake") || strings.Contains(msg, "eof")
}

func (e *UpstreamError) Error() string {
	if e.Err != nil {
		if e.StatusCode > 0 {
			return fmt.Sprintf("HTTP %d: %s: %v", e.StatusCode, redact.SanitizeKeyString(string(e.Body)), e.Err.Error())
		}
		return e.Err.Error()
	}
	return fmt.Sprintf("HTTP %d: %s", e.StatusCode, redact.SanitizeKeyString(string(e.Body)))
}

func (e *UpstreamError) Unwrap() error { return e.Err }

// ParsedBody 解析上游 JSON 错误体。
func (e *UpstreamError) ParsedBody() map[string]any {
	if len(e.Body) == 0 {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(e.Body, &m); err != nil {
		return nil
	}
	return m
}

// FailureKind 分类：quota / dead / transient。
func Classify(err error) string {
	var ue *UpstreamError
	if !errors.As(err, &ue) {
		return "transient"
	}
	status := ue.StatusCode
	// 兼容 "UpstreamError 里再包一层 UpstreamError" 的形态：取链上第一个真实状态码。
	for status == 0 && ue.Err != nil {
		var inner *UpstreamError
		if !errors.As(ue.Err, &inner) {
			break
		}
		ue = inner
		status = inner.StatusCode
	}
	switch status {
	case 429:
		return "quota"
	case 401, 403:
		return "dead"
	}
	return "transient"
}

// ExtractRetryDelay 解析 error.details[].retryDelay，夹在 [5, 3600] 秒。
// 与 Python _extract_retry_delay_from_body 一致（error_handling.py:180-197）：
// strip+lower 后按后缀 ms/s/m/h 分派，数值部分用 float() 语义解析
// （接受 +5 / 1e3 / 5. / .5 / inf；nan 的 `> 0` 为假而跳过），
// 解析失败或非正值继续看下一条 detail。
func ExtractRetryDelay(body map[string]any) *float64 {
	if body == nil {
		return nil
	}
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil {
		return nil
	}
	details, _ := errObj["details"].([]any)
	for _, d := range details {
		dm, _ := d.(map[string]any)
		if dm == nil {
			continue
		}
		s, _ := dm["retryDelay"].(string)
		v, ok := parsePythonFloatWithUnit(strings.ToLower(strings.TrimSpace(s)))
		if !ok || !(v > 0) {
			continue
		}
		v = math.Max(5, math.Min(3600, v))
		return &v
	}
	return nil
}

func parseRetryAfter(raw string, now time.Time) *float64 {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil
	}
	var seconds float64
	if delay, err := strconv.ParseUint(value, 10, 64); err == nil {
		seconds = float64(delay)
	} else {
		retryAt, err := http.ParseTime(value)
		if err != nil || !retryAt.After(now) {
			return nil
		}
		seconds = math.Ceil(retryAt.Sub(now).Seconds())
	}
	seconds = math.Max(5, math.Min(3600, seconds))
	return &seconds
}

// parsePythonFloatWithUnit 对应 “float(raw[:-k]) × 单位系数”。
func parsePythonFloatWithUnit(raw string) (float64, bool) {
	mult := 1.0
	switch {
	case strings.HasSuffix(raw, "ms"):
		raw, mult = raw[:len(raw)-2], 1.0/1000.0
	case strings.HasSuffix(raw, "s"):
		raw, mult = raw[:len(raw)-1], 1.0
	case strings.HasSuffix(raw, "m"):
		raw, mult = raw[:len(raw)-1], 60.0
	case strings.HasSuffix(raw, "h"):
		raw, mult = raw[:len(raw)-1], 3600.0
	}
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, false
	}
	return v * mult, true
}

// Summarize 提取脱敏摘要："msg | status=X | quota=METRIC"。
func Summarize(status int, body map[string]any) string {
	_ = status
	if body == nil {
		return ""
	}
	errObj, _ := body["error"].(map[string]any)
	if errObj == nil {
		return ""
	}
	var parts []string
	if msg, _ := errObj["message"].(string); msg != "" {
		parts = append(parts, redact.SanitizeKeyString(msg))
	}
	if st, _ := errObj["status"].(string); st != "" {
		parts = append(parts, "status="+st)
	}
	if details, ok := errObj["details"].([]any); ok {
		for _, d := range details {
			dm, _ := d.(map[string]any)
			if dm == nil {
				continue
			}
			quota, _ := dm["quotaMetric"].(string)
			if quota == "" {
				quota, _ = dm["quotaId"].(string)
			}
			if quota != "" {
				parts = append(parts, "quota="+quota)
			}
		}
	}
	summary := strings.Join(parts, " | ")
	if len([]rune(summary)) > 400 {
		summary = string([]rune(summary)[:397]) + "..."
	}
	return summary
}

// FailureSink 由 keypool 实现：记录失败类别并安排冷却。
type FailureSink interface {
	RecordFailureKind(key, kind string)
	MarkFailure(key string, status int, cooldown *float64, reason string) float64
}

// Handle 对应 handle_gemini_error：记录类别/冷却并返回脱敏后的客户端错误文案。
func Handle(ctx context.Context, err error, key string, sink FailureSink) string {
	if key != "" && sink != nil {
		sink.RecordFailureKind(key, Classify(err))
	}
	ue := asUpstream(err)
	keyForLog := redact.KeyID(key)

	if ue != nil && ue.Kind == KindHTTP {
		body := ue.ParsedBody()
		var retryDelay *float64
		if ue.StatusCode == http.StatusTooManyRequests || ue.StatusCode == http.StatusServiceUnavailable {
			retryDelay = ExtractRetryDelay(body)
			if headerDelay := parseRetryAfter(ue.RetryAfter, time.Now()); headerDelay != nil &&
				(retryDelay == nil || *headerDelay > *retryDelay) {
				retryDelay = headerDelay
			}
		}
		summary := Summarize(ue.StatusCode, body)
		if sink != nil && key != "" {
			switch {
			case ue.StatusCode == 429, ue.StatusCode == 401, ue.StatusCode == 403,
				ue.StatusCode == 503 && retryDelay != nil:
				var reason string
				if (ue.StatusCode == 401 || ue.StatusCode == 403) && summary != "" {
					reason = summary
				}
				sink.MarkFailure(key, ue.StatusCode, retryDelay, reason)
			}
		}
		logExtra := []any{"key", keyForLog, "status_code", ue.StatusCode}
		switch ue.StatusCode {
		case 400:
			switch {
			case body == nil:
				msg := "400 请求参数错误：上游未返回有效 JSON"
				logging.Warnf(ctx, msg, logExtra...)
				return msg
			default:
				errObj, ok := body["error"].(map[string]any)
				if !ok {
					msg := "400 请求参数错误：上游响应结构异常"
					logging.Warnf(ctx, msg, logExtra...)
					return msg
				}
				if errObj["code"] == "invalid_argument" {
					logging.Errorf(ctx, keyForLog+" → 无效参数", logExtra...)
					return "请求参数无效"
				}
				detail, _ := errObj["message"].(string)
				if detail == "" {
					detail = "Bad Request"
				}
				msg := "400 请求参数错误：" + redact.SanitizeKeyString(detail)
				logging.Warnf(ctx, msg, logExtra...)
				return msg
			}
		case 403:
			msg := "访问被拒绝，请检查密钥权限和服务开通状态"
			if summary != "" {
				logging.Errorf(ctx, msg+": "+summary, logExtra...)
			} else {
				logging.Errorf(ctx, msg, logExtra...)
			}
			return msg
		case 429:
			msg := "请求受限或配额已耗尽"
			if retryDelay != nil {
				msg += fmt.Sprintf("，建议等待 %.0f 秒后重试", *retryDelay)
			}
			if summary != "" {
				logging.Warnf(ctx, msg+": "+summary, logExtra...)
			} else {
				logging.Warnf(ctx, msg, logExtra...)
			}
			return msg
		case 500:
			msg := "上游服务内部错误"
			logWithSummary(ctx, logging.Warning, msg, summary, logExtra)
			return msg
		case 503:
			msg := "上游服务暂时不可用"
			logWithSummary(ctx, logging.Warning, msg, summary, logExtra)
			return msg
		default:
			msg := fmt.Sprintf("上游 HTTP 请求失败：状态码 %d", ue.StatusCode)
			detail := summary
			if detail == "" {
				detail = redact.SanitizeKeyString(ue.Error())
			}
			logging.Warnf(ctx, msg+" - "+detail, logExtra...)
			return msg
		}
	}

	sanitized := redact.SanitizeKeyString(errText(err))
	if ue != nil && ue.Kind == KindTimeout {
		logging.Warnf(ctx, "上游请求超时: "+sanitized, "key", keyForLog)
		return "上游请求超时"
	}
	if ue != nil && ue.Kind == KindConnect {
		logging.Warnf(ctx, "连接上游服务失败: "+sanitized, "key", keyForLog)
		return "连接上游服务失败"
	}
	msg := "未预期错误：" + sanitized
	logging.Errorf(ctx, msg, "key", keyForLog)
	return msg
}

func logWithSummary(ctx context.Context, level logging.Level, msg, summary string, extra []any) {
	if summary != "" {
		logging.Default.Log(ctx, level, msg+": "+summary, extra...)
	} else {
		logging.Default.Log(ctx, level, msg, extra...)
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func asUpstream(err error) *UpstreamError {
	var ue *UpstreamError
	if errors.As(err, &ue) {
		return ue
	}
	if err == nil {
		return nil
	}
	return Wrap(err)
}

// Translate 对应 translate_error。
func Translate(msg string) string {
	l := strings.ToLower(msg)
	switch {
	case strings.Contains(l, "quota exceeded") || strings.Contains(l, "resource_exhausted"):
		return "请求受限或配额已耗尽"
	case strings.Contains(l, "invalid argument") || strings.Contains(l, "invalid_argument"):
		return "请求参数无效"
	case strings.Contains(l, "internal server error"):
		return "上游服务内部错误"
	case strings.Contains(l, "service unavailable") || strings.Contains(l, "unavailable"):
		return "上游服务暂时不可用"
	}
	return msg
}

// ---- 错误响应体（对应 app/utils/errors.py） ----

// OpenAIErrorResponse 对应 openai_error_response。
func OpenAIErrorResponse(message string, statusCode int, errorType string, code any) map[string]any {
	if errorType == "" {
		errorType = "server_error"
	}
	if code == nil {
		code = strconv.Itoa(statusCode)
	}
	return map[string]any{
		"error": map[string]any{"message": message, "type": errorType, "param": nil, "code": code},
	}
}

// GeminiErrorResponse 对应 gemini_error_response。
func GeminiErrorResponse(message string, statusCode int, status string) map[string]any {
	if status == "" {
		status = "INVALID_ARGUMENT"
	}
	return map[string]any{"error": map[string]any{"code": statusCode, "message": message, "status": status}}
}

// AnthropicErrorResponse 对应 anthropic_error_response。
func AnthropicErrorResponse(message, errorType string, statusCode int) map[string]any {
	if errorType == "" {
		switch {
		case statusCode == 401:
			errorType = "authentication_error"
		case statusCode == 403:
			errorType = "permission_error"
		case statusCode == 404:
			errorType = "not_found_error"
		case statusCode == 429:
			errorType = "rate_limit_error"
		case statusCode >= 500:
			errorType = "api_error"
		default:
			errorType = "invalid_request_error"
		}
	}
	return map[string]any{"type": "error", "error": map[string]any{"type": errorType, "message": message}}
}

// ResponsesErrorResponse 对应 responses_error_response。
func ResponsesErrorResponse(message string, statusCode int, code any) map[string]any {
	if code == nil {
		// Python: "code": code or str(status_code)
		code = strconv.Itoa(statusCode)
	}
	errorType := "server_error"
	switch {
	case statusCode == 429:
		errorType = "rate_limit_exceeded"
	case statusCode >= 400 && statusCode < 500:
		errorType = "invalid_request_error"
	}
	return map[string]any{
		"id": stealth.GenOpenAIResponseID(), "object": "response", "created_at": time.Now().Unix(), "status": "failed",
		"error":              map[string]any{"message": message, "type": errorType, "code": code},
		"incomplete_details": nil, "output": []any{}, "usage": map[string]any{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0},
	}
}

// BuildErrorResponse 对应 build_error_response：503 + 协议对应错误体。
func BuildErrorResponse(isGemini bool, model, content string, stream bool) (int, string, []byte) {
	_ = model
	var body map[string]any
	if isGemini {
		body = GeminiErrorResponse(content, 503, "UNAVAILABLE")
	} else {
		body = OpenAIErrorResponse(content, 503, "server_error", nil)
	}
	b, _ := jsonMarshalNoEscape(body)
	if stream {
		return 503, "text/event-stream", append(append([]byte("data: "), b...), '\n', '\n')
	}
	return 503, "application/json", b
}

func jsonMarshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
