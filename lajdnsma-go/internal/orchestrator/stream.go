package orchestrator

import (
	"context"
	"fmt"
	"io"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/messages"
)

// streamTarget 描述流式分片最终写到哪里：聊天补全直接写 SSE，协议入口先经过编码器。
type streamTarget struct {
	onChunk func(chunk *core.GeminiResponse, sse string) error
	onDone  func() error
	onFatal func(status int, contentType string, body []byte) error
}

// chatTarget 对应直接 yield 给 StreamingResponse 的路径。
func chatTarget(w io.Writer, isGemini bool) streamTarget {
	return streamTarget{
		onChunk: func(_ *core.GeminiResponse, sse string) error { return writeString(w, sse) },
		onDone: func() error {
			// 对应 `if not is_gemini: yield sse_done()`
			if isGemini {
				return nil
			}
			return writeString(w, core.SSEDone())
		},
		onFatal: func(_ int, _ string, body []byte) error { return writeBytes(w, body) },
	}
}

func writeString(w io.Writer, text string) error {
	_, err := io.WriteString(w, text)
	return err
}

func writeBytes(w io.Writer, body []byte) error {
	_, err := w.Write(body)
	return err
}

// processStreamRequest 对应 stream_handlers.process_stream_request：
// 先校验消息（失败抛 400），再返回 SSE 流。
func (rt *Runtime) processStreamRequest(ctx context.Context, req *core.Request, cacheKey string) (*ChatResult, error) {
	if _, _, _, _, err := messages.PrepareRequestMessagesCtx(ctx, req); err != nil {
		return validationResult(err), nil
	}
	return rt.newStreamResult(ctx, req, cacheKey, nil), nil
}

// newStreamResult 建立管道流：生成器在独立 goroutine 里写，Stream.Close 取消上游请求。
// targetFor 为 nil 时使用 chatTarget（聊天补全的原始 SSE）。
func (rt *Runtime) newStreamResult(ctx context.Context, req *core.Request, cacheKey string, targetFor func(io.Writer, bool) streamTarget) *ChatResult {
	if targetFor == nil {
		targetFor = chatTarget
	}
	isGemini := req.IsGemini()
	stream := httpx.PipeStream(ctx, func(streamCtx context.Context, writer io.Writer) error {
		rt.runStreamGenerator(streamCtx, req, cacheKey, isGemini, targetFor(writer, isGemini))
		return nil
	}, nil)
	return &ChatResult{StatusCode: 200, ContentType: "text/event-stream", Stream: stream}
}

// runStreamGenerator 对应 stream_handlers.stream_response_generator。
func (rt *Runtime) runStreamGenerator(ctx context.Context, req *core.Request, cacheKey string, isGemini bool, target streamTarget) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logging.Errorf(ctx, fmt.Sprintf("流式响应生成失败：%v", recovered), "model", req.Model)
		}
	}()
	if config.CurrentGenerationSettings(ctx).Settings.FakeStreaming {
		rt.generateFakeStreamResponse(ctx, req, cacheKey, isGemini, target)
	} else {
		rt.generateNativeStreamResponse(ctx, req, cacheKey, isGemini, target)
	}
	if ctx.Err() == nil {
		_ = target.onDone()
	}
}

// errorChunk 构造中途失败的 SSE 分片（对应 {"error": {...}}）。
func errorChunk(isGemini bool, message string, code int, status string) (*core.GeminiResponse, map[string]any) {
	errorObject := map[string]any{"message": message, "code": code}
	if isGemini {
		errorObject["status"] = status
	} else {
		errorObject["type"] = "server_error"
	}
	payload := map[string]any{"error": errorObject}
	return core.WrapGemini(payload), payload
}

// errorMessageFromBody 从错误响应体里取出 message（支持纯 JSON 与 `data: {...}` 两种形态）。
func errorMessageFromBody(body []byte) string {
	text := strings.TrimSpace(string(body))
	if strings.HasPrefix(text, "data:") {
		text = strings.TrimSpace(strings.TrimPrefix(text, "data:"))
	}
	if parsed, err := core.Unmarshal([]byte(text)); err == nil {
		if errMap := core.GetMap(core.AsMap(parsed), "error"); errMap != nil {
			if message := core.GetString(errMap, "message"); message != "" {
				return message
			}
		}
	}
	return text
}
