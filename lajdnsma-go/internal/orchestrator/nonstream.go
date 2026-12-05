package orchestrator

import (
	"context"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/retry"
	"lajdnsma-go/internal/stats"
)

// keyedTask 对应 nonstream_batch_runner.KeyedTask（api_key + asyncio.Task）。
type keyedTask struct {
	apiKey    string
	status    string
	response  *core.GeminiResponse
	done      chan struct{}
	cancelled atomic.Bool
}

func (t *keyedTask) isDone() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// keyedBatch 是一批并发非流式任务：ready 收到任务即表示该任务已结束。
type keyedBatch struct {
	tasks  []*keyedTask
	ready  chan *keyedTask
	cancel context.CancelFunc
}

// cancelPending 对应 cancel_pending_tasks：标记未完成任务为 cancelled 并取消上游请求。
func (b *keyedBatch) cancelPending() {
	if b == nil {
		return
	}
	for _, task := range b.tasks {
		if !task.isDone() {
			task.cancelled.Store(true)
		}
	}
	if b.cancel != nil {
		b.cancel()
	}
}

// batchOutcome 对应 run_nonstream_batch_until_success 的返回字典。
type batchOutcome struct {
	success            bool
	pending            bool
	aborted            bool
	result             *ChatResult
	body               string
	emptyResponseCount int
	hasEmpty           bool
	remaining          []*keyedTask
}

// startLabel 对应各调用点传入的「请求开始」标签。
func startLabel(requestType string) string {
	switch requestType {
	case "fake-stream":
		return "伪流式请求开始"
	default:
		return "非流式请求开始"
	}
}

// launchNonstreamBatch 对应 build_keyed_tasks + 并发启动任务。
func (rt *Runtime) launchNonstreamBatch(ctx context.Context, req *core.Request, keys []string, cacheKey, requestType string, logReceived bool) *keyedBatch {
	batchCtx, cancel := context.WithCancel(ctx)
	batch := &keyedBatch{ready: make(chan *keyedTask, len(keys)), cancel: cancel}
	label := startLabel(requestType)
	for _, apiKey := range keys {
		logRequestStart(ctx, apiKey, requestType, req.Model, label)
		task := &keyedTask{apiKey: apiKey, done: make(chan struct{})}
		batch.tasks = append(batch.tasks, task)
		go func(current *keyedTask, key string) {
			defer func() {
				if recovered := recover(); recovered != nil {
					current.status = "error"
					logRequestFailure(ctx, key, requestType, req.Model, fmt.Sprintf("内部错误: %v", recovered), "")
				}
				close(current.done)
				batch.ready <- current
			}()
			if batchCtx.Err() != nil {
				current.cancelled.Store(true)
				current.status = "cancelled"
				return
			}
			current.status, current.response = rt.runSingleNonstreamCall(batchCtx, req, key, cacheKey, requestType, logReceived)
		}(task, apiKey)
	}
	return batch
}

// runSingleNonstreamCall 对应 nonstream_completion.run_single_nonstream_call。
func (rt *Runtime) runSingleNonstreamCall(ctx context.Context, req *core.Request, apiKey, cacheKey, requestType string, logReceived bool) (string, *core.GeminiResponse) {
	safeCall(func() { stats.Default.RecordOutbound(apiKey, req.Model) })
	client := gemini.NewClientForKey(apiKey)
	response, err := client.CompleteChat(ctx, req, apiKey)
	if err != nil {
		if ctx.Err() != nil {
			return "cancelled", nil
		}
		rt.handleUpstreamError(ctx, err, apiKey)
		return "error", nil
	}
	if logReceived {
		logging.Infof(ctx, "伪流式上游响应已收到，正在保存缓存",
			"key", keyPreview(apiKey), "request_type", requestType, "model", req.Model)
	}
	status, finalized := openai.FinalizeGeminiResponse(ctx, response, apiKey, requestType, req.Model, rt.cacheStore(cacheKey), cacheKey, recordStats)
	return status, finalized
}

