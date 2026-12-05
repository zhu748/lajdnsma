// Package retry 对应 Python app/api/retry_engine.py（RetryLoopState）与 app/utils/retry_state.py（纯函数）、
// app/utils/empty_response.py、app/utils/response_loop_helpers.py 中的常量/日志辅助。
package retry

import (
	"context"
	"fmt"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

// 消息常量（与 Python 逐字一致）。
const (
	EmptyResponseLimitMessage = "I couldn't generate a response for that input. Could you rephrase or add more detail?"
	AllKeysFailedContent      = "The model is currently overloaded. Please try again later."
	DefaultConcurrencyLabel   = "失败后调整并发数"
)

// ShouldContinueRetry 对应 should_continue_retry。
func ShouldContinueRetry(currentTryNum, maxRetryNum, emptyResponseCount, maxEmptyResponses int) bool {
	return currentTryNum < maxRetryNum && !ReachedEmptyResponseLimit(emptyResponseCount, maxEmptyResponses)
}

// ComputeInterBatchBackoff 对应 compute_inter_batch_backoff（full-jitter，首批 0）。
func ComputeInterBatchBackoff(failedBatches int) float64 {
	if failedBatches <= 0 {
		return 0
	}
	return stealth.FullJitterBackoff(failedBatches-1, 0.5, 8.0)
}

// NextBatchSize 限制单批密钥数，避免超过剩余尝试次数。
func NextBatchSize(currentTryNum, maxRetryNum, currentConcurrent int) int {
	n := maxRetryNum - currentTryNum
	if n > currentConcurrent {
		n = currentConcurrent
	}
	return n
}

// IncreaseConcurrency 对应 increase_concurrency。
func IncreaseConcurrency(current, increaseBy, max int) int {
	v := current + increaseBy
	if v > max {
		return max
	}
	return v
}

// DecreaseConcurrency 对应 decrease_concurrency。
func DecreaseConcurrency(current, decreaseBy int) int {
	if current <= 1 {
		return 1
	}
	d := decreaseBy
	if d < 1 {
		d = 1
	}
	v := current - d
	if v < 1 {
		return 1
	}
	return v
}

// ReachedEmptyResponseLimit 对应 reached_empty_response_limit
// （retry_state.py:102-103）：裸 >= 比较，无 count>0 守卫。
func ReachedEmptyResponseLimit(emptyResponseCount, maxEmptyResponses int) bool {
	return emptyResponseCount >= maxEmptyResponses
}

// LogConcurrencyIncrease 对应 log_concurrency_increase。
func LogConcurrencyIncrease(ctx context.Context, requestType, model string, currentConcurrent int, label string) {
	if label == "" {
		label = DefaultConcurrencyLabel
	}
	logging.Infof(ctx, fmt.Sprintf("%s: %d", label, currentConcurrent), "request_type", requestType, "model", model)
}

// LogAllKeysFailed 对应 log_all_keys_failed。
func LogAllKeysFailed(ctx context.Context, requestType, model string, key string) {
	kv := []any{"request_type", requestType, "model", model, "terminal_failure", true}
	if key != "" {
		kv = append(kv, "key", key)
	}
	logging.Errorf(ctx, "密钥轮换失败：所有可用密钥均已尝试", kv...)
}

// LogEmptyResponseLimit 对应 log_empty_response_limit。
func LogEmptyResponseLimit(ctx context.Context, emptyResponseCount, maxEmptyResponses int, requestType, model string) {
	logging.Warnf(ctx, fmt.Sprintf("空响应次数达到上限 (%d/%d)，停止轮询", emptyResponseCount, maxEmptyResponses),
		"request_type", requestType, "model", model, "terminal_failure", true)
}

// BuildEmptyLimitResponse 对应 build_empty_limit_response。
func BuildEmptyLimitResponse(isGemini bool, model string, stream bool) (int, string, []byte) {
	return upstreamerr.BuildErrorResponse(isGemini, model, EmptyResponseLimitMessage, stream)
}

// BuildAllKeysFailedResponse 对应 build_all_keys_failed_response。
func BuildAllKeysFailedResponse(isGemini bool, model string, stream bool) (int, string, []byte) {
	return upstreamerr.BuildErrorResponse(isGemini, model, AllKeysFailedContent, stream)
}

// LoopState 对应 RetryLoopState。
type LoopState struct {
	Pool                       *keypool.Pool
	Model                      string
	SelectRequestType          string
	EmptyLogRequestType        string
	ConcurrencyRequestType     string
	ConcurrencyLabel           string
	FixedBatchSize             int // 0 表示不固定
	AdjustConcurrencyOnFailure bool
	BackoffFn                  func(failedBatches int) float64

	CurrentConcurrent  int
	MaxRetryNum        int
	CurrentTryNum      int
	EmptyResponseCount int
	FailedBatches      int
	PreferredKeys      []string // nil 表示无
	pinnedKey          string
}

// NewLoopState 对应 RetryLoopState.__init__。
func NewLoopState(pool *keypool.Pool, model, selectRequestType string) *LoopState {
	s := config.Get()
	st := &LoopState{
		Pool:                       pool,
		Model:                      model,
		SelectRequestType:          selectRequestType,
		EmptyLogRequestType:        selectRequestType,
		ConcurrencyRequestType:     selectRequestType,
		AdjustConcurrencyOnFailure: true,
		BackoffFn:                  ComputeInterBatchBackoff,
		CurrentConcurrent:          min(s.ConcurrentRequests, s.MaxConcurrentRequests),
		MaxRetryNum:                s.MaxRetryNum,
	}
	if pool != nil {
		if key, ok := pool.ResolvePVPKey(false); ok {
			st.pinnedKey = key
			st.MaxRetryNum = keypool.PVPMaxRetries()
		}
	}
	return st
}

// CanContinue 对应 can_continue。
func (st *LoopState) CanContinue() bool {
	return ShouldContinueRetry(st.CurrentTryNum, st.MaxRetryNum, st.EmptyResponseCount, config.Get().MaxEmptyResponses)
}

// NextBatchKeys 对应 next_batch_keys：批间退避（首批零延迟）后选择下一批密钥。
func (st *LoopState) NextBatchKeys(ctx context.Context) []string {
	if ctx.Err() != nil || st.Pool == nil || !st.CanContinue() {
		return nil
	}
	if st.pinnedKey != "" && !st.Pool.PinnedKeyAvailable(st.pinnedKey) {
		logging.Warnf(ctx, "PVP 指定密钥已失效或移出密钥池，停止重试", "request_type", "pvp")
		return nil
	}
	if st.FailedBatches > 0 {
		delay := st.BackoffFn(st.FailedBatches)
		if st.pinnedKey != "" {
			delay = max(delay, min(st.Pool.PeekCooldownRemaining(st.pinnedKey), keypool.PVPBackoffCapS))
		}
		if delay > 0 {
			logging.Infof(ctx, fmt.Sprintf("重试退避 %.3f 秒", delay), "event", "retry_wait", "retry_delay", delay)
			timer := time.NewTimer(time.Duration(delay * float64(time.Second)))
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return nil
			case <-timer.C:
			}
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	if st.pinnedKey != "" {
		if !st.Pool.PinnedKeyAvailable(st.pinnedKey) {
			return nil
		}
		st.CurrentTryNum++
		return []string{st.pinnedKey}
	}
	batchNum := st.FixedBatchSize
	if batchNum <= 0 {
		batchNum = st.CurrentConcurrent
	}
	batchNum = NextBatchSize(st.CurrentTryNum, st.MaxRetryNum, batchNum)
	keys := st.Pool.SelectValidKeys(ctx, batchNum, st.SelectRequestType, st.Model, st.PreferredKeys)
	st.CurrentTryNum += len(keys)
	return keys
}

// RecordBatchFailure 对应 record_batch_failure：记录批次失败并更新亲和密钥与并发度；达到空响应上限时返回 true。
func (st *LoopState) RecordBatchFailure(ctx context.Context, validKeys []string, emptyResponseCount int, hasEmpty bool) bool {
	if hasEmpty {
		st.EmptyResponseCount = emptyResponseCount
	}
	st.FailedBatches++
	var preferred []string
	if st.Pool != nil {
		for _, k := range validKeys {
			if st.Pool.ShouldRetrySameKey(k) {
				preferred = append(preferred, k)
			}
		}
	}
	st.PreferredKeys = preferred // nil 当为空，与 Python `or None` 一致

	if ReachedEmptyResponseLimit(st.EmptyResponseCount, config.Get().MaxEmptyResponses) {
		LogEmptyResponseLimit(ctx, st.EmptyResponseCount, config.Get().MaxEmptyResponses, st.EmptyLogRequestType, st.Model)
		return true
	}

	if st.AdjustConcurrencyOnFailure && len(validKeys) > 0 {
		s := config.Get()
		if s.IncreaseConcurrentOnFailure > 0 {
			st.CurrentConcurrent = IncreaseConcurrency(st.CurrentConcurrent, s.IncreaseConcurrentOnFailure, s.MaxConcurrentRequests)
		} else {
			st.CurrentConcurrent = DecreaseConcurrency(st.CurrentConcurrent, 1)
		}
		LogConcurrencyIncrease(ctx, st.ConcurrencyRequestType, st.Model, st.CurrentConcurrent, st.ConcurrencyLabel)
	}
	return false
}

// BuildEmptyLimitError 对应 build_empty_limit_error。
func (st *LoopState) BuildEmptyLimitError(isGemini, stream bool) (int, string, []byte) {
	return BuildEmptyLimitResponse(isGemini, st.Model, stream)
}
