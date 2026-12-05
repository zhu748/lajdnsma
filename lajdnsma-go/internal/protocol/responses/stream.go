package responses

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"strings"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

// 流事件名（与 app/utils/responses_stream.py 的字面量一致）。
const (
	EventResponseCreated            = "response.created"
	EventResponseInProgress         = "response.in_progress"
	EventResponseCompleted          = "response.completed"
	EventResponseIncomplete         = "response.incomplete"
	EventResponseFailed             = "response.failed"
	EventOutputItemAdded            = "response.output_item.added"
	EventOutputItemDone             = "response.output_item.done"
	EventContentPartAdded           = "response.content_part.added"
	EventContentPartDone            = "response.content_part.done"
	EventOutputTextDelta            = "response.output_text.delta"
	EventOutputTextDone             = "response.output_text.done"
	EventReasoningSummaryPartAdded  = "response.reasoning_summary_part.added"
	EventReasoningSummaryPartDone   = "response.reasoning_summary_part.done"
	EventReasoningSummaryTextDelta  = "response.reasoning_summary_text.delta"
	EventReasoningSummaryTextDone   = "response.reasoning_summary_text.done"
	EventFunctionCallArgumentsDelta = "response.function_call_arguments.delta"
	EventFunctionCallArgumentsDone  = "response.function_call_arguments.done"
)

// 输出项类型。
const (
	kindReasoning   = "reasoning"
	kindMessage     = "message"
	kindFunctionCal = "function_call"
)

// streamOutputState 对应 responses_stream.py 里的 state：
// {"kind", "index", "parts", "item"}。
type streamOutputState struct {
	kind  string
	index int
	parts []string
	item  map[string]any
}

// StreamEncoder 对应 app/utils/responses_stream.openai_stream_to_responses_stream(body_iterator, model)：
// 把 Gemini 流式分片逐个转成 Responses API 的 SSE 事件。
//
// 数据流与 Python 一致：
//
//	Gemini 分片 → openAI_from_Gemini(stream=True)（整条流共享 id/created，工具索引带偏移）
//	→ _iter_chat_stream_events 归一化（工具增量、usage 合并、终止 choice）
//	→ Responses 事件（sequence_number 从 response.created 的 1 开始递增）。
//
// 用法：Start() 写出 response.created / response.in_progress；每个上游分片调用 Encode；
// 上游结束后调用 Finish（可传入最后一个分片）；中途失败调用 Error。
// 流终止（completed / incomplete / failed）之后所有方法都返回空串。
type StreamEncoder struct {
	model string
	ctx   context.Context

	responseID string
	createdAt  int64
	sequence   int
	outputs    []*streamOutputState
	tools      map[int]*streamOutputState
	usage      map[string]any

	// chat 流（openAI_from_Gemini 的输出）在 Python 中由 chat 处理器生成：整条流共享
	// chunk id / created，tool_index_offset / has_tool_calls 随已发出的工具调用数递增。
	normalizer  *openai.ChatStreamNormalizer
	chatID      string
	chatCreated int64
	toolCount   int

	started  bool
	finished bool
}

// NewStreamEncoder 创建编码器；model 是映射后的模型名（normalized_request.model），
// 会原样写进每个 response 对象。
func NewStreamEncoder(model string) *StreamEncoder {
	return NewStreamEncoderContext(context.Background(), model)
}

// NewStreamEncoderContext 同 NewStreamEncoder，带 ctx（供按请求记录 usage）。
func NewStreamEncoderContext(ctx context.Context, model string) *StreamEncoder {
	if ctx == nil {
		ctx = context.Background()
	}
	return &StreamEncoder{
		model:       model,
		ctx:         ctx,
		responseID:  stealth.GenOpenAIResponseID(),
		createdAt:   openai.NowTS(),
		tools:       map[int]*streamOutputState{},
		usage:       map[string]any{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0},
		normalizer:  openai.NewChatStreamNormalizer(),
		chatID:      stealth.GenOpenAIChunkID(),
		chatCreated: openai.NowTS(),
	}
}

// ResponseID 返回本条响应的 id（resp_ + 30 位随机字符）。
func (e *StreamEncoder) ResponseID() string { return e.responseID }

// Finished 报告流是否已经终止（completed / incomplete / failed）。
func (e *StreamEncoder) Finished() bool { return e.finished }

// Start 写出 response.created 与 response.in_progress（sequence 1、2）。
func (e *StreamEncoder) Start() string {
	if e.started {
		return ""
	}
	e.started = true
	var sb strings.Builder
	sb.WriteString(e.emit(EventResponseCreated, map[string]any{"response": e.buildResponse("in_progress", nil, nil)}))
	sb.WriteString(e.emit(EventResponseInProgress, map[string]any{"response": e.buildResponse("in_progress", nil, nil)}))
	return sb.String()
}

