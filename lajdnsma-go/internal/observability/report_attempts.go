package observability

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strings"

	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/upstreamerr"
)

// 本文件对应 request_reporting.py 中的上游尝试生命周期：begin_attempt / observe_attempt / end_attempt。

// formatKeyID 对应 format_key_id：空密钥返回空串，否则 "key#<id>"。
func formatKeyID(key string) string {
	if key == "" {
		return ""
	}
	return redact.KeyID(key)
}

// BeginAttempt 对应 begin_attempt(backend, model, key, streaming)：登记一次上游调用，
// 写入“切换模型或后端 / 切换密钥 / 再次请求上游”与“请求上游”事件，并返回尝试记录。
// ctx 应为进入上游调用之前的上下文（Python 在 begin_attempt 之后才设置 current_upstream_attempt）。
func (r *RequestReport) BeginAttempt(ctx context.Context, backend, model, key string, streaming bool) *AttemptRecord {
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	var previous *AttemptRecord
	if n := len(r.attempts); n > 0 {
		previous = r.attempts[n-1]
	}
	r.attemptCount++
	r.upstreamActive++
	r.backend = backend
	if model != "" {
		r.model = model
	}
	if r.firstOutputMS != nil {
		r.stage = "正在输出"
	} else {
		r.stage = "等待上游"
	}
	record := &AttemptRecord{
		AttemptID: fmt.Sprintf("%s-%d", r.requestID, r.attemptCount),
		Backend:   backend,
		Number:    r.attemptCount,
		Model:     model,
		Key:       formatKeyID(key),
		Streaming: streaming,
		StartedMS: r.elapsedLocked(),
		Outcome:   "运行中",
	}
	r.attempts = append(r.attempts, record)
	capture := r.debugCapture
	if len(r.attempts) > maxAttempts {
		for i, a := range r.attempts {
			if a.EndedMS != nil {
				r.attempts = append(r.attempts[:i], r.attempts[i+1:]...)
				break
			}
		}
	}
	var switchLabel string
	var switchFields map[string]any
	if previous != nil && previous.EndedMS != nil {
		sameKey := previous.Key == record.Key
		sameModel := previous.Model == model && previous.Backend == backend
		switch {
		case !sameModel:
			switchLabel = "切换模型或后端"
		case !sameKey:
			switchLabel = "切换密钥"
		default:
			switchLabel = "再次请求上游"
		}
		reason := "继续尝试其他响应路径"
		if previous.Reason != nil && *previous.Reason != "" {
			reason = *previous.Reason
		}
		switchFields = map[string]any{
			"attempt_id":          record.AttemptID,
			"previous_attempt_id": previous.AttemptID,
			"previous_key":        previous.Key,
			"next_key":            record.Key,
			"previous_model":      previous.Model,
			"next_model":          model,
			"reason":              reason,
			"status_code":         intPtrAny(previous.StatusCode),
			"attempt_number":      r.attemptCount,
		}
	}
	requestFields := map[string]any{
		"attempt_id":     record.AttemptID,
		"backend":        backend,
		"model":          model,
		"key":            record.Key,
		"attempt_number": r.attemptCount,
	}
	r.mu.Unlock()

	r.registryOrDefault().UpstreamStart(r)
	if capture != nil {
		capture.EnsureAttempt(record)
	}
	if switchFields != nil {
		r.Event(ctx, switchLabel, switchFields)
	}
	r.Event(ctx, "请求上游", requestFields)
	return record
}

// ObserveAttempt 对应 observe_attempt(record, payload)：用一条上游载荷更新尝试记录。
// payload 可为 map、*core.GeminiResponse 或实现 ResponseData() 的对象。
func (r *RequestReport) ObserveAttempt(ctx context.Context, record *AttemptRecord, payload any) {
	if record == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	record.ResponseSeen = true
	obs := InspectPayload(payload, record.Streaming)
	if obs.FinishReason != "" {
		record.FinishSeen = true
	}
	if obs.TerminalFailure {
		reason := "上游返回错误事件"
		record.Reason = &reason
	}
	for name, value := range obs.Tokens {
		record.Usage.maxAssign(name, value)
	}
	meaningful := obs.HasMeaningfulContent()
	if meaningful {
		record.ContentSeen = true
	}
	startedOutput, startedText := false, false
	if meaningful && record.FirstOutputMS == nil && record.Streaming {
		ms := r.elapsedLocked()
		record.FirstOutputMS = &ms
		if r.upstreamFirstOutputMS == nil {
			m := ms
			r.upstreamFirstOutputMS = &m
		}
		startedOutput = true
	}
	if obs.HasText() && record.FirstTextMS == nil && record.Streaming {
		ms := r.elapsedLocked()
		record.FirstTextMS = &ms
		if r.upstreamFirstTextMS == nil {
			m := ms
			r.upstreamFirstTextMS = &m
		}
		startedText = true
	}
	r.mu.Unlock()
	if startedOutput {
		r.Event(ctx, "上游开始输出", map[string]any{"attempt_id": record.AttemptID})
	}
	if startedText {
		r.Event(ctx, "上游开始正文", map[string]any{"attempt_id": record.AttemptID})
	}
}

