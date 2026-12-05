package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/protocol/anthropic"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/protocol/responses"
	"lajdnsma-go/internal/upstreamerr"
)

// HandleResponsesRequest 对应 protocol_handlers.handle_responses_request。
func (rt *Runtime) HandleResponsesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*ChatResult, error) {
	ctx = config.WithGenerationSettings(ctx)
	if payload == nil {
		payload = map[string]any{}
	}
	request, err := responses.ConvertRequest(ctx, payload)
	if err != nil {
		status, body := responses.ErrorResponse(err)
		return jsonResult(status, body), nil
	}
	result, err := rt.protocolChat(ctx, request, httpReq)
	if err != nil {
		return protocolErrorResult(err, responsesErrorBody)
	}
	return rt.adaptResponsesResult(ctx, result, request.Model, payload), nil
}

// HandleClaudeMessagesRequest 对应 protocol_handlers.handle_claude_messages_request。
func (rt *Runtime) HandleClaudeMessagesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*ChatResult, error) {
	ctx = config.WithGenerationSettings(ctx)
	if payload == nil {
		payload = map[string]any{}
	}
	request, err := anthropic.ConvertRequest(ctx, payload)
	if err != nil {
		status, body := anthropic.ErrorBody(err)
		return jsonResult(status, body), nil
	}
	settings := config.CurrentGenerationSettings(ctx).Settings
	rt.mapToAvailableModel(ctx, request, settings.ClaudeModelAliases, settings.ClaudeModelAliasesOrder, settings.ClaudeDefaultModel, "Claude 模型名已映射到 Gemini 模型")
	result, err := rt.protocolChat(ctx, request, httpReq)
	if err != nil {
		return protocolErrorResult(err, claudeErrorBody)
	}
	return rt.adaptClaudeResult(ctx, result, request.Model), nil
}

// protocolChat 把协议请求转成 OpenAI 请求后复用同一条 chat 链路。
func (rt *Runtime) protocolChat(ctx context.Context, request *core.ChatCompletionRequest, httpReq *http.Request) (*ChatResult, error) {
	return rt.dispatchChat(ctx, core.NewOpenAIRequest(request), httpReq)
}

// protocolErrorResult 把编排层错误转成协议错误体。
func protocolErrorResult(err error, build func(message string, status int) map[string]any) (*ChatResult, error) {
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return jsonResult(httpErr.StatusCode, build(core.AsString(httpErr.Detail), httpErr.StatusCode)), nil
	}
	return nil, err
}

func responsesErrorBody(message string, status int) map[string]any {
	return upstreamerr.ResponsesErrorResponse(message, status, strconv.Itoa(status))
}

func claudeErrorBody(message string, status int) map[string]any {
	return anthropic.ErrorResponse(message, "", status)
}

func (rt *Runtime) adaptResponsesResult(ctx context.Context, result *ChatResult, model string, payload map[string]any) *ChatResult {
	if result != nil && result.Stream != nil && result.ContentType != "application/json" {
		return rt.adaptStreamResult(ctx, result, func(encoder *streamEncoder) streamSink {
			encoder.responses = responses.NewStreamEncoderContext(ctx, model)
			return encoder.responsesSink()
		})
	}
	return adaptProtocolJSON(ctx, result, func(data map[string]any) map[string]any {
		return responses.FromChatResponse(data, payload)
	}, responsesErrorBody)
}

func (rt *Runtime) adaptClaudeResult(ctx context.Context, result *ChatResult, model string) *ChatResult {
	if result != nil && result.Stream != nil && result.ContentType != "application/json" {
		return rt.adaptStreamResult(ctx, result, func(encoder *streamEncoder) streamSink {
			encoder.anthropic = anthropic.NewStreamEncoder(model)
			return encoder.anthropicSink()
		})
	}
	return adaptProtocolJSON(ctx, result, openai.OpenAIChatToClaudeResponse, claudeErrorBody)
}

func adaptProtocolJSON(ctx context.Context, result *ChatResult, convert func(map[string]any) map[string]any, errorBody func(string, int) map[string]any) *ChatResult {
	if result == nil {
		return nil
	}
	convertResult := func(data map[string]any) map[string]any {
		status := result.StatusCode
		if status < http.StatusBadRequest && truthy(data["error"]) {
			// JSON keepalive commits HTTP 200 before the upstream result is known.
			status = errorStatusFromMap(data)
		}
		if status >= http.StatusBadRequest {
			return errorBody(errorMessageFromMap(data), status)
		}
		return convert(data)
	}
	if result.Stream != nil {
		return transformProtocolStream(ctx, result, func(streamCtx context.Context, dst io.Writer, src io.Reader) error {
			return convertKeepaliveJSON(streamCtx, dst, src, convertResult)
		})
	}
	if result.chatPayload != nil {
		return jsonResult(result.StatusCode, convertResult(result.chatPayload))
	}
	decoded, err := core.Unmarshal(result.Body)
	data := core.AsMap(decoded)
	if err != nil || data == nil {
		return result
	}
	return jsonResult(result.StatusCode, convertResult(data))
}