// Encode 处理一个 Gemini 流式分片，返回由此产生的 Responses SSE 事件；
// 没有可见增量（例如只有 role 的首块）时返回空串。
func (e *StreamEncoder) Encode(chunk *core.GeminiResponse) string {
	if e.finished {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(e.Start())
	if chunk != nil {
		// 上游在流中返回 error 对象：透传该 error 并终止（等价于 chat 层的 {"error": ...} 事件）。
		if errValue, has := chunk.Data["error"]; has && pyTruthy(errValue) {
			sb.WriteString(e.emit(EventResponseFailed, map[string]any{
				"response": e.buildResponse("failed", nil, errValue),
			}))
			e.finished = true
			return sb.String()
		}
		created := e.chatCreated
		chat := openai.FromGeminiWithOptions(e.ctx, chunk, "", openai.ConvertOptions{
			Stream:          true,
			ChunkID:         e.chatID,
			Created:         &created,
			ToolIndexOffset: e.toolCount,
			HasToolCalls:    e.toolCount > 0,
		})
		e.toolCount += len(chunk.FunctionCalls())
		events, _, err := e.normalizer.Push(chat)
		if err != nil {
			// Python: _iter_chat_stream_events 的 except Exception 分支。
			events = []map[string]any{openai.InterruptedEvent()}
		}
		for _, event := range events {
			sb.WriteString(e.process(event))
		}
	}
	return sb.String()
}

// PushOpenAI 处理一个 chat 层已经转换好的 OpenAI 流式分片（chat.completion.chunk），
// 对应 Python 的 openai_stream_to_responses_stream 直接迭代 chat 分片；没有可见增量时返回空串。
func (e *StreamEncoder) PushOpenAI(chat map[string]any) string {
	if e.finished {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(e.Start())
	if chat == nil {
		return sb.String()
	}
	if errValue, has := chat["error"]; has && pyTruthy(errValue) {
		sb.WriteString(e.emit(EventResponseFailed, map[string]any{
			"response": e.buildResponse("failed", nil, errValue),
		}))
		e.finished = true
		return sb.String()
	}
	events, _, err := e.normalizer.Push(chat)
	if err != nil {
		events = []map[string]any{openai.InterruptedEvent()}
	}
	for _, event := range events {
		sb.WriteString(e.process(event))
	}
	return sb.String()
}

// Finish 对应上游流正常结束：先处理最后一个 Gemini 分片（rc 可为 nil），再执行
// _iter_chat_stream_events 的收尾——补发未完成的工具增量，然后发出终止 choice，
// 由此产生各输出项的 done 事件和 response.completed / response.incomplete；
// 上游没有给出 finish_reason 或流被中断时产生 response.failed。
func (e *StreamEncoder) Finish(rc *core.GeminiResponse) string {
	var sb strings.Builder
	sb.WriteString(e.Encode(rc))
	if e.finished {
		return sb.String()
	}
	sb.WriteString(e.Start())
	events, err := e.normalizer.End()
	if err != nil {
		events = []map[string]any{openai.InterruptedEvent()}
	}
	for _, event := range events {
		sb.WriteString(e.process(event))
	}
	// 收尾事件之后流一定结束；process 未写入终止事件时（理论上不会发生）按中断处理。
	if !e.finished {
		sb.WriteString(e.process(openai.InterruptedEvent()))
	}
	return sb.String()
}

// Error 在流中途失败时写出 response.failed：error 为 responses_error_response 的
// error 对象（type 按 HTTP 状态码取 rate_limit_exceeded / invalid_request_error / server_error，
// code 缺省为状态码字符串），已有输出项状态变为 incomplete。
func (e *StreamEncoder) Error(message string, statusCode int) string {
	if e.finished {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(e.Start())
	errResponse := upstreamerr.ResponsesErrorResponse(message, statusCode, nil)
	sb.WriteString(e.emit(EventResponseFailed, map[string]any{
		"response": e.buildResponse("failed", nil, errResponse["error"]),
	}))
	e.finished = true
	return sb.String()
}

// process 对应 async for parsed in events 的循环体。
func (e *StreamEncoder) process(parsed map[string]any) string {
	if parsed == nil {
		return ""
	}
	var sb strings.Builder
	if pyTruthy(parsed["error"]) {
		sb.WriteString(e.emit(EventResponseFailed, map[string]any{
			"response": e.buildResponse("failed", nil, parsed["error"]),
		}))
		e.finished = true
		return sb.String()
	}

	e.usage = openai.MergeStreamUsage(e.usage, usageOf(parsed))
	choice := firstChoice(parsed)
	delta := core.GetMap(choice, "delta")
	if delta == nil {
		delta = map[string]any{}
	}

	// 文本增量：先 reasoning_content（reasoning 项），再 content（message 项）。
	for _, field := range []struct {
		name    string
		kind    string
		eventIn string
	}{
		{"reasoning_content", kindReasoning, "reasoning_summary_text"},
		{"content", kindMessage, "output_text"},
	} {
		text, _ := delta[field.name].(string)
		if text == "" {
			continue
		}
		state := e.lastOutput(field.kind)
		if state == nil {
			state = e.addText(field.kind)
			sb.WriteString(e.startText(state))
		}
		state.parts = append(state.parts, text)
		payload := e.location(state)
		payload[indexKey(state)] = 0
		payload["delta"] = text
		sb.WriteString(e.emit("response."+field.eventIn+".delta", payload))
	}

	// 工具调用增量。
	for _, raw := range core.GetSlice(delta, "tool_calls") {
		call := core.AsMap(raw)
		if call == nil {
			continue
		}
		index, _ := core.AsInt(call["index"])
		function := core.GetMap(call, "function")
		if function == nil {
			function = map[string]any{}
		}
		state := e.tools[index]
		if state == nil {
			state = &streamOutputState{
				kind:  kindFunctionCal,
				index: len(e.outputs),
				parts: []string{},
				item: map[string]any{
					"id":        stealth.GenResponsesFunctionCallID(),
					"type":      kindFunctionCal,
					"call_id":   call["id"],
					"name":      function["name"],
					"arguments": "",
				},
			}
			if pyTruthy(call["extra_content"]) {
				state.item["extra_content"] = call["extra_content"]
			}
			e.tools[index] = state
			e.outputs = append(e.outputs, state)
			sb.WriteString(e.emit(EventOutputItemAdded, map[string]any{
				"response_id":  e.responseID,
				"output_index": state.index,
				"item":         e.itemValue(state, "in_progress"),
			}))
		}
		if pyTruthy(call["extra_content"]) {
			state.item["extra_content"] = call["extra_content"]
		}
		if arguments, has := function["arguments"]; has && arguments != nil {
			state.parts = append(state.parts, asString(arguments))
			payload := e.location(state)
			payload["delta"] = arguments
			sb.WriteString(e.emit(EventFunctionCallArgumentsDelta, payload))
		}
	}

	if !pyTruthy(choice["finish_reason"]) {
		return sb.String()
	}

	// 终止：每个输出项先发各自的 done，再发 response.output_item.done，最后发
	// response.completed / response.incomplete。
	status, details := openai.ResponsesCompletionStatus(choice["finish_reason"])
	if len(e.outputs) == 0 {
		state := e.addText(kindMessage)
		sb.WriteString(e.startText(state))
	}
	for _, state := range e.outputs {
		item, text := e.itemValue(state, status), strings.Join(state.parts, "")
		if state.kind == kindFunctionCal {
			payload := e.location(state)
			payload["name"] = item["name"]
			payload["arguments"] = text
			sb.WriteString(e.emit(EventFunctionCallArgumentsDone, payload))
		} else {
			reasoning := state.kind == kindReasoning
			payload := e.location(state)
			payload[indexKey(state)] = 0
			payload["text"] = text
			if reasoning {
				sb.WriteString(e.emit(EventReasoningSummaryTextDone, payload))
			} else {
				sb.WriteString(e.emit(EventOutputTextDone, payload))
			}
			partPayload := e.location(state)
			partPayload[indexKey(state)] = 0
			if reasoning {
				partPayload["part"] = core.GetSlice(item, "summary")[0]
				sb.WriteString(e.emit(EventReasoningSummaryPartDone, partPayload))
			} else {
				partPayload["part"] = core.GetSlice(item, "content")[0]
				sb.WriteString(e.emit(EventContentPartDone, partPayload))
			}
		}
		sb.WriteString(e.emit(EventOutputItemDone, map[string]any{
			"response_id":  e.responseID,
			"output_index": state.index,
			"item":         item,
		}))
	}
	sb.WriteString(e.emit("response."+status, map[string]any{
		"response": e.buildResponse(status, details, nil),
		"usage":    e.usage,
	}))
	e.finished = true
	return sb.String()
}

// emit 对应 event(kind, **payload)：sequence_number 先自增再写入。
func (e *StreamEncoder) emit(kind string, payload map[string]any) string {
	e.sequence++
	payload["type"] = kind
	payload["sequence_number"] = e.sequence
	return core.SSEEvent(kind, payload)
}

// buildResponse 对应 response(status, details=None, error=None)。
func (e *StreamEncoder) buildResponse(status string, details any, errValue any) map[string]any {
	output := []any{}
	for _, state := range e.outputs {
		itemStatus := status
		if status == "failed" {
			itemStatus = "incomplete"
		}
		output = append(output, e.itemValue(state, itemStatus))
	}
	return map[string]any{
		"id":                 e.responseID,
		"object":             "response",
		"created_at":         e.createdAt,
		"model":              e.model,
		"status":             status,
		"error":              errValue,
		"incomplete_details": details,
		"usage":              e.usage,
		"output":             output,
	}
}

// itemValue 对应 item_value(state, status="in_progress")：复制 state["item"] 并写入已累积的文本。
func (e *StreamEncoder) itemValue(state *streamOutputState, status string) map[string]any {
	item := make(map[string]any, len(state.item)+2)
	for key, value := range state.item {
		item[key] = value
	}
	item["status"] = status
	text := strings.Join(state.parts, "")
	switch state.kind {
	case kindFunctionCal:
		item["arguments"] = text
	case kindReasoning:
		item["summary"] = []any{map[string]any{"type": "summary_text", "text": text}}
	default:
		item["content"] = []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}
	}
	return item
}

// location 对应 location(state)。
func (e *StreamEncoder) location(state *streamOutputState) map[string]any {
	return map[string]any{
		"response_id":  e.responseID,
		"item_id":      state.item["id"],
		"output_index": state.index,
	}
}

// addText 对应 add_text(kind)：新增 reasoning / message 输出项。
func (e *StreamEncoder) addText(kind string) *streamOutputState {
	reasoning := kind == kindReasoning
	id := stealth.GenOpenAIMessageID()
	if reasoning {
		// Python 流式 reasoning 项用的是 "rs_" + uuid4().hex（32 位）。
		id = "rs_" + randomHex(16)
	}
	state := &streamOutputState{
		kind:  kind,
		index: len(e.outputs),
		parts: []string{},
		item:  map[string]any{"id": id, "type": kind},
	}
	if reasoning {
		state.item["summary"] = []any{}
	} else {
		state.item["role"] = "assistant"
		state.item["content"] = []any{}
	}
	e.outputs = append(e.outputs, state)
	return state
}

// startText 对应 start_text(state)：output_item.added + part.added。
func (e *StreamEncoder) startText(state *streamOutputState) string {
	reasoning := state.kind == kindReasoning
	var sb strings.Builder
	item := make(map[string]any, len(state.item)+1)
	for key, value := range state.item {
		item[key] = value
	}
	item["status"] = "in_progress"
	sb.WriteString(e.emit(EventOutputItemAdded, map[string]any{
		"response_id":  e.responseID,
		"output_index": state.index,
		"item":         item,
	}))
	payload := e.location(state)
	payload[indexKey(state)] = 0
	if reasoning {
		payload["part"] = map[string]any{"type": "summary_text", "text": ""}
		sb.WriteString(e.emit(EventReasoningSummaryPartAdded, payload))
	} else {
		payload["part"] = map[string]any{"type": "output_text", "text": "", "annotations": []any{}}
		sb.WriteString(e.emit(EventContentPartAdded, payload))
	}
	return sb.String()
}

// lastOutput 返回最后一个输出项，且仅当它的类型是 kind 时（Python: outputs[-1] if outputs and outputs[-1]["kind"] == kind else None）。
func (e *StreamEncoder) lastOutput(kind string) *streamOutputState {
	if len(e.outputs) == 0 {
		return nil
	}
	last := e.outputs[len(e.outputs)-1]
	if last.kind != kind {
		return nil
	}
	return last
}

// indexKey 对应 {"summary_index": 0} if reasoning else {"content_index": 0} 的键名。
func indexKey(state *streamOutputState) string {
	if state.kind == kindReasoning {
		return "summary_index"
	}
	return "content_index"
}

// firstChoice 对应 (parsed.get("choices") or [{}])[0]。
func firstChoice(parsed map[string]any) map[string]any {
	if choices := core.GetSlice(parsed, "choices"); len(choices) > 0 {
		return core.AsMap(choices[0])
	}
	return map[string]any{}
}

// usageOf 对应 parsed.get("usage") or {}。
func usageOf(parsed map[string]any) map[string]any {
	if usage := core.AsMap(parsed["usage"]); usage != nil {
		return usage
	}
	return map[string]any{}
}

// randomHex 生成 n 字节的密码学随机数的十六进制表示。
func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand 失败极罕见；退化成时间戳，保证不中断流。
		return strconv.FormatInt(openai.NowTS(), 16)
	}
	return hex.EncodeToString(buf)
}