// EndAttempt 对应 end_attempt(record, error=None)：结算一次上游调用并写“上游调用结束”事件。
// ctx 应为仍处于该上游尝试内的上下文（Python 在 end_attempt 之后才重置 current_upstream_attempt）。
func (r *RequestReport) EndAttempt(ctx context.Context, record *AttemptRecord, err error) {
	if record == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	if record.EndedMS != nil {
		r.mu.Unlock()
		return
	}
	ended := r.elapsedLocked()
	record.EndedMS = &ended
	name := errorTypeName(err)
	status, hasStatus := errorStatusCode(err)
	if err != nil {
		if isCancelledError(err) {
			record.Outcome = "中断"
		} else {
			record.Outcome = "失败"
		}
	} else {
		record.Outcome = "完成"
	}
	errText := ""
	if err != nil {
		errText = name
	}
	record.Error = &errText
	if hasStatus {
		s := status
		record.StatusCode = &s
	} else {
		record.StatusCode = nil
	}
	record.ended = true
	switch {
	case err != nil:
		reason := upstreamFailureReason(record.Outcome, status, name, err)
		record.Reason = &reason
	case record.Reason != nil && *record.Reason != "":
		record.Outcome = "失败"
	case record.ResponseSeen && !record.ContentSeen && !record.ObservationIncomplete:
		record.Outcome = "空响应"
		reason := "上游未返回正文、思考或工具调用"
		record.Reason = &reason
	case record.Streaming && record.ResponseSeen && !record.FinishSeen && !record.ObservationIncomplete:
		record.Outcome = "响应不完整"
		reason := "上游流缺少结束标记"
		record.Reason = &reason
	default:
		empty := ""
		record.Reason = &empty
	}
	for _, usageName := range usageNames {
		r.completedUpstream.add(usageName, int64(record.Usage.getOrZero(usageName)))
	}
	if record.Usage.TotalTokens == nil {
		r.completedUnknown++
	}
	if r.upstreamActive > 0 {
		r.upstreamActive--
	}
	idle := r.upstreamActive == 0
	willRetry := record.Outcome != "完成" && idle && r.firstOutputMS == nil
	capture := r.debugCapture
	r.mu.Unlock()

	if idle {
		r.registryOrDefault().UpstreamFinish(r)
	}
	if capture != nil {
		capture.FinishAttempt(record, err)
	}
	r.Event(ctx, "上游调用结束", map[string]any{
		"attempt_id":  record.AttemptID,
		"outcome":     record.Outcome,
		"reason":      strPtrAny(record.Reason),
		"status_code": intPtrAny(record.StatusCode),
		"key":         record.Key,
	})
	if willRetry {
		r.mu.Lock()
		r.stage = "重试等待"
		r.mu.Unlock()
	}
}

func strPtrAny(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// upstreamFailureReason 对应 end_attempt 中 error 分支的原因判定链。
func upstreamFailureReason(outcome string, status int, typeName string, err error) string {
	switch {
	case outcome == "中断":
		return "请求取消或连接中断"
	case status == 429:
		return "上游限流或配额耗尽"
	case status == 401 || status == 403:
		return "上游认证失败或权限不足"
	case status >= 500:
		return "上游服务暂时不可用"
	case status >= 400:
		return "上游拒绝请求参数"
	case strings.Contains(strings.ToLower(typeName), "timeout"):
		return "上游调用超时"
	default:
		return "上游调用异常：" + typeName
	}
}

// isCancelledError 对应 isinstance(error, asyncio.CancelledError)。
func isCancelledError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, http.ErrAbortHandler)
}

// errorTypeName 对应 type(error).__name__；内置规则把 Go 的取消 / 超时 / 上游错误映射为
// Python 侧（asyncio / httpx）的异常类名，其余错误取 Go 类型名（去掉包路径与指针）。
func errorTypeName(err error) string {
	if err == nil {
		return ""
	}
	if HookErrorTypeName != nil {
		if name := HookErrorTypeName(err); name != "" {
			return name
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "CancelledError"
	case errors.Is(err, context.DeadlineExceeded):
		return "TimeoutError"
	}
	if os.IsTimeout(err) {
		return "ReadTimeout"
	}
	var ue *upstreamerr.UpstreamError
	if errors.As(err, &ue) {
		switch ue.Kind {
		case upstreamerr.KindTimeout:
			return "ReadTimeout"
		case upstreamerr.KindConnect:
			return "ConnectError"
		case upstreamerr.KindHTTP:
			return "HTTPStatusError"
		}
	}
	return reflectTypeName(err)
}

func reflectTypeName(err error) string {
	for e := err; e != nil; e = errors.Unwrap(e) {
		t := reflect.TypeOf(e)
		if t == nil {
			break
		}
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		name := t.Name()
		if name != "" && !strings.HasPrefix(strings.ToLower(name), "wrap") {
			return name
		}
	}
	return "Error"
}

// errorStatusCode 对应 status = error.response.status_code；非整数时依次取 status_code / code。
func errorStatusCode(err error) (int, bool) {
	if err == nil {
		return 0, false
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if ue, ok := e.(*upstreamerr.UpstreamError); ok && ue.StatusCode > 0 {
			return ue.StatusCode, true
		}
		if s, ok := e.(interface{ StatusCode() int }); ok && s.StatusCode() > 0 {
			return s.StatusCode(), true
		}
		if c, ok := e.(interface{ Code() int }); ok && c.Code() > 0 {
			return c.Code(), true
		}
	}
	return 0, false
}
