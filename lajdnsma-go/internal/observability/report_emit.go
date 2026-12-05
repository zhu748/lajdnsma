package observability

import (
	"context"
	"fmt"
	"strings"

	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// Emit 对应 emit()：请求结束时结算结果、登记到 request_registry 并输出“请求结束：…”日志；
// 同一报告只执行一次。ctx 未携带本报告时自动补挂。
func (r *RequestReport) Emit(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if r.emitted {
		r.mu.Unlock()
		return
	}
	r.emitted = true
	failed := r.status >= 400 || r.terminalFail
	r.disconnected = r.disconnected && !r.complete
	interrupted := r.disconnected || !r.complete || (r.upstreamError && r.finishedReason == "")
	outcome := "成功"
	switch {
	case r.disconnected:
		outcome = "中断"
	case failed:
		outcome = "失败"
	case interrupted:
		outcome = "中断"
	}
	r.outcome = outcome
	r.stage = outcome
	now := utcNow()
	r.endedAt = &now
	r.timeline = append(r.timeline, map[string]any{
		"label":      "请求结束：" + outcome,
		"elapsed_ms": r.elapsedLocked(),
		"timestamp":  now,
	})
	if len(r.timeline) > maxTimelineEntries {
		r.timeline = append([]map[string]any(nil), r.timeline[len(r.timeline)-maxTimelineEntries:]...)
	}
	record := r.snapshotLocked()
	duration, _ := record["duration_ms"].(float64)
	usage, _ := record["usage"].(map[string]any)
	params, _ := record["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}

	reason := r.finishedReason
	if reason == "" {
		reason = "未提供"
	}
	if label, ok := FinishLabels[strings.ToLower(r.finishedReason)]; ok {
		reason = label
	}
	var thinkingDisp any = params["thinking_label"]
	if !truthy(thinkingDisp) {
		thinkingDisp = "未指定"
	}
	thinkingStr := pyStr(thinkingDisp)
	effSource := any(nil)
	if eff, ok := params["effective_thinking"].(map[string]any); ok {
		effSource = eff["source"]
	}
	if truthy(effSource) && truthy(params["thinking_label"]) {
		thinkingStr = fmt.Sprintf("%s（%s）", thinkingStr, pyStr(effSource))
	}
	maxOut := params["max_output_tokens"]
	maxOutDisp := "未限制"
	if maxOut != nil {
		maxOutDisp = pyStr(maxOut)
	}
	var flags []string
	if params["temperature"] != nil {
		flags = append(flags, "温度 "+pyStr(params["temperature"]))
	}
	if truthy(params["tools_count"]) {
		flags = append(flags, "工具声明 "+pyStr(params["tools_count"])+" 个")
	}
	if truthy(params["search_enabled"]) {
		flags = append(flags, "联网搜索")
	}
	if truthy(params["prefill_fixed"]) {
		flags = append(flags, "Prefill补丁")
	}
	flagTail := ""
	if len(flags) > 0 {
		flagTail = "｜" + strings.Join(flags, "｜")
	}
	known := func(v any) string {
		if v == nil {
			return "未提供"
		}
		return pyStr(v)
	}
	message := fmt.Sprintf(
		"请求结束：%s｜耗时 %.3f 秒｜来源 %s｜输入 %s token｜输出（含思考）%s token｜思考 %s token｜合计 %s token｜"+
			"返回正文 %d 字｜思考内容 %d 字｜工具调用 %d 次｜结束原因 %s｜思考强度 %s｜最大输出 %s%s",
		outcome, duration/1000, r.source,
		known(usage["input_tokens"]), known(usage["output_tokens"]), known(usage["reasoning_tokens"]), known(usage["total_tokens"]),
		r.textChars, r.thinkingChars, len(r.toolIDs),
		reason, thinkingStr, maxOutDisp, flagTail,
	)
	level := logging.Info
	if outcome == "失败" {
		level = logging.Error
	} else if outcome != "成功" {
		level = logging.Warning
	}
	requestType := "non-stream"
	if r.mediaType == "text/event-stream" {
		requestType = "stream"
	}
	thinkingLabel, _ := params["thinking_label"].(string)
	capture := r.debugCapture
	extra := map[string]any{
		"event":             "request_completed",
		"request_id":        r.requestID,
		"path":              r.path,
		"protocol":          record["protocol"],
		"model":             r.model,
		"status_code":       r.status,
		"request_type":      requestType,
		"outcome":           outcome,
		"source":            r.source,
		"duration_ms":       duration,
		"usage":             usage,
		"max_output_tokens": maxOut,
		"thinking_label":    thinkingLabel,
		"params":            params,
		"response_chars":    r.textChars,
		"reasoning_chars":   r.thinkingChars,
		"response_preview":  redact.RedactLogText(r.textPreview),
		"reasoning_preview": redact.RedactLogText(r.thinkingPreview),
		"tool_calls":        len(r.toolIDs),
		"finish_reason":     reason,
		"capture_truncated": r.captureTruncated,
	}
	r.mu.Unlock()

	if capture != nil {
		func() {
			defer func() { recover() }()
			if capture.FinalizeAndSave(record) {
				record["has_debug_capture"] = true
			}
		}()
	}
	r.registryOrDefault().Finish(r, record)
	if ReportFrom(ctx) != r {
		ctx = WithReport(ctx, r)
	}
	Log(ctx, level, message, extra)
}
