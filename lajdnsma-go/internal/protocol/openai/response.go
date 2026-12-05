// Package openai 对应 Python 侧 app/utils/response.py、protocol_common.py、
// protocol_validation.py、protocol_nonstream.py、tool_deltas.py、
// gemini_response_processing.py、error_response.py：
// Gemini 响应 → OpenAI 兼容响应的转换，以及 Responses / Claude 适配层共用的协议底座。
package openai

import (
	"context"
	"maps"
	"strings"
	"time"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/stealth"
)

// timeNow 便于测试替换；生产路径恒为 time.Now。
var timeNow = time.Now

// RecordResponseUsage 对应 app/utils/logging.py 的 record_response_usage(usage_metadata)：
// 把上游 usageMetadata 补入“当前请求报告”，不输出日志。Python 通过 contextvar 找到当前报告；
// Go 侧 logging 包的 ctx 键不可见，因此由可观测层注入实现（从 ctx 取报告），nil 表示不记录。
// 只允许在启动阶段赋值。
var RecordResponseUsage func(ctx context.Context, usageMetadata map[string]any)

func recordResponseUsage(ctx context.Context, usageMetadata map[string]any) {
	if RecordResponseUsage != nil {
		RecordResponseUsage(ctx, usageMetadata)
	}
}

// NowTS 对应 protocol_common._now_ts：int(time.time())。
func NowTS() int64 { return timeNow().Unix() }

// ---- app/utils/response.py ----

// GeminiFinishReasonMap 对应 GEMINI_FINISH_REASON_MAP。
var GeminiFinishReasonMap = map[string]string{
	"STOP":               "stop",
	"MAX_TOKENS":         "length",
	"SAFETY":             "content_filter",
	"RECITATION":         "content_filter",
	"BLOCKLIST":          "content_filter",
	"PROHIBITED_CONTENT": "content_filter",
	"SPII":               "content_filter",
}

// NormalizeFinishReason 对应 normalize_finish_reason(reason, default=None)：
// 空原因 → fallback（nil 即 Python 的 None）；未映射的原因在 fallback 为 nil 时原样返回。
func NormalizeFinishReason(reason string, fallback *string) any {
	if reason == "" {
		if fallback == nil {
			return nil
		}
		return *fallback
	}
	if mapped, ok := GeminiFinishReasonMap[strings.ToUpper(reason)]; ok {
		return mapped
	}
	if fallback != nil {
		return *fallback
	}
	return reason
}

// NormalizeFinishReasonOrDefault 是带默认值的变体（vertex 侧 default="stop"）。
func NormalizeFinishReasonOrDefault(reason, fallback string) string {
	v, _ := NormalizeFinishReason(reason, &fallback).(string)
	return v
}

// IncludeReasoningForRequest 对应 include_reasoning_for_request(chat_request)：
// expose_reasoning 显式给出时以它为准，否则取 enable_thinking（默认 true）。
//
// 通过 core.ChatCompletionRequest.ExposeReasoningProvided 区分“未提供”与 false。
func IncludeReasoningForRequest(req *core.ChatCompletionRequest) bool {
	if req == nil {
		return true
	}
	if req.ExposeReasoningProvided {
		// 请求体显式给出了 expose_reasoning（含 false）：以请求为准
		return req.ExposeReasoning
	}
	return req.EnableThinkingOrDefault()
}

// ConvertOptions 对应 openAI_from_Gemini 的关键字参数（model 之外的）。
type ConvertOptions struct {
	// Stream 为 true 时生成 chat.completion.chunk（delta），否则生成 chat.completion（message）。
	Stream bool
	// IncludeReasoning 对应 include_reasoning；nil 表示 true。
	IncludeReasoning *bool
	// ChunkID 对应 chunk_id：同一条流式补全共享的 id；空串表示生成新 id。
	ChunkID string
	// Created 对应 created：与 ChunkID 配套的共享创建时间戳；nil 表示当前时间。
	Created *int64
	// ToolIndexOffset 对应 tool_index_offset：流式 tool_calls.index 的偏移。
	ToolIndexOffset int
	// HasToolCalls 对应 has_tool_calls：此前已有工具调用时，结束块也标记 tool_calls。
	HasToolCalls bool
}

