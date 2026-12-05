package orchestrator

import (
	"context"
	"math/rand"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/retry"
)

// keepalivePayload 对应 _fake_stream_keepalive_chunk：空内容的 chunk（Gemini 或 OpenAI 形态）。
func keepalivePayload(req *core.Request, isGemini bool) map[string]any {
	if isGemini {
		return openai.GeminiFromText(stringPtr(""), "", 0)
	}
	return openai.FromText("", req.Model, true)
}

// jitteredInterval 对应 _jittered_keepalive_interval：base * uniform(0.75, 1.25)。
// base<=0 时 Python 会忙等；Go 取 50ms 下限，避免空转。
func jitteredInterval(base float64) time.Duration {
	seconds := base
	if seconds > 0 {
		seconds = base * (0.75 + rand.Float64()*0.5)
	}
	if seconds <= 0 {
		seconds = 0.05
	}
	return time.Duration(seconds * float64(time.Second))
}

// generateFakeStreamResponse 对应 stream_handlers.generate_fake_stream_response：
// 并发发起非流式请求，先吐空 chunk 保活，谁先成功就吐谁的结果。
func (rt *Runtime) generateFakeStreamResponse(ctx context.Context, req *core.Request, cacheKey string, isGemini bool, target streamTarget) {
	loop := retry.NewLoopState(rt.Keys, req.Model, "stream")
	loop.EmptyLogRequestType = "fake-stream"
	loop.ConcurrencyRequestType = "stream"
	loop.ConcurrencyLabel = "fake stream batch failed, adjusted concurrency"
	interval := config.CurrentGenerationSettings(ctx).Settings.FakeStreamingInterval
	for loop.CanContinue() {
		keys := loop.NextBatchKeys(ctx)
		if len(keys) == 0 {
			break
		}
		batch := rt.launchNonstreamBatch(ctx, req, keys, cacheKey, "fake-stream", true)
		outcome := rt.runFakeStreamBatchUntilSuccess(ctx, batch, len(batch.tasks), req, isGemini, loop.EmptyResponseCount, interval, target)
		loop.EmptyResponseCount = outcome.emptyResponseCount
		if outcome.aborted {
			return
		}
		if outcome.success {
			return
		}
		if loop.RecordBatchFailure(ctx, keys, outcome.emptyResponseCount, outcome.hasEmpty) {
			status, contentType, body := loop.BuildEmptyLimitError(isGemini, true)
			_ = target.onFatal(status, contentType, body)
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	logAllKeysFailed(ctx, "stream", req.Model, "ALL")
	status, contentType, body := retry.BuildAllKeysFailedResponse(isGemini, req.Model, true)
	_ = target.onFatal(status, contentType, body)
}

// runFakeStreamBatchUntilSuccess 对应 fake_stream_batch_runner.run_fake_stream_batch_until_success。
func (rt *Runtime) runFakeStreamBatchUntilSuccess(ctx context.Context, batch *keyedBatch, pending int, req *core.Request, isGemini bool, emptyCount int, interval float64, target streamTarget) batchOutcome {
	outcome := batchOutcome{emptyResponseCount: emptyCount, remaining: pending}
	// Python 每次发送都重新构造 keepalive chunk（新的随机 id/created，
	// fake_stream_batch_runner.py:24-42），不复用同一帧。
	sendKeepalive := func() bool {
		if err := target.onChunk(nil, core.SSEData(keepalivePayload(req, isGemini))); err != nil {
			batch.cancelPending()
			outcome.aborted = true
			return false
		}
		return true
	}
	if !sendKeepalive() {
		return outcome
	}
	for outcome.remaining > 0 {
		settled, timedOut, aborted := waitAny(ctx, batch, jitteredInterval(interval))
		if aborted {
			batch.cancelPending()
			outcome.aborted = true
			return outcome
		}
		if timedOut {
			if !sendKeepalive() {
				return outcome
			}
			continue
		}
		outcome.remaining -= len(settled)
		for _, task := range settled {
			if task.cancelled.Load() {
				continue
			}
			switch task.status {
			case "success":
				logRequestSuccess(ctx, task.apiKey, "fake-stream", req.Model, "伪流式请求成功")
				if task.response == nil {
					continue
				}
				var sse string
				if isGemini {
					sse = core.SSEText(marshalString(openai.EnsureGeminiTimingFields(task.response.Data)))
				} else {
					includeReasoning := openai.IncludeReasoningForRequest(req.OpenAI)
					converted := openai.FromGeminiWithOptions(ctx, task.response, req.Model, openai.ConvertOptions{
						Stream:           true,
						IncludeReasoning: &includeReasoning,
					})
					sse = core.SSEData(converted)
				}
				if err := target.onChunk(task.response, sse); err != nil {
					batch.cancelPending()
					outcome.aborted = true
					return outcome
				}
				batch.cancelPending()
				outcome.success = true
				return outcome
			case "empty":
				outcome.emptyResponseCount++
				outcome.hasEmpty = true
				logEmptyResponseCount(ctx, task.apiKey, "stream", req.Model, outcome.emptyResponseCount,
					config.Get().MaxEmptyResponses, "")
			}
		}
	}
	batch.cancelPending()
	return outcome
}

// safeCall 执行可能 panic 的统计写入（Python 侧是 try/except: pass）。
func safeCall(fn func()) {
	defer func() { _ = recover() }()
	fn()
}

// logErrorf 供内部异常路径使用，避免直接依赖 logging 的级别常量。
func logErrorf(ctx context.Context, message string) {
	logging.Errorf(ctx, message)
}
