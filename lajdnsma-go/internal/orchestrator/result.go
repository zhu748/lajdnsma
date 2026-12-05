// Package orchestrator 对应 Python 侧 app/api 的编排层：
//   - route_runtime.py            → runtime.go
//   - chat_orchestrator.py        → chat.go
//   - request_helpers.py          → chat.go / cachekey.go
//   - orchestration_helpers.py    → models.go
//   - nonstream_*.py              → nonstream.go
//   - stream_handlers.py          → stream.go
//   - fake_stream_*.py            → fake_stream.go
//   - native_stream_handlers.py   → native_stream.go
//   - model_handlers.py           → models.go
//   - protocol_routes.py / protocol_handlers.py → protocol.go
//
// HTTP 层只做参数解析与响应写出：本包返回 *ChatResult（状态码 + Content-Type + body 或流），
// 流式响应通过 ChatResult.Stream 逐块写出，Close 时会取消上游请求（对应客户端断开）。
package orchestrator

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/protocol/openai"
)

// ChatResult 对应 Python 路由层最终写出的响应。
type ChatResult struct {
	StatusCode  int
	ContentType string
	Body        []byte
	// Stream 非 nil 时按流式响应逐块写出；此时 Body 一般为空。
	Stream io.ReadCloser

	// chatPayload preserves provider metadata before the public Chat schema is applied.
	chatPayload map[string]any
}

// HTTPError 对应 FastAPI 的 HTTPException：StatusCode + Detail（detail 会包进 {"detail": ...}）。
type HTTPError struct {
	StatusCode int
	Detail     any
}

func (e *HTTPError) Error() string {
	switch detail := e.Detail.(type) {
	case nil:
		return ""
	case string:
		return detail
	default:
		return core.AsString(detail)
	}
}

func newHTTPError(status int, detail any) *HTTPError {
	return &HTTPError{StatusCode: status, Detail: detail}
}

// jsonResult 生成 application/json 响应（对应 JSONResponse）。
func jsonResult(status int, payload any) *ChatResult {
	return &ChatResult{StatusCode: status, ContentType: "application/json", Body: []byte(marshalString(payload))}
}

func chatCompletionResult(payload map[string]any) *ChatResult {
	result := jsonResult(200, openai.ApplyChatCompletionResponseModel(payload))
	result.chatPayload = payload
	return result
}

// jsonBodyResult 用已有的 JSON 字节生成响应（对应 build_error_response 的返回值）。
func jsonBodyResult(status int, contentType string, body []byte) *ChatResult {
	if contentType == "" {
		contentType = "application/json"
	}
	return &ChatResult{StatusCode: status, ContentType: contentType, Body: body}
}

// detailResult 生成 FastAPI 默认的 {"detail": ...} 响应。
func detailResult(status int, detail any) *ChatResult {
	return jsonResult(status, map[string]any{"detail": detail})
}

// validationResult 把 prepare_request_messages 的校验错误转成 400（对应 ValidationError → HTTPException(400)）。
func validationResult(err error) *ChatResult {
	var validationErr *messages.ValidationError
	if errors.As(err, &validationErr) {
		return detailResult(validationErr.Status, validationErr.Msg)
	}
	return detailResult(400, err.Error())
}

// bodyHasError 对应 `isinstance(response, dict) and response.get("error")`。
func bodyHasError(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	parsed, err := core.Unmarshal(body)
	if err != nil {
		return false
	}
	value, ok := core.AsMap(parsed)["error"]
	return ok && truthy(value)
}

// truthy 复刻 Python 的真值判断（用于 error 对象是否为空）。
func truthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case map[string]any:
		return len(typed) > 0
	case []any:
		return len(typed) > 0
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return true
	}
}

// stringStream 把内存中的字节串当成流式响应体（对应 StreamingResponse(iter([chunk]))）。
type stringStream struct {
	reader *strings.Reader
	mu     sync.Mutex
	closed bool
}

func newStringStream(body string) io.ReadCloser {
	return &stringStream{reader: strings.NewReader(body)}
}

func (s *stringStream) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, io.EOF
	}
	return s.reader.Read(p)
}

func (s *stringStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// pipeStream 是真正的流式响应体：Read 从管道读，Close 取消上游请求（对应客户端断开）。
type pipeStream struct {
	reader *io.PipeReader
	cancel context.CancelFunc
	once   sync.Once
}

func newPipeStream(reader *io.PipeReader, cancel context.CancelFunc) *pipeStream {
	return &pipeStream{reader: reader, cancel: cancel}
}

func (p *pipeStream) Read(b []byte) (int, error) { return p.reader.Read(b) }

func (p *pipeStream) Close() error {
	p.once.Do(func() {
		if p.cancel != nil {
			p.cancel()
		}
	})
	return p.reader.Close()
}
