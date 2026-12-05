package observability

import (
	"context"
	"math"

	"lajdnsma-go/internal/redact"
)

// 本文件对应 request_reporting.py 的 update_event / record_params。

// UpdateEvent 对应 update_event(extra)：由日志字段驱动报告状态（模型、来源、阶段、权威用量）与时间线。
func (r *RequestReport) UpdateEvent(extra map[string]any) {
	if len(extra) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if truthy(extra["model"]) {
		r.model = pyStr(extra["model"])
	}
	if truthy(extra["cache_hit"]) {
		r.source = "缓存"
	}
	if truthy(extra["coalesced"]) {
		r.source = "复用"
		r.stage = "合并等待"
	}
	if delay, has := extra["retry_delay"]; has && delay != nil {
		if r.firstOutputMS == nil && r.upstreamActive == 0 {
			r.stage = "重试等待"
		}
		if d, ok := retryDelayNumber(delay); ok {
			var previous *AttemptRecord
			if n := len(r.attempts); n > 0 {
				previous = r.attempts[n-1]
			}
			reason := extra["reason"]
			if !truthy(reason) && previous != nil {
				reason = strPtrAny(previous.Reason)
			}
			if !truthy(reason) {
				reason = "上一批尝试未取得可用结果"
			}
			statusCode := extra["status_code"]
			if !truthy(statusCode) && previous != nil {
				statusCode = intPtrAny(previous.StatusCode)
			}
			attemptID := ""
			if previous != nil {
				attemptID = previous.AttemptID
			}
			r.appendEventLocked("重试退避", map[string]any{
				"retry_delay":         d,
				"reason":              reason,
				"attempt_id":          attemptID,
				"status_code":         statusCode,
				"next_attempt_number": r.attemptCount + 1,
			})
		}
	}
	switch extra["event"] {
	case "key_decision":
		r.appendEventLocked("密钥选择", map[string]any{
			"reason":              pyGet(extra, "reason"),
			"key":                 pyGet(extra, "key"),
			"decision":            pyGet(extra, "decision"),
			"next_attempt_number": r.attemptCount + 1,
		})
	case "model_fallback":
		r.appendEventLocked("路由回退", map[string]any{
			"reason":         pyGet(extra, "reason"),
			"previous_model": pyGet(extra, "previous_model"),
			"next_model":     pyGet(extra, "next_model"),
		})
	}
	r.terminalFail = r.terminalFail || truthy(extra["terminal_failure"])
	r.upstreamError = r.upstreamError || truthy(extra["upstream_error"])
	if um, ok := extra["usage_metadata"].(map[string]any); ok {
		for name, value := range ExtractUsageTokens(um, true) {
			r.tokens.maxAssign(name, value)
		}
		authoritative := r.tokens
		r.authoritativeUsage = &authoritative
	}
}

// pyGet 对应 dict.get(key, "")：键缺失时返回空串。
func pyGet(m map[string]any, key string) any {
	if v, ok := m[key]; ok {
		return v
	}
	return ""
}

// retryDelayNumber 对应 isinstance(delay, (int, float)) and not isinstance(delay, bool)
// and math.isfinite(delay) and delay >= 0；整数保持整数，浮点保持浮点。
func retryDelayNumber(v any) (any, bool) {
	switch t := v.(type) {
	case int:
		return t, t >= 0
	case int64:
		return int(t), t >= 0
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) || t < 0 {
			return nil, false
		}
		return t, true
	}
	return nil, false
}

// RecordParams 对应 record_params(updates, attempt=None)：合并请求参数，并同步到指定（或 ctx 中当前）上游尝试。
func (r *RequestReport) RecordParams(ctx context.Context, updates map[string]any, attempt *AttemptRecord) {
	if len(updates) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if attempt == nil {
		if id := AttemptFrom(ctx); id != "" {
			attempt = r.findAttemptLocked(id)
		}
	}
	r.recordParamsLocked(updates, attempt)
}

// recordParamsLocked 是 record_params 的主体；调用方必须持有 r.mu。
// attempt 为 nil 表示没有需要同步的上游尝试。
func (r *RequestReport) recordParamsLocked(updates map[string]any, attempt *AttemptRecord) {
	sanitized := make(map[string]any, len(updates))
	for k, v := range updates {
		sanitized[k] = v
	}
	if tc, ok := sanitized["tool_choice"].(string); ok {
		sanitized["tool_choice"] = runePrefix(redact.RedactLogText(tc), 120)
	}
	r.params = mergeRequestParams(r.params, sanitized)
	if attempt == nil {
		return
	}
	eff, _ := r.params["effective_thinking"].(map[string]any)
	attemptParams := map[string]any{}
	for k, v := range attempt.Params {
		attemptParams[k] = v
	}
	if truthy(r.params["thinking_label"]) {
		attemptParams["thinking_label"] = r.params["thinking_label"]
	}
	if truthy(eff["source"]) {
		attemptParams["thinking_source"] = eff["source"]
	}
	if truthy(eff["level"]) {
		attemptParams["thinking_level"] = eff["level"]
	}
	if budget, ok := eff["budget"]; ok && budget != nil {
		attemptParams["thinking_budget"] = budget
	}
	if v, ok := r.params["max_output_tokens"]; ok && v != nil {
		attemptParams["max_output_tokens"] = v
	}
	if truthy(r.params["api_version"]) {
		attemptParams["api_version"] = r.params["api_version"]
	}
	if truthy(r.params["search_enabled"]) {
		attemptParams["search_enabled"] = true
	}
	if truthy(r.params["prefill_fixed"]) {
		attemptParams["prefill_fixed"] = true
	}
	if len(attemptParams) > 0 {
		attempt.Params = attemptParams
	}
}

func (r *RequestReport) findAttemptLocked(id string) *AttemptRecord {
	for _, a := range r.attempts {
		if a.AttemptID == id {
			return a
		}
	}
	return nil
}
