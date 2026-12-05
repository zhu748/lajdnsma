package orchestrator

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/protocol/anthropic"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/protocol/responses"
	"lajdnsma-go/internal/upstreamerr"
)

// HandleResponsesRequest 对应 protocol_handlers.handle_responses_request。
func (rt *Runtime) HandleResponsesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*ChatResult, error) {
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
		return protocolErrorResult(err, func(message string, status int) map[string]any {
			return upstreamerr.ResponsesErrorResponse(message, status, strconv.Itoa(status))
		})
	}
	return rt.adaptResponsesResult(ctx, result, request.Model, payload), nil
}

// HandleClaudeMessagesRequest 对应 protocol_handlers.handle_claude_messages_request。
func (rt *Runtime) HandleClaudeMessagesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*ChatResult, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	request, err := anthropic.ConvertRequest(ctx, payload)
	if err != nil {
		status, body := anthropic.ErrorBody(err)
		return jsonResult(status, body), nil
	}
	settings := config.Get()
	rt.mapToAvailableModel(ctx, request, settings.ClaudeModelAliases, settings.ClaudeModelAliasesOrder, settings.ClaudeDefaultModel, "Claude 模型名已映射到 Gemini 模型")
	result, err := rt.protocolChat(ctx, request, httpReq)
	if err != nil {
		return protocolErrorResult(err, func(message string, status int) map[string]any {
			return anthropic.ErrorResponse(message, "", status)
		})
	}
	includeReasoning := openai.IncludeReasoningForRequest(request)
	return rt.adaptClaudeResult(ctx, result, request.Model, includeReasoning), nil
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

// adaptResponsesResult 对应 _adapt_json_response / 流式分支（Responses 协议）。
func (rt *Runtime) adaptResponsesResult(ctx context.Context, result *ChatResult, model string, payload map[string]any) *ChatResult {
	if result == nil {
		return nil
	}
	if result.Stream != nil {
		if result.ContentType == "application/json" {
			return rt.adaptKeepaliveResult(ctx, result, func(data map[string]any) map[string]any {
				return responses.FromChatResponse(data, payload)
			})
		}
		return rt.adaptStreamResult(ctx, result, func(encoder *streamEncoder) streamSink {
			encoder.responses = responses.NewStreamEncoderContext(ctx, model)
			return encoder.responsesSink()
		})
	}
	parsed, err := core.Unmarshal(result.Body)
	if err != nil {
		return result
	}
	data := core.AsMap(parsed)
	if bodyHasError(result.Body) {
		if errMap := core.GetMap(data, "error"); errMap != nil {
			errMap["code"] = result.StatusCode
		}
	}
	return jsonResult(result.StatusCode, responses.FromChatResponse(data, payload))
}

// adaptClaudeResult 对应 Claude 协议的非流式/保活/流式适配。
// includeReasoning 对应 chat 层是否输出 reasoning_content（include_reasoning_for_request）：
// Python 的 openai_chat_to_claude_response 只把 reasoning_content 转成 thinking 块。
func (rt *Runtime) adaptClaudeResult(ctx context.Context, result *ChatResult, model string, includeReasoning bool) *ChatResult {
	if result == nil {
		return nil
	}
	if result.Stream != nil {
		if result.ContentType == "application/json" {
			return rt.adaptKeepaliveResult(ctx, result, func(data map[string]any) map[string]any {
				if bodyHasError([]byte(marshalString(data))) {
					status := errorStatusFromMap(data)
					return anthropic.ErrorResponse(errorMessageFromMap(data), "", status)
				}
				// 保活管道里是 chat.completion（而非 Gemini 响应）：
				// 对应 Python _adapt_json_keepalive → openai_chat_to_claude_response。
				return openai.OpenAIChatToClaudeResponse(data)
			})
		}
		return rt.adaptStreamResult(ctx, result, func(encoder *streamEncoder) streamSink {
			encoder.anthropic = anthropic.NewStreamEncoder(model)
			return encoder.anthropicSink()
		})
	}
	if bodyHasError(result.Body) {
		status := result.StatusCode
		message := errorMessageFromBody(result.Body)
		return jsonResult(status, anthropic.ErrorResponse(message, "", status))
	}
	response := result.gemini
	if response == nil {
		if parsed, err := core.Unmarshal(result.Body); err == nil {
			response = core.WrapGemini(core.AsMap(parsed))
		}
	}
	if response == nil {
		return result
	}
	return jsonResult(result.StatusCode, anthropic.FromGeminiWithOptions(response, model, includeReasoning))
}