// handleNonstreamTaskStatus 对应 nonstream_status_handlers.handle_nonstream_task_status。
func (rt *Runtime) handleNonstreamTaskStatus(ctx context.Context, task *keyedTask, req *core.Request, isGemini bool, serializeJSON bool, emptyCount int) (string, *ChatResult, string, int) {
	if task.cancelled.Load() {
		return "cancelled", nil, "", emptyCount
	}
	switch task.status {
	case "success":
		logRequestSuccess(ctx, task.apiKey, "non-stream", req.Model, "非流式请求成功")
		if task.response == nil {
			return "error", nil, "", emptyCount
		}
		var payload map[string]any
		if isGemini {
			payload = openai.EnsureGeminiTimingFields(task.response.Data)
		} else {
			includeReasoning := openai.IncludeReasoningForRequest(req.OpenAI)
			payload = openai.FromGeminiWithOptions(ctx, task.response, req.Model, openai.ConvertOptions{
				Stream:           false,
				IncludeReasoning: &includeReasoning,
			})
		}
		if serializeJSON {
			// 保活路径以 StreamingResponse 直发 payload，不经 response_model
			// 序列化，因此不补缺省 null 字段（Python nonstream_status_handlers.py:41-55）。
			return "success", nil, marshalString(payload), emptyCount
		}
		if !isGemini {
			// 直连非流式：路由声明了 response_model=ChatCompletionResponse，
			// 缺省字段以 null 形式出现在响应里。
			payload = openai.ApplyChatCompletionResponseModel(payload)
		}
		result := jsonResult(200, payload)
		result.gemini = task.response
		return "success", result, "", emptyCount
	case "empty":
		nextCount := emptyCount + 1
		logEmptyResponseCount(ctx, task.apiKey, "non-stream", req.Model, nextCount, config.Get().MaxEmptyResponses, "")
		return "empty", nil, "", nextCount
	default:
		return "error", nil, "", emptyCount
	}
}

// waitAny 等待任一任务结束；timedOut 表示超时（保活路径用），aborted 表示 ctx 取消。
func waitAny(ctx context.Context, batch *keyedBatch, timeout time.Duration) (settled []*keyedTask, timedOut bool, aborted bool) {
	var timerC <-chan time.Time
	if timeout > 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		timerC = timer.C
	}
	select {
	case task := <-batch.ready:
		settled = append(settled, task)
		for {
			select {
			case next := <-batch.ready:
				settled = append(settled, next)
			default:
				return settled, false, false
			}
		}
	case <-timerC:
		return nil, true, false
	case <-ctx.Done():
		return nil, false, true
	}
}

// removeCompleted 对应 remove_completed_tasks。
func removeCompleted(pending []*keyedTask) []*keyedTask {
	remaining := make([]*keyedTask, 0, len(pending))
	for _, task := range pending {
		if !task.isDone() {
			remaining = append(remaining, task)
		}
	}
	return remaining
}

// runNonstreamBatchUntilSuccess 对应 run_nonstream_batch_until_success。
func (rt *Runtime) runNonstreamBatchUntilSuccess(ctx context.Context, batch *keyedBatch, pending []*keyedTask, req *core.Request, isGemini bool, emptyCount int, timeout time.Duration, serializeJSON bool) batchOutcome {
	outcome := batchOutcome{emptyResponseCount: emptyCount, remaining: pending}
	current := pending
	for len(current) > 0 {
		settled, timedOut, aborted := waitAny(ctx, batch, timeout)
		if aborted {
			batch.cancelPending()
			outcome.aborted = true
			outcome.remaining = current
			return outcome
		}
		if timedOut {
			outcome.pending = true
			outcome.remaining = current
			return outcome
		}
		for _, task := range settled {
			status, result, body, nextCount := rt.handleNonstreamTaskStatus(ctx, task, req, isGemini, serializeJSON, outcome.emptyResponseCount)
			switch status {
			case "success":
				batch.cancelPending()
				outcome.success = true
				outcome.result = result
				outcome.body = body
				outcome.emptyResponseCount = nextCount
				return outcome
			case "empty":
				outcome.emptyResponseCount = nextCount
				outcome.hasEmpty = true
			}
		}
		current = removeCompleted(current)
	}
	outcome.remaining = nil
	return outcome
}