// FromGemini 对应 openAI_from_Gemini(response, stream=stream, include_reasoning=True)：
// model 非空时作为响应 model 回显（相当于先 set_model），否则使用 rc 自带的 model。
// 返回通用 map；流式块用 ChunkToSSE 序列化为 SSE 文本。
func FromGemini(rc *core.GeminiResponse, model string, stream bool) map[string]any {
	return FromGeminiContext(context.Background(), rc, model, stream)
}

// FromGeminiContext 同 FromGemini，带 ctx（供 RecordResponseUsage 等按请求记录）。
func FromGeminiContext(ctx context.Context, rc *core.GeminiResponse, model string, stream bool) map[string]any {
	return FromGeminiWithOptions(ctx, rc, model, ConvertOptions{Stream: stream})
}

// FromGeminiChunk 对应 openAI_from_Gemini(response, stream=True, ...)：生成流式块（map 形式）。
func FromGeminiChunk(rc *core.GeminiResponse, model string) map[string]any {
	return FromGeminiChunkContext(context.Background(), rc, model)
}

// FromGeminiChunkContext 同 FromGeminiChunk，带 ctx。
func FromGeminiChunkContext(ctx context.Context, rc *core.GeminiResponse, model string) map[string]any {
	return FromGeminiWithOptions(ctx, rc, model, ConvertOptions{Stream: true})
}

// FromGeminiWithOptions 完整对应 openAI_from_Gemini 的全部参数。
func FromGeminiWithOptions(ctx context.Context, rc *core.GeminiResponse, model string, opts ConvertOptions) map[string]any {
	if rc == nil {
		// Python 对 None 响应会直接抛 AttributeError；这里按空响应处理，避免编排层崩溃。
		rc = core.WrapGemini(nil)
	}
	if rc.Data != nil {
		recordResponseUsage(ctx, core.GetMap(rc.Data, "usageMetadata"))
	}
	now := NowTS()
	if opts.Created != nil {
		now = *opts.Created
	}
	chunkID := opts.ChunkID
	if chunkID == "" {
		chunkID = stealth.GenOpenAIChunkID()
	}
	includeReasoning := opts.IncludeReasoning == nil || *opts.IncludeReasoning
	responseModel := rc.Model()
	if model != "" {
		responseModel = model
	}

	choice := map[string]any{"index": 0, "finish_reason": NormalizeFinishReason(rc.FinishReason(), nil)}
	formatted := map[string]any{
		"id":      chunkID,
		"created": now,
		"model":   responseModel,
		"choices": []any{choice},
	}

	// 准备 usage 数据，处理属性缺失或为 None 的情况
	promptRaw, candidatesRaw, totalRaw, reasoningRaw := rc.PromptTokenCount(), rc.CandidatesTokenCount(), rc.TotalTokenCount(), rc.ThoughtsTokenCount()
	promptTokens, completionTokens, totalTokens := intOrZero(promptRaw), intOrZero(candidatesRaw), intOrZero(totalRaw)
	usageData := map[string]any{
		"prompt_tokens":     promptTokens,
		"completion_tokens": completionTokens,
		"total_tokens":      totalTokens,
	}
	if reasoningRaw != nil {
		reasoningTokens := *reasoningRaw
		completionTokens += reasoningTokens
		usageData["completion_tokens"] = completionTokens
		usageData["completion_tokens_details"] = map[string]any{"reasoning_tokens": reasoningTokens}
	}
	// 对应 if not total_tokens_raw：缺失时用（已含 reasoning 的）completion_tokens 补齐。
	if totalRaw == nil || *totalRaw == 0 {
		usageData["total_tokens"] = promptTokens + completionTokens
	}

	if (len(rc.FunctionCalls()) > 0 || opts.HasToolCalls) && (!opts.Stream || rc.FinishReason() != "") {
		if finish, _ := choice["finish_reason"].(string); choice["finish_reason"] == nil || finish == "stop" {
			choice["finish_reason"] = "tool_calls"
		}
	}

	contentChunk := map[string]any{}
	thoughts := rc.Thoughts()
	if functionCalls := rc.FunctionCalls(); len(functionCalls) > 0 {
		toolCalls := []any{}
		// 处理函数调用的每一部分
		for index, part := range functionCalls {
			functionName, hasName := part["name"]
			if !hasName {
				functionName = nil
			}
			// Gemini 的 args 是 dict, OpenAI 需要 string
			args, hasArgs := part["args"]
			if !hasArgs {
				args = map[string]any{}
			}
			functionArgsStr := marshalArgs(args)

			toolCallID, hasID := part["id"]
			if !hasID || !pyTruthy(toolCallID) {
				toolCallID = stealth.GenOpenAIToolCallID(pyStr(functionName))
			}
			function := map[string]any{"name": functionName, "arguments": functionArgsStr}
			toolCall := map[string]any{"id": toolCallID, "type": "function", "function": function}
			if extra := part["extra_content"]; pyTruthy(extra) {
				toolCall["extra_content"] = extra
			}
			if opts.Stream {
				toolCall["index"] = index + opts.ToolIndexOffset
			}
			toolCalls = append(toolCalls, toolCall)
		}

		content := any(rc.Text())
		if rc.Text() == "" {
			content = nil
		}
		contentChunk = map[string]any{"role": "assistant", "content": content, "tool_calls": toolCalls}
		if includeReasoning && thoughts != nil {
			contentChunk["reasoning_content"] = *thoughts
		}
	} else if rc.Text() != "" || (includeReasoning && thoughts != nil) {
		contentChunk = map[string]any{"role": "assistant", "content": rc.Text()}
		if includeReasoning && thoughts != nil {
			contentChunk["reasoning_content"] = *thoughts
		}
	}

	if opts.Stream {
		choice["delta"] = contentChunk
		formatted["object"] = "chat.completion.chunk"
		// Preserve usage-only chunks as well as usage on the finish chunk.
		if rc.FinishReason() != "" || promptRaw != nil || candidatesRaw != nil || totalRaw != nil || reasoningRaw != nil {
			formatted["usage"] = usageData
		}
		return formatted
	}

	if len(contentChunk) == 0 {
		contentChunk = map[string]any{"role": "assistant", "content": nil}
	}
	choice["message"] = contentChunk
	formatted["object"] = "chat.completion"
	// 非流式响应总是包含 usage 字段，以满足 response_model 验证
	formatted["usage"] = usageData
	return formatted
}

