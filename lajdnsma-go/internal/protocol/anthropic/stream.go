package anthropic

import (
	"context"
	"strings"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/stealth"
)

// pingInterval 对应 anthropic_stream.py 的 maybe_ping：每处理 15 个上游事件插入一个 ping。
const pingInterval = 15

// contentBlockState 对应 _ContentBlockState：统一管理 thinking / text 内容块的开启、关闭与重开状态机。
type contentBlockState struct {
	started bool
	stopped bool
	index   int
	block   map[string]any
}

func newContentBlockState(block map[string]any) *contentBlockState {
	return &contentBlockState{block: block}
}

// isOpen 对应 is_open：已开启且未停止。
func (s *contentBlockState) isOpen() bool { return s.started && !s.stopped }

// ensureOpen 对应 ensure_open(alloc_index)：返回需要发射的 content_block_start 事件（无需开启时为 nil）。
func (s *contentBlockState) ensureOpen(allocIndex func() int) map[string]any {
	if s.stopped {
		s.started = false
		s.stopped = false
	}
	if s.started {
		return nil
	}
	s.started = true
	s.index = allocIndex()
	copied := make(map[string]any, len(s.block))
	for k, v := range s.block {
		copied[k] = v
	}
	return map[string]any{"type": "content_block_start", "index": s.index, "content_block": copied}
}

// stop 对应 stop()：返回需要发射的 content_block_stop 事件（块未打开时为 nil）。
func (s *contentBlockState) stop() map[string]any {
	if !s.isOpen() {
		return nil
	}
	s.stopped = true
	return map[string]any{"type": "content_block_stop", "index": s.index}
}

// StreamEncoder 对应 openai_stream_to_claude_stream(body_iterator, model)：把上游 Chat Completions 流
// （Gemini 分块，或已解析的 OpenAI chunk）编码为 Anthropic Messages 的 SSE 事件文本。
//
// 上游分块先按 native_stream_handlers 的方式转换为 OpenAI chunk（共享 chunk id / created，
// tool_index_offset 随已出现的工具数递增），再经 openai.ChatStreamNormalizer 归一化，最后由本类型
// 维护 Anthropic 内容块状态机。与 Python 一致：Claude 请求的 include_reasoning 恒为 false，
// 因此 Encode 不会产生 thinking 块；需要透传 reasoning_content 时用 EncodeChunk(chunk, true)。
type StreamEncoder struct {
	model     string
	messageID string
	ctx       context.Context

	normalizer      *openai.ChatStreamNormalizer
	latestUsage     map[string]any
	thinking        *contentBlockState
	text            *contentBlockState
	toolBlocks      map[int]int // 上游 tool index → Anthropic content index
	toolOrder       []int       // content index 的首次出现顺序（对应 Python dict 的插入顺序）
	chunksSincePing int

	nextContentIndex int
	toolCount        int
	chunkID          string
	created          int64
	started          bool
	finished         bool
}

// NewStreamEncoder 创建编码器；model 写入 message_start 的 message.model。
func NewStreamEncoder(model string) *StreamEncoder {
	return &StreamEncoder{
		model:       model,
		messageID:   stealth.GenAnthropicMessageID(),
		ctx:         context.Background(),
		normalizer:  openai.NewChatStreamNormalizer(),
		latestUsage: map[string]any{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0},
		thinking:    newContentBlockState(map[string]any{"type": "thinking", "thinking": "", "signature": ""}),
		text:        newContentBlockState(map[string]any{"type": "text", "text": ""}),
		toolBlocks:  map[int]int{},
		toolOrder:   nil,
		chunkID:     stealth.GenOpenAIChunkID(),
		created:     openai.NowTS(),
	}
}

// SetContext 设置后续分块转换使用的 context（usage 记录等）。
func (e *StreamEncoder) SetContext(ctx context.Context) {
	if ctx != nil {
		e.ctx = ctx
	}
}

// Finished 报告流是否已经终止（message_stop 或 error 之后不再输出）。
func (e *StreamEncoder) Finished() bool { return e.finished }

func (e *StreamEncoder) nextIndex() int {
	index := e.nextContentIndex
	e.nextContentIndex++
	return index
}

func (e *StreamEncoder) emit(event string, payload map[string]any) string {
	return core.SSEEvent(event, payload)
}

// Start 发射 message_start（对应生成器的第一个 yield）；重复调用不会重复发射。
func (e *StreamEncoder) Start() string {
	if e.started {
		return ""
	}
	e.started = true
	return e.emit("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            e.messageID,
			"type":          "message",
			"role":          "assistant",
			"model":         e.model,
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	})
}