// processNonstreamRequest 对应 nonstream_handlers.process_request（普通非流式）。
func (rt *Runtime) processNonstreamRequest(ctx context.Context, req *core.Request, cacheKey string, isGemini bool) (*ChatResult, error) {
	if _, _, _, _, err := messages.PrepareRequestMessagesCtx(ctx, req); err != nil {
		return validationResult(err), nil
	}
	loop := retry.NewLoopState(rt.Keys, req.Model, "non-stream")
	for loop.CanContinue() {
		keys := loop.NextBatchKeys(ctx)
		if len(keys) == 0 {
			break
		}
		batch := rt.launchNonstreamBatch(ctx, req, keys, cacheKey, "non-stream", false)
		outcome := rt.runNonstreamBatchUntilSuccess(ctx, batch, batch.tasks, req, isGemini, loop.EmptyResponseCount, 0, false)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if outcome.success && outcome.result != nil {
			return outcome.result, nil
		}
		if loop.RecordBatchFailure(ctx, keys, outcome.emptyResponseCount, outcome.hasEmpty) {
			status, contentType, body := loop.BuildEmptyLimitError(isGemini, false)
			return emptyLimitResult(status, contentType, body), nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	logAllKeysFailed(ctx, "switch_key", req.Model, "ALL")
	return allKeysFailedResult(isGemini, req.Model, false), nil
}

// processNonstreamWithKeepaliveStream 对应 nonstream_handlers.process_nonstream_with_keepalive_stream。
func (rt *Runtime) processNonstreamWithKeepaliveStream(ctx context.Context, req *core.Request, cacheKey string, isGemini bool) (*ChatResult, error) {
	if _, _, _, _, err := messages.PrepareRequestMessagesCtx(ctx, req); err != nil {
		return validationResult(err), nil
	}
	streamCtx, cancel := context.WithCancel(ctx)
	reader, writer := io.Pipe()
	go func() {
		defer writer.Close()
		rt.runKeepaliveGenerator(streamCtx, req, cacheKey, isGemini, writer)
	}()
	return &ChatResult{StatusCode: 200, ContentType: "application/json", Stream: newPipeStream(reader, cancel)}, nil
}

// runKeepaliveGenerator 对应 _nonstream_stream_generator：等待期间输出换行保活，成功后输出 JSON。
func (rt *Runtime) runKeepaliveGenerator(ctx context.Context, req *core.Request, cacheKey string, isGemini bool, w io.Writer) {
	var batch *keyedBatch
	defer func() {
		if recovered := recover(); recovered != nil {
			logging.Errorf(ctx, fmt.Sprintf("非流式保活响应处理失败：%v", recovered), "model", req.Model)
		}
		if batch != nil {
			batch.cancelPending()
		}
	}()
	interval := time.Duration(config.Get().NonstreamKeepaliveInterval * float64(time.Second))
	loop := retry.NewLoopState(rt.Keys, req.Model, "non-stream")
	for loop.CanContinue() {
		keys := loop.NextBatchKeys(ctx)
		if len(keys) == 0 {
			break
		}
		batch = rt.launchNonstreamBatch(ctx, req, keys, cacheKey, "non-stream", false)
		outcome := rt.runNonstreamBatchUntilSuccess(ctx, batch, batch.tasks, req, isGemini, loop.EmptyResponseCount, interval, true)
		loop.EmptyResponseCount = outcome.emptyResponseCount
		for outcome.pending {
			if err := writeString(w, "\n"); err != nil {
				return
			}
			outcome = rt.runNonstreamBatchUntilSuccess(ctx, batch, outcome.remaining, req, isGemini, loop.EmptyResponseCount, interval, true)
			loop.EmptyResponseCount = outcome.emptyResponseCount
		}
		if outcome.aborted {
			return
		}
		if outcome.success {
			_ = writeString(w, outcome.body)
			return
		}
		if loop.RecordBatchFailure(ctx, keys, outcome.emptyResponseCount, outcome.hasEmpty) {
			_, _, body := loop.BuildEmptyLimitError(isGemini, false)
			_ = writeBytes(w, body)
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	logAllKeysFailed(ctx, "switch_key", req.Model, "ALL")
	_, _, body := retry.BuildAllKeysFailedResponse(isGemini, req.Model, false)
	_ = writeBytes(w, body)
}