// marshalArgs 对应 json.dumps(args, ensure_ascii=False)（参数缺失时为 {}，显式 null 为 "null"）。
// 输出与 Python 同样的分隔符；差异仅在于对象键顺序（Go 按字典序，Python 保留插入顺序）。
func marshalArgs(args any) string {
	s, err := pyDumps(args)
	if err != nil {
		// NaN / Infinity：Python 会输出非法 JSON 的 NaN，这里退回 null 以保持 JSON 合法。
		return "null"
	}
	return s
}

// TextOptions 对应 openAI_from_text 的关键字参数。
type TextOptions struct {
	Model           string // 默认 "gemini"
	Content         string // 空串等价于 Python 的 None / ""（不携带 content）
	FinishReason    *string
	TotalTokenCount int
	Stream          bool
	Role            string // 默认 "assistant"
}

// FromText 对应 openAI_from_text(model=model, content=text, stream=stream)：
// 根据传入参数创建 OpenAI 标准响应对象块（map 形式；流式用 ChunkToSSE 序列化）。
func FromText(text, model string, stream bool) map[string]any {
	return FromTextWithOptions(TextOptions{Model: model, Content: text, Stream: stream})
}

// FromTextWithOptions 完整对应 openAI_from_text 的全部参数。
func FromTextWithOptions(opts TextOptions) map[string]any {
	model := opts.Model
	if model == "" {
		model = "gemini"
	}
	role := opts.Role
	if role == "" {
		role = "assistant"
	}
	// Strong random chunk id (replaces chatcmpl-{ts}).
	chunkID := stealth.GenOpenAIChunkID()
	contentChunk := map[string]any{}
	choice := map[string]any{"index": 0, "finish_reason": any(nil)}
	if opts.FinishReason != nil {
		choice["finish_reason"] = *opts.FinishReason
	}
	formatted := map[string]any{
		"id":      chunkID,
		"created": NowTS(),
		"model":   model,
		"choices": []any{choice},
	}

	if opts.Content != "" {
		contentChunk = map[string]any{"role": role, "content": opts.Content}
	}

	if opts.FinishReason != nil {
		formatted["usage"] = map[string]any{"total_tokens": opts.TotalTokenCount}
	}

	if opts.Stream {
		choice["delta"] = contentChunk
		formatted["object"] = "chat.completion.chunk"
	} else {
		choice["message"] = contentChunk
		formatted["object"] = "chat.completion"
	}
	return formatted
}

