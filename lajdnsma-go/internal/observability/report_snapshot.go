package observability

import (
	"lajdnsma-go/internal/redact"
)

// 本文件对应 request_reporting.py 的 snapshot()。

// snapshotLocked 生成报告快照；调用方须持有 r.mu。
func (r *RequestReport) snapshotLocked() map[string]any {
	usage := r.tokens.ToMap()
	if r.authoritativeUsage != nil {
		usage = r.authoritativeUsage.ToMap()
	} else if len(r.attempts) > 0 && r.source == "上游" {
		for i := len(r.attempts) - 1; i >= 0; i-- {
			if r.attempts[i].Outcome == "完成" {
				usage = r.attempts[i].Usage.ToMap()
				break
			}
		}
	}
	derived := false
	if usage["total_tokens"] == nil && usage["input_tokens"] != nil && usage["output_tokens"] != nil {
		usage["total_tokens"] = usage["input_tokens"].(int) + usage["output_tokens"].(int)
		derived = true
	}
	allNone := true
	for _, name := range usageNames {
		if usage[name] != nil {
			allNone = false
			break
		}
	}
	source := "上游报告"
	if allNone {
		source = "未知"
	} else if derived {
		source = "推导"
	}
	if r.source == "缓存" && source != "未知" {
		source = "缓存结果"
	}
	upstreamUsage := map[string]any{}
	for _, key := range usageNames {
		total := r.completedUpstream.get(key)
		for _, a := range r.attempts {
			if a.EndedMS == nil {
				total += int64(a.Usage.getOrZero(key))
			}
		}
		upstreamUsage[key] = int(total)
	}
	paramsCopy, _ := deepCopyValue(r.params).(map[string]any)
	protocol := any(nil)
	if paramsCopy != nil {
		protocol = paramsCopy["protocol"]
	}
	if !truthy(protocol) {
		protocol = protocolLabelFromPath(r.path, "")
	}
	anyStreaming := false
	for _, a := range r.attempts {
		if a.Streaming {
			anyStreaming = true
			break
		}
	}
	requestType := "non-stream"
	switch {
	case anyStreaming:
		requestType = "stream"
	case r.mediaType == "text/event-stream":
		requestType = "fake-stream"
	}
	unknownUsage := r.completedUnknown
	for _, a := range r.attempts {
		if a.EndedMS == nil && a.Usage.TotalTokens == nil {
			unknownUsage++
		}
	}
	attemptsCopy := make([]*AttemptRecord, len(r.attempts))
	for i, a := range r.attempts {
		attemptsCopy[i] = a.copy()
	}
	timelineCopy := make([]map[string]any, len(r.timeline))
	for i, e := range r.timeline {
		timelineCopy[i], _ = deepCopyValue(e).(map[string]any)
	}
	endedAt := any(nil)
	if r.endedAt != nil {
		endedAt = *r.endedAt
	}
	return map[string]any{
		"request_id":               r.requestID,
		"path":                     r.path,
		"protocol":                 protocol,
		"model":                    r.model,
		"requested_model":          r.requestedModel,
		"backend":                  r.backend,
		"received_at":              r.receivedAt,
		"ended_at":                 endedAt,
		"stage":                    r.stage,
		"outcome":                  r.outcome,
		"source":                   r.source,
		"duration_ms":              r.elapsedLocked(),
		"first_output_ms":          floatPtrAny(r.firstOutputMS),
		"first_text_ms":            floatPtrAny(r.firstTextMS),
		"upstream_first_output_ms": floatPtrAny(r.upstreamFirstOutputMS),
		"upstream_first_text_ms":   floatPtrAny(r.upstreamFirstTextMS),
		"request_type":             requestType,
		"usage":                    usage,
		"usage_source":             source,
		"upstream_usage":           upstreamUsage,
		"unknown_usage_attempts":   unknownUsage,
		"attempt_count":            r.attemptCount,
		"attempts":                 attemptsCopy,
		"attempts_truncated":       r.attemptCount > len(r.attempts),
		"timeline":                 timelineCopy,
		"status_code":              r.status,
		"finish_reason":            r.finishedReason,
		"response_preview":         redact.RedactLogText(r.textPreview),
		"reasoning_preview":        redact.RedactLogText(r.thinkingPreview),
		"response_chars":           r.textChars,
		"reasoning_chars":          r.thinkingChars,
		"output_tool_calls":        len(r.toolIDs),
		"params":                   paramsCopy,
		"has_debug_capture":        r.debugCapture != nil && debugCaptureHasRecord(r.requestID),
	}
}

func floatPtrAny(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// Snapshot 返回报告的完整快照（对应 RequestReport.snapshot()），结构与写入注册表的记录一致。
func (r *RequestReport) Snapshot() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked()
}
