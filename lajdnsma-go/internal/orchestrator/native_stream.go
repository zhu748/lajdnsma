package orchestrator

import (
	"context"
	"errors"
	"io"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/retry"
	"lajdnsma-go/internal/stats"
	"lajdnsma-go/internal/stealth"
)

// nativeStreamSummary 对应 generate_native_stream_chunks 的 summary。
type nativeStreamSummary struct {
	success           bool
	empty             bool
	token             int
	failedAfterOutput bool
}

// generateNativeStreamResponse 对应 stream_handlers.generate_native_stream_response：
// 原生流式每个批次只用一个密钥，失败不调整并发。
func (rt *Runtime) generateNativeStreamResponse(ctx context.Context, req *core.Request, cacheKey string, isGemini bool, target streamTarget) {
	loop := retry.NewLoopState(rt.Keys, req.Model, "stream")
	loop.FixedBatchSize = 1
	loop.AdjustConcurrencyOnFailure = false
	for loop.CanContinue() {
		keys := loop.NextBatchKeys(ctx)
		if len(keys) == 0 {
			break
		}
		summary := rt.generateNativeStreamChunks(ctx, req, keys[0], isGemini, target)
		if ctx.Err() != nil {
			return
		}
		nextEmpty := loop.EmptyResponseCount
		if summary.empty {
			nextEmpty++
		}
		if summary.success || summary.failedAfterOutput {
			return
		}
		if loop.RecordBatchFailure(ctx, keys, nextEmpty, summary.empty) {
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

// generateNativeStreamChunks 对应 native_stream_handlers.generate_native_stream_chunks。
func (rt *Runtime) generateNativeStreamChunks(ctx context.Context, req *core.Request, apiKey string, isGemini bool, target streamTarget) nativeStreamSummary {
	var summary nativeStreamSummary
	var toolCount int
	var expectsFinishMarker, sawFinishMarker bool
	chunkID := stealth.GenOpenAIChunkID()
	created := time.Now().Unix()
	includeReasoning := openai.IncludeReasoningForRequest(req.OpenAI)

	safeCall(func() { stats.Default.RecordOutbound(apiKey, req.Model) })
	client := gemini.NewClientForKey(apiKey)
	stream, err := client.StreamChat(ctx, req, apiKey)
	if err != nil {
		if ctx.Err() != nil {
			return summary
		}
		detail := rt.handleUpstreamError(ctx, err, apiKey)
		logRequestFailure(ctx, apiKey, "stream", req.Model, detail, "流式响应请求失败")
		return summary
	}
	if stream != nil {
		defer func() { _ = stream.Close() }()
	}
	for stream != nil {
		chunk, nextErr := stream.Next()
		if nextErr != nil {
			if !errors.Is(nextErr, io.EOF) {
				err = nextErr
			}
			break
		}
		if chunk == nil {
			// Python 的 chunk 为空分支：记一次流式空响应并结束本轮。
			logEmptyResponseCount(ctx, apiKey, "stream", req.Model, 0, config.Get().MaxEmptyResponses, "流式空响应次数")
			summary.empty = true
			safeCall(func() { stats.Default.Update(apiKey, req.Model, int64(summary.token)) })
			break
		}
		expectsFinishMarker = true
		if chunk.FinishReason() != "" {
			sawFinishMarker = true
		}
		if total := chunk.TotalTokenCount(); total != nil {
			summary.token = *total
		}
		summary.success = true
		var sse string
		if isGemini {
			sse = core.SSEData(openai.EnsureGeminiTimingFields(chunk.Data))
		} else {
			// Python 的 openAI_from_Gemini 没有 model 参数：分片里的 model 取响应自身的 model
			// （上游分片不会设置，因此为缺省值 "gemini"），这里保持一致。
			converted := openai.FromGeminiWithOptions(ctx, chunk, "", openai.ConvertOptions{
				Stream:           true,
				IncludeReasoning: boolPtr(includeReasoning),
				ChunkID:          chunkID,
				Created:          &created,
				ToolIndexOffset:  toolCount,
				HasToolCalls:     toolCount > 0,
			})
			sse = core.SSEData(converted)
			toolCount += len(chunk.FunctionCalls())
		}
		if writeErr := target.onChunk(chunk, sse); writeErr != nil {
			return summary
		}
	}
	if ctx.Err() != nil {
		return summary
	}
	if err == nil && summary.success && expectsFinishMarker && !sawFinishMarker {
		err = errors.New("Upstream stream ended without a finish reason")
	}
	if err != nil {
		if summary.success {
			summary.failedAfterOutput = true
			summary.success = false
			errorResponse, payload := errorChunk(isGemini, "Upstream stream interrupted.", 502, "UNAVAILABLE")
			if writeErr := target.onChunk(errorResponse, core.SSEData(payload)); writeErr != nil {
				return summary
			}
		}
		detail := rt.handleUpstreamError(ctx, err, apiKey)
		logRequestFailure(ctx, apiKey, "stream", req.Model, detail, "流式响应请求失败")
	}
	if summary.success {
		safeCall(func() { stats.Default.Update(apiKey, req.Model, int64(summary.token)) })
	}
	return summary
}