// adaptKeepaliveResult 缓冲保活流（application/json + "\n"）后转换成协议 JSON。
func (rt *Runtime) adaptKeepaliveResult(ctx context.Context, result *ChatResult, convert func(map[string]any) map[string]any) *ChatResult {
	body, err := io.ReadAll(result.Stream)
	_ = result.Stream.Close()
	if err != nil {
		return result
	}
	trimmed := string(body)
	if len(trimmed) > 0 {
		parsed, parseErr := core.Unmarshal([]byte(trimmed))
		if parseErr == nil {
			return jsonResult(result.StatusCode, convert(core.AsMap(parsed)))
		}
	}
	logging.Warnf(ctx, "保活响应解析失败，返回原始响应")
	return jsonBodyResult(result.StatusCode, result.ContentType, body)
}

// streamEncoder 承载两种协议编码器，供 adaptStreamResult 使用。
type streamEncoder struct {
	responses *responses.StreamEncoder
	anthropic *anthropic.StreamEncoder
}

// streamSink 是流式适配的写出回调。
type streamSink func(chunk *core.GeminiResponse, parsed map[string]any) (string, bool)

// responsesSink 把 OpenAI chunk 转成 Responses 事件。
func (e *streamEncoder) responsesSink() streamSink {
	return func(chunk *core.GeminiResponse, parsed map[string]any) (string, bool) {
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
	return func(chunk *core.GeminiResponse, parsed map[string]any) (string, bool) {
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
	_, cancel := context.WithCancel(ctx)
	reader, writer := io.Pipe()
	source := result.Stream
	go func() {
		defer writer.Close()
		defer source.Close()
		defer cancel()
		// 协议编码器的开场事件（Claude 的 message_start）先于任何分片写出。
		if prologue := encoder.prologue(); prologue != "" {
			if writeErr := writeString(writer, prologue); writeErr != nil {
				return
			}
		}
		iterator := openai.IterSSEJSONEvents(openai.ReaderSource(source))
		defer iterator.Close()
		finished := false
		for {
			parsed, err := iterator.Next()
			if err != nil {
				break
			}
			if len(parsed) == 0 {
				continue
			}
			event, done := sink(nil, parsed)
			if event != "" {
				if writeErr := writeString(writer, event); writeErr != nil {
					return
				}
			}
			if done {
				finished = true
				break
			}
		}
		if finished {
			return
		}
		_ = writeString(writer, encoder.finish())
	}()
	return &ChatResult{StatusCode: result.StatusCode, ContentType: "text/event-stream", Stream: newPipeStream(reader, cancel)}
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
	errMap := core.GetMap(data, "error")
	if errMap == nil {
		return "Upstream service error"
	}
	message := core.GetString(errMap, "message")
	if message == "" {
		return "Upstream service error"
	}
	return message
}

// errorStatusFromMap 对应 _error_status（protocol_nonstream.py:22-26）：
// 优先 error.code（int() 语义），转不成整数时按 type 是否“包含” rate_limit 判 429。
func errorStatusFromMap(data map[string]any) int {
	errMap := core.GetMap(data, "error")
	if errMap == nil {
		return http.StatusBadGateway
	}
	if code, ok := core.AsInt(errMap["code"]); ok {
		return int(code)
	}
	if strings.Contains(core.GetString(errMap, "type"), "rate_limit") {
		return http.StatusTooManyRequests
	}
	return http.StatusBadGateway
}
