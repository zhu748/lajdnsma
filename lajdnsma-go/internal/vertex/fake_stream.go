// 对应 app/vertex/fake_stream.py：Vertex 统一伪流式原语——心跳保活 + 分块 SSE 回放 +
// 统一错误帧。供 Gemini 原生路径（api_helpers.go）与 OpenAI Direct 路径
// （routes_openai_direct.go）共享。

package vertex

import (
	"context"
	"io"
	"strings"
	"time"

	"lajdnsma-go/internal/core"
)

// replaySleep 允许测试替换真实等待（默认按 Python 的 asyncio.sleep 语义阻塞）。
var replaySleep = func(ctx context.Context, duration time.Duration) error {
	if duration <= 0 {
		return nil
	}
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// buildOpenAIChunk 对应 build_openai_chunk：构造单条 chat.completion.chunk 的 SSE 帧。
func buildOpenAIChunk(responseID string, createdTS int64, model string, delta map[string]any, finishReason *string, usage map[string]any, candidateCount int) string {
	if candidateCount < 1 {
		candidateCount = 1
	}
	choices := make([]any, 0, candidateCount)
	for i := 0; i < candidateCount; i++ {
		deltaCopy := make(map[string]any, len(delta))
		for key, value := range delta {
			deltaCopy[key] = value
		}
		choices = append(choices, map[string]any{
			"index":         i,
			"delta":         deltaCopy,
			"finish_reason": finishReason,
		})
	}
	payload := map[string]any{
		"id":      responseID,
		"object":  "chat.completion.chunk",
		"created": createdTS,
		"model":   model,
		"choices": choices,
	}
	if usage != nil {
		payload["usage"] = usage
	}
	return core.SSEData(payload)
}

// sseErrorAndDone 对应 sse_error_and_done：返回标准 (error_sse_chunk, done_sse_chunk)。
func sseErrorAndDone(errorPayload map[string]any) (string, string) {
	return core.SSEData(errorPayload), core.SSEDone()
}

// keepaliveOptions 对应 run_task_with_keepalive 的关键字参数。
type keepaliveOptions struct {
	ResponseID      string
	CreatedTS       int64
	Model           string
	IntervalSeconds float64
}

// runTaskWithKeepalive 对应 run_task_with_keepalive：等待后台任务完成，
// 等待期间按带 ±25% 抖动的间隔持续输出空 delta 心跳。
func runTaskWithKeepalive[T any](ctx context.Context, writer io.Writer, opts keepaliveOptions, task func() (T, error)) (T, error) {
	type taskResult struct {
		value T
		err   error
	}
	done := make(chan taskResult, 1)
	go func() {
		value, err := task()
		done <- taskResult{value: value, err: err}
	}()

	var zero T
	for {
		select {
		case result := <-done:
			return result.value, result.err
		default:
		}
		if opts.IntervalSeconds <= 0 {
			result := <-done
			return result.value, result.err
		}
		heartbeat := buildOpenAIChunk(opts.ResponseID, opts.CreatedTS, opts.Model, map[string]any{}, nil, nil, 1)
		if _, err := io.WriteString(writer, heartbeat); err != nil {
			return zero, err
		}
		delay := time.Duration(opts.IntervalSeconds * randomUniform(0.75, 1.25) * float64(time.Second))
		if err := replaySleep(ctx, delay); err != nil {
			return zero, err
		}
	}
}

// replayOptions 对应 replay_as_sse 的关键字参数。
type replayOptions struct {
	ResponseID          string
	CreatedTS           int64
	Model               string
	ReasoningText       string
	ContentText         string
	ToolCalls           []map[string]any
	FinishReason        string
	Usage               map[string]any
	EmitRoleChunk       bool
	ToolCallsBeforeText bool
}

// replayAsSSE 对应 replay_as_sse：把完整上游回复以自然分块节奏回放为标准 OpenAI SSE
// 帧序列（含 [DONE]）。
func replayAsSSE(ctx context.Context, writer io.Writer, opts replayOptions) error {
	createdTS := opts.CreatedTS
	if createdTS == 0 {
		createdTS = time.Now().Unix()
	}
	writeChunk := func(delta map[string]any, finishReason *string, usage map[string]any) error {
		_, err := io.WriteString(writer, buildOpenAIChunk(opts.ResponseID, createdTS, opts.Model, delta, finishReason, usage, 1))
		return err
	}

	if len(opts.ToolCalls) > 0 && opts.ToolCallsBeforeText {
		if err := writeChunk(map[string]any{"tool_calls": opts.ToolCalls}, nil, nil); err != nil {
			return err
		}
	}

	if opts.ReasoningText != "" {
		if err := writeChunk(map[string]any{"reasoning_content": opts.ReasoningText}, nil, nil); err != nil {
			return err
		}
		if opts.ContentText != "" {
			if err := replaySleep(ctx, 50*time.Millisecond); err != nil {
				return err
			}
		}
	}

	if opts.ContentText != "" {
		if opts.EmitRoleChunk {
			if err := writeChunk(map[string]any{"role": "assistant"}, nil, nil); err != nil {
				return err
			}
		}
		chunkSize := 24 + randomInt(0, 72)
		if chunkSize < 20 {
			chunkSize = 20
		}
		runes := []rune(opts.ContentText)
		for start := 0; start < len(runes); start += chunkSize {
			end := start + chunkSize
			if end > len(runes) {
				end = len(runes)
			}
			if err := writeChunk(map[string]any{"content": string(runes[start:end])}, nil, nil); err != nil {
				return err
			}
			if end < len(runes) {
				if err := replaySleep(ctx, time.Duration(randomUniform(0.02, 0.15)*float64(time.Second))); err != nil {
					return err
				}
			}
		}
	}

	if len(opts.ToolCalls) > 0 && !opts.ToolCallsBeforeText {
		if err := writeChunk(map[string]any{"tool_calls": opts.ToolCalls}, nil, nil); err != nil {
			return err
		}
	}

	finishReason := opts.FinishReason
	if finishReason == "" {
		finishReason = "stop"
	}
	if err := writeChunk(map[string]any{}, &finishReason, opts.Usage); err != nil {
		return err
	}
	_, err := io.WriteString(writer, core.SSEDone())
	return err
}

// splitForTest 仅供测试观察分块边界。
func splitForTest(text string, chunkSize int) []string {
	if chunkSize <= 0 {
		return []string{text}
	}
	runes := []rune(text)
	parts := make([]string, 0, len(runes)/chunkSize+1)
	for start := 0; start < len(runes); start += chunkSize {
		end := start + chunkSize
		if end > len(runes) {
			end = len(runes)
		}
		parts = append(parts, string(runes[start:end]))
	}
	if len(parts) == 0 {
		return []string{}
	}
	return parts
}

// joinDeltas 把 SSE 帧里的 content 增量拼回全文（测试辅助）。
func joinDeltas(frames []string) string {
	var builder strings.Builder
	for _, frame := range frames {
		payload := strings.TrimPrefix(frame, "data: ")
		payload = strings.TrimSpace(payload)
		if payload == "[DONE]" || payload == "" {
			continue
		}
		parsed, err := core.Unmarshal([]byte(payload))
		if err != nil {
			continue
		}
		object := core.AsMap(parsed)
		for _, rawChoice := range core.GetSlice(object, "choices") {
			choice := core.AsMap(rawChoice)
			delta := core.GetMap(choice, "delta")
			if content, ok := delta["content"].(string); ok {
				builder.WriteString(content)
			}
		}
	}
	return builder.String()
}