// ApplyChatCompletionResponseModel 对应 FastAPI 路由上的 response_model=ChatCompletionResponse：
// 非流式 /v1/chat/completions 的字典会被 Pydantic 重新序列化，缺失的可选字段以 null 出现
// （message.tool_calls / message.reasoning_content / usage.completion_tokens_details），
// 模型之外的多余键被丢弃，缺失 usage 时补默认 Usage。流式响应与错误响应不经过该模型。
// 返回新的 map，不修改入参。
func ApplyChatCompletionResponseModel(payload map[string]any) map[string]any {
	out := map[string]any{
		"id":      payload["id"],
		"object":  payload["object"],
		"created": payload["created"],
		"model":   payload["model"],
	}
	choices := []any{}
	for _, raw := range core.GetSlice(payload, "choices") {
		src := core.AsMap(raw)
		if src == nil {
			continue
		}
		messageSrc := core.GetMap(src, "message")
		message := map[string]any{
			"role":              messageSrc["role"],
			"content":           messageSrc["content"],
			"tool_calls":        messageSrc["tool_calls"],
			"reasoning_content": messageSrc["reasoning_content"],
		}
		choices = append(choices, map[string]any{
			"index":         src["index"],
			"message":       message,
			"finish_reason": src["finish_reason"],
		})
	}
	out["choices"] = choices

	usageSrc := core.GetMap(payload, "usage")
	out["usage"] = map[string]any{
		"prompt_tokens":             intOrZero2(usageSrc["prompt_tokens"]),
		"completion_tokens":         intOrZero2(usageSrc["completion_tokens"]),
		"total_tokens":              intOrZero2(usageSrc["total_tokens"]),
		"completion_tokens_details": usageSrc["completion_tokens_details"],
	}
	return out
}

// EnsureGeminiTimingFields 对应 ensure_gemini_timing_fields：补齐 Gemini 响应中的时间字段。
func EnsureGeminiTimingFields(payload map[string]any) map[string]any {
	if payload == nil {
		return nil
	}
	hasID := pyTruthy(payload["responseId"])
	hasTime := pyTruthy(payload["createTime"])
	if !hasID || !hasTime {
		// The same upstream response can still be in the cache while the first
		// caller is formatting it. Keep the shared payload immutable.
		payload = maps.Clone(payload)
	}
	if !hasID {
		payload["responseId"] = stealth.GenGeminiResponseID()
	}
	if !hasTime {
		payload["createTime"] = pythonUTCISO(timeNow())
	}
	return payload
}

// GeminiFromText 对应 gemini_from_text(content, finish_reason, total_token_count)：
// 创建 Gemini API 标准响应对象块（GenerateContentResponse 格式，map 形式）。
// content 为 nil 时不追加 text part；finishReason 为空串时不带 finishReason / usageMetadata。
func GeminiFromText(content *string, finishReason string, totalTokenCount int) map[string]any {
	parts := []any{}
	if content != nil {
		parts = append(parts, map[string]any{"text": *content})
	}
	candidate := map[string]any{
		"index":   0,
		"content": map[string]any{"parts": parts, "role": "model"},
	}
	geminiResponse := map[string]any{"candidates": []any{candidate}}
	if finishReason != "" {
		candidate["finishReason"] = finishReason
		geminiResponse["usageMetadata"] = map[string]any{"totalTokenCount": totalTokenCount}
	}
	return EnsureGeminiTimingFields(geminiResponse)
}

// pythonUTCISO 对应 datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")：
// 微秒为 0 时不含小数部分，否则为 6 位小数。
func pythonUTCISO(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02T15:04:05") + "Z"
	}
	return t.Format("2006-01-02T15:04:05.000000") + "Z"
}

// ---- SSE 封装 ----

// ChunkToSSE 对应 sse_data(chunk)："data: {json}\n\n"。
func ChunkToSSE(chunk map[string]any) string { return core.SSEData(chunk) }

// StreamDone 对应 sse_done()："data: [DONE]\n\n"；OpenAI 流在最后一个带 finish_reason 的块之后发送。
func StreamDone() string { return core.SSEDone() }

// ---- 通用小工具 ----

func intOrZero(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

func intOrZero2(v any) int {
	if v == nil {
		return 0
	}
	n, ok := core.AsInt(v)
	if !ok {
		return 0
	}
	return n
}

// pyTruthy 对应 Python 的真值判断（None / "" / 0 / 空容器为假）。
func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}