// Encode 把一个上游 Gemini 分块编码为 SSE 事件文本（可能包含多个 event/data 块）。
// 对应 openAI_from_Gemini(chunk, stream=True, include_reasoning=False, ...) 后逐事件处理。
func (e *StreamEncoder) Encode(chunk *core.GeminiResponse) string {
	return e.EncodeChunk(chunk, false)
}

// EncodeChunk 与 Encode 相同，但允许显式指定 include_reasoning（Python 的 Claude 路径固定为 false）。
func (e *StreamEncoder) EncodeChunk(chunk *core.GeminiResponse, includeReasoning bool) string {
	if e.finished {
		return ""
	}
	parsed := openai.FromGeminiWithOptions(e.ctx, chunk, e.model, openai.ConvertOptions{
		Stream:           true,
		IncludeReasoning: &includeReasoning,
		ChunkID:          e.chunkID,
		Created:          &e.created,
		ToolIndexOffset:  e.toolCount,
		HasToolCalls:     e.toolCount > 0,
	})
	if chunk != nil {
		e.toolCount += len(chunk.FunctionCalls())
	}
	return e.Push(parsed)
}

// Push 处理一个已解析的上游 Chat Completions chunk（对应 async for parsed in events 的循环体）。
func (e *StreamEncoder) Push(parsed map[string]any) string {
	if e.finished {
		return ""
	}
	events, _, err := e.normalizer.Push(parsed)
	if err != nil {
		// Python 的 except Exception 分支：先产生 {"error": ...}，再由 error 分支发射 Anthropic error 事件。
		return e.consume(openai.InterruptedEvent())
	}
	var sb strings.Builder
	for _, event := range events {
		sb.WriteString(e.consume(event))
	}
	return sb.String()
}

// End 对应上游迭代结束：补齐未完成的工具调用，并在缺少 finish_reason 时报告 incomplete_stream。
func (e *StreamEncoder) End() string {
	if e.finished {
		return ""
	}
	events, err := e.normalizer.End()
	if err != nil {
		return e.consume(openai.InterruptedEvent())
	}
	var sb strings.Builder
	for _, event := range events {
		sb.WriteString(e.consume(event))
	}
	return sb.String()
}

// Finish 用给定的 finish_reason 与 usage 合成终止事件并完成收尾（content_block_stop → message_delta → message_stop）。
// finishReason 为空时按 Python 流提前结束的语义发射 "Upstream stream ended without a finish reason." 错误事件。
func (e *StreamEncoder) Finish(finishReason string, usage *core.Usage) string {
	if e.finished {
		return ""
	}
	final := map[string]any{"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": nil}}}
	if finishReason != "" {
		final["choices"].([]any)[0].(map[string]any)["finish_reason"] = finishReason
	}
	if usage != nil {
		final["usage"] = map[string]any{
			"prompt_tokens":     usage.PromptTokens,
			"completion_tokens": usage.CompletionTokens,
			"total_tokens":      usage.TotalTokens,
		}
	}
	return e.Push(final)
}

// Error 发射 Anthropic error 事件并终止流（对应 parsed.get("error") 分支）。
func (e *StreamEncoder) Error(message string) string {
	if e.finished {
		return ""
	}
	e.Start()
	e.finished = true
	return e.emit("error", map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "api_error", "message": message},
	})
}