// Forward leading JSON whitespace as it arrives, then convert the complete object.
func convertKeepaliveJSON(ctx context.Context, dst io.Writer, src io.Reader, convert func(map[string]any) map[string]any) error {
	var body bytes.Buffer
	var buf [4096]byte
	for {
		n, err := src.Read(buf[:])
		chunk := buf[:n]
		if body.Len() == 0 {
			payload := bytes.TrimLeft(chunk, " \t\r\n")
			if whitespace := len(chunk) - len(payload); whitespace > 0 {
				if err := writeBytes(dst, chunk[:whitespace]); err != nil {
					return err
				}
			}
			chunk = payload
		}
		_, _ = body.Write(chunk)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	decoded, err := core.Unmarshal(body.Bytes())
	payload := core.AsMap(decoded)
	if err != nil || payload == nil {
		logging.Warnf(ctx, "保活响应解析失败，返回原始响应")
		return writeBytes(dst, body.Bytes())
	}
	return writeString(dst, marshalString(convert(payload)))
}

// Closing the downstream stream also closes the upstream reader, including when
// the converter is blocked waiting for the next chunk.
func transformProtocolStream(ctx context.Context, result *ChatResult, transform func(context.Context, io.Writer, io.Reader) error) *ChatResult {
	source := result.Stream
	stream := httpx.PipeStream(ctx, func(streamCtx context.Context, writer io.Writer) error {
		return transform(streamCtx, writer, source)
	}, func() { _ = source.Close() })
	return &ChatResult{StatusCode: result.StatusCode, ContentType: result.ContentType, Stream: stream}
}

// streamEncoder 承载两种协议编码器，供 adaptStreamResult 使用。
type streamEncoder struct {
	responses *responses.StreamEncoder
	anthropic *anthropic.StreamEncoder
}

// streamSink 是流式适配的写出回调。
type streamSink func(parsed map[string]any) (string, bool)

// responsesSink 把 OpenAI chunk 转成 Responses 事件。
func (e *streamEncoder) responsesSink() streamSink {
	return func(parsed map[string]any) (string, bool) {
		if parsed == nil {
			return "", false
		}
		// chat 层的分片里带 error 对象：透传为 response.failed 并终止。
		if truthy(parsed["error"]) {
			return e.responses.Error(errorMessageFromMap(parsed), errorStatusFromMap(parsed)), true
		}
		return e.responses.PushOpenAI(parsed), e.responses.Finished()
	}
}

// anthropicSink 把 OpenAI chunk 转成 Claude 事件。
func (e *streamEncoder) anthropicSink() streamSink {
	return func(parsed map[string]any) (string, bool) {
		if parsed == nil {
			return "", false
		}
		if truthy(parsed["error"]) {
			return e.anthropic.Push(map[string]any{"error": parsed["error"]}), true
		}
		return e.anthropic.Push(parsed), e.anthropic.Finished()
	}
}

// adaptStreamResult 读取上游 SSE 分片，经协议编码器重新写出。
func (rt *Runtime) adaptStreamResult(ctx context.Context, result *ChatResult, makeSink func(*streamEncoder) streamSink) *ChatResult {
	encoder := &streamEncoder{}
	sink := makeSink(encoder)
	return transformProtocolStream(ctx, result, func(streamCtx context.Context, writer io.Writer, source io.Reader) error {
		// 协议编码器的开场事件（Claude 的 message_start）先于任何分片写出。
		if prologue := encoder.prologue(); prologue != "" {
			if err := writeString(writer, prologue); err != nil {
				return err
			}
		}
		iterator := openai.IterSSEJSONEvents(openai.ReaderSource(source))
		defer iterator.Close()
		for {
			parsed, err := iterator.Next()
			if errors.Is(err, io.EOF) {
				return writeString(writer, encoder.finish())
			}
			if err != nil {
				if streamCtx.Err() != nil {
					return streamCtx.Err()
				}
				logging.Warnf(streamCtx, "读取上游事件流失败", "error", err.Error())
				_, payload := errorChunk(false, "Upstream stream interrupted.", http.StatusBadGateway, "")
				event, _ := sink(payload)
				return writeString(writer, event)
			}
			if len(parsed) == 0 {
				continue
			}
			event, done := sink(parsed)
			if event != "" {
				if err := writeString(writer, event); err != nil {
					return err
				}
			}
			if done {
				return nil
			}
		}
	})
}

// finish 收尾：Responses 发 response.completed，Claude 发 message_stop。
func (e *streamEncoder) finish() string {
	if e.responses != nil {
		return e.responses.Finish(nil)
	}
	if e.anthropic != nil {
		return e.anthropic.End()
	}
	return ""
}

// prologue 返回编码器在首个分片之前需要写出的事件。
//
// 两个协议都必须「先发开场、再等上游」：Python 的 responses_stream 在生成器一启动就
// yield response.created + response.in_progress（responses_stream.py:63-64），
// 不等任何上游分片；否则上游慢或首包即错时，客户端会先看到 response.failed 而从未
// 收到 response.created。Claude 的 message_start 同理（anthropic_stream.py）。
func (e *streamEncoder) prologue() string {
	if e.responses != nil {
		return e.responses.Start()
	}
	if e.anthropic != nil {
		return e.anthropic.Start()
	}
	return ""
}

// errorMessageFromMap 取 {"error": {"message": ...}} 里的 message。
func errorMessageFromMap(data map[string]any) string {
	if message := core.GetString(core.GetMap(data, "error"), "message"); message != "" {
		return message
	}
	if detail := core.GetString(data, "detail"); detail != "" {
		return detail
	}
	return "Upstream service error"
}

// errorStatusFromMap 对应 _error_status（protocol_nonstream.py:22-26）：
// 优先 error.code（int() 语义），转不成整数时按 type 是否“包含” rate_limit 判 429。
func errorStatusFromMap(data map[string]any) int {
	errMap := core.GetMap(data, "error")
	if errMap == nil {
		return http.StatusBadGateway
	}
	code, numeric := core.AsInt(errMap["code"])
	if !numeric {
		code, _ = strconv.Atoi(core.GetString(errMap, "code"))
	}
	if code >= 400 && code <= 599 {
		return code
	}
	if strings.Contains(core.GetString(errMap, "type"), "rate_limit") {
		return http.StatusTooManyRequests
	}
	return http.StatusBadGateway
}