// consume 对应循环体中处理单个 parsed 事件的逻辑。
func (e *StreamEncoder) consume(parsed map[string]any) string {
	if e.finished {
		return ""
	}
	if errValue := parsed["error"]; pyTruthy(errValue) {
		message := "Upstream service error"
		if errMap, isMap := errValue.(map[string]any); isMap {
			if m, has := errMap["message"]; has {
				message = pyStr(m)
			}
		} else {
			message = pyStr(errValue)
		}
		return e.Error(message)
	}
	e.Start()
	var sb strings.Builder
	if ping := e.maybePing(); ping != "" {
		sb.WriteString(ping)
	}
	choice := map[string]any{}
	if choices, isList := parsed["choices"].([]any); isList && len(choices) > 0 {
		choice, _ = choices[0].(map[string]any)
	}
	delta, _ := choice["delta"].(map[string]any)

	if reasoningText, isStr := delta["reasoning_content"].(string); isStr && reasoningText != "" {
		if stop := e.text.stop(); stop != nil {
			sb.WriteString(e.emit("content_block_stop", stop))
		}
		if start := e.thinking.ensureOpen(e.nextIndex); start != nil {
			sb.WriteString(e.emit("content_block_start", start))
		}
		sb.WriteString(e.emit("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": e.thinking.index,
			"delta": map[string]any{"type": "thinking_delta", "thinking": reasoningText},
		}))
	}

	var signaturePayload any
	if extra, isMap := delta["extra_content"].(map[string]any); isMap {
		if google, isMap := extra["google"].(map[string]any); isMap {
			signaturePayload = firstTruthy(google["thought_signature"], google["thoughtSignature"])
		}
	}
	if pyTruthy(signaturePayload) && e.thinking.isOpen() {
		sb.WriteString(e.emit("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": e.thinking.index,
			"delta": map[string]any{"type": "signature_delta", "signature": signaturePayload},
		}))
	}

	if text, isStr := delta["content"].(string); isStr && text != "" {
		if stop := e.thinking.stop(); stop != nil {
			sb.WriteString(e.emit("content_block_stop", stop))
		}
		if start := e.text.ensureOpen(e.nextIndex); start != nil {
			sb.WriteString(e.emit("content_block_start", start))
		}
		sb.WriteString(e.emit("content_block_delta", map[string]any{
			"type":  "content_block_delta",
			"index": e.text.index,
			"delta": map[string]any{"type": "text_delta", "text": text},
		}))
	}

	if toolCalls, isList := delta["tool_calls"].([]any); isList {
		for _, raw := range toolCalls {
			toolCall, _ := raw.(map[string]any)
			toolIndex := int(pyNumber(toolCall["index"]))
			functionData, _ := toolCall["function"].(map[string]any)
			contentIndex, seen := e.toolBlocks[toolIndex]
			if !seen {
				if stop := e.thinking.stop(); stop != nil {
					sb.WriteString(e.emit("content_block_stop", stop))
				}
				if stop := e.text.stop(); stop != nil {
					sb.WriteString(e.emit("content_block_stop", stop))
				}
				contentIndex = e.nextIndex()
				e.toolBlocks[toolIndex] = contentIndex
				e.toolOrder = append(e.toolOrder, contentIndex)
				block := map[string]any{"type": "tool_use", "id": toolCall["id"], "name": functionData["name"], "input": map[string]any{}}
				if extra, isMap := toolCall["extra_content"].(map[string]any); isMap {
					if google, isMap := extra["google"].(map[string]any); isMap {
						if signature := firstTruthy(google["thought_signature"], google["thoughtSignature"]); pyTruthy(signature) {
							block["thought_signature"] = signature
						}
					}
				}
				sb.WriteString(e.emit("content_block_start", map[string]any{
					"type":          "content_block_start",
					"index":         contentIndex,
					"content_block": block,
				}))
			}
			if arguments, has := functionData["arguments"]; has && arguments != nil {
				sb.WriteString(e.emit("content_block_delta", map[string]any{
					"type":  "content_block_delta",
					"index": contentIndex,
					"delta": map[string]any{"type": "input_json_delta", "partial_json": arguments},
				}))
			}
		}
	}

	if usage, isMap := parsed["usage"].(map[string]any); isMap && len(usage) > 0 {
		e.latestUsage = openai.MergeStreamUsage(e.latestUsage, usage)
	}

	finishReason := choice["finish_reason"]
	if !pyTruthy(finishReason) {
		return sb.String()
	}
	stopReason := openai.OpenAIFinishReasonToClaudeStopReason(finishReason)

	if stop := e.text.stop(); stop != nil {
		sb.WriteString(e.emit("content_block_stop", stop))
	}
	if stop := e.thinking.stop(); stop != nil {
		sb.WriteString(e.emit("content_block_stop", stop))
	}
	for _, contentIndex := range e.toolOrder {
		sb.WriteString(e.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": contentIndex}))
	}

	if !e.text.started && !e.thinking.started && len(e.toolBlocks) == 0 {
		emptyIndex := e.nextIndex()
		sb.WriteString(e.emit("content_block_start", map[string]any{
			"type":          "content_block_start",
			"index":         emptyIndex,
			"content_block": map[string]any{"type": "text", "text": ""},
		}))
		sb.WriteString(e.emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": emptyIndex}))
	}

	sb.WriteString(e.emit("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil},
		"usage": map[string]any{"input_tokens": e.latestUsage["input_tokens"], "output_tokens": e.latestUsage["output_tokens"]},
	}))
	sb.WriteString(e.emit("message_stop", map[string]any{"type": "message_stop"}))
	e.finished = true
	return sb.String()
}

func (e *StreamEncoder) maybePing() string {
	e.chunksSincePing++
	if e.chunksSincePing < pingInterval {
		return ""
	}
	e.chunksSincePing = 0
	return e.emit("ping", map[string]any{"type": "ping", "timestamp": openai.NowISORFC3339()})
}

func firstTruthy(values ...any) any {
	for _, v := range values {
		if pyTruthy(v) {
			return v
		}
	}
	return nil
}

// pyStr 近似 Python 的 str()：None → "None"，bool → True/False。
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return t
	}
	return core.AsString(v)
}

func pyNumber(v any) float64 {
	switch t := v.(type) {
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case float64:
		return t
	}
	return 0
}
