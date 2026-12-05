package observability

// 对应 app/observability/payload_inspector.py：统一多协议响应载荷观测器
// （Gemini / OpenAI Chat / OpenAI Responses / Anthropic Messages）。

import (
	"strings"

	"lajdnsma-go/internal/core"
)

// TextOp 对应 text_ops 的元素 (text, is_thinking, replace)。
type TextOp struct {
	Text       string `json:"text"`
	IsThinking bool   `json:"is_thinking"`
	Replace    bool   `json:"replace"`
}

// ToolID 是 tool_ids 元素的 Go 表示：Gemini/OpenAI 为三元组（候选/choice 序号, parts/tool_calls 序号, 名称），
// 其余协议为字符串或整数 id（IsPair=false）。结构体可比较，对应 Python 中用 set 去重。
type ToolID struct {
	IsPair bool
	First  int
	Second int
	Text   string
}

// OpenAIToolDelta 对应 openai_tool_deltas 元素 (choice_idx, call_idx, call)。
type OpenAIToolDelta struct {
	ChoiceIndex int
	CallIndex   int
	Call        map[string]any
}

// AnthropicToolStart 对应 anthropic_tool_starts 元素 (idx, block)。
type AnthropicToolStart struct {
	Index int
	Block map[string]any
}

// AnthropicToolDelta 对应 anthropic_tool_deltas 元素 (idx, partial_json)。
type AnthropicToolDelta struct {
	Index       int
	PartialJSON string
}

// PayloadObservation 对应 dataclass PayloadObservation：单帧/单条多协议响应的结构化观测结果。
type PayloadObservation struct {
	Model                   string
	TerminalFailure         bool
	FinishReason            string
	RawUsage                map[string]any
	Tokens                  map[string]int
	TextOps                 []TextOp
	ToolIDs                 []ToolID
	CompleteTools           []map[string]any
	OpenAIToolDeltas        []OpenAIToolDelta
	AnthropicToolStarts     []AnthropicToolStart
	AnthropicToolDeltas     []AnthropicToolDelta
	PreserveThinkingIfEmpty bool
}

// MergeTokens 对应 merge_tokens：每个键取较大值。
func (o *PayloadObservation) MergeTokens(newTokens map[string]int) {
	if o.Tokens == nil {
		o.Tokens = map[string]int{}
	}
	for k, v := range newTokens {
		if prev := o.Tokens[k]; v > prev {
			o.Tokens[k] = v
		}
	}
}

// HasText 对应 has_text：存在非思考且非空的文本。
func (o *PayloadObservation) HasText() bool {
	for _, op := range o.TextOps {
		if op.Text != "" && !op.IsThinking {
			return true
		}
	}
	return false
}

// HasMeaningfulContent 对应 has_meaningful_content：任意文本（含思考）或任意工具记录。
func (o *PayloadObservation) HasMeaningfulContent() bool {
	for _, op := range o.TextOps {
		if op.Text != "" {
			return true
		}
	}
	return len(o.ToolIDs) > 0 || len(o.CompleteTools) > 0 || len(o.OpenAIToolDeltas) > 0 || len(o.AnthropicToolStarts) > 0
}

// ExtractUsageTokens 对应 extract_usage_tokens：从标准 OpenAI/Anthropic 或原生 Gemini usageMetadata
// 提取非负整型 token 计数（只返回出现且有效的键）。
func ExtractUsageTokens(usage map[string]any, native bool) map[string]int {
	out := map[string]int{}
	if usage == nil {
		return out
	}
	details := core.GetMap(usage, "completion_tokens_details")
	if !truthy(details) {
		details = core.GetMap(usage, "output_tokens_details")
	}
	if details == nil {
		details = map[string]any{}
	}
	get := func(keys ...string) any {
		v, ok := usage[keys[0]]
		if !ok && len(keys) > 1 {
			v = usage[keys[1]]
		}
		return v
	}
	var raw map[string]any
	if native {
		raw = map[string]any{
			"input_tokens":     get("promptTokenCount", "prompt_token_count"),
			"output_tokens":    get("candidatesTokenCount", "candidates_token_count"),
			"reasoning_tokens": get("thoughtsTokenCount", "thoughts_token_count"),
			"total_tokens":     get("totalTokenCount", "total_token_count"),
		}
		outTok, outOK := intOrNone(raw["output_tokens"])
		reasonTok, reasonOK := intOrNone(raw["reasoning_tokens"])
		if outOK && reasonOK {
			raw["output_tokens"] = outTok + reasonTok
		}
	} else {
		raw = map[string]any{
			"input_tokens":     get("prompt_tokens", "input_tokens"),
			"output_tokens":    get("completion_tokens", "output_tokens"),
			"reasoning_tokens": details["reasoning_tokens"],
			"total_tokens":     usage["total_tokens"],
		}
	}
	for k, v := range raw {
		if iv, ok := intOrNone(v); ok && iv >= 0 {
			out[k] = iv
		}
	}
	return out
}

// toolIDFromScalar 把 Python 的字符串/整数 id 转为 ToolID。
func toolIDFromScalar(v any) ToolID {
	if s, ok := v.(string); ok {
		return ToolID{Text: s}
	}
	if iv, ok := intOrNone(v); ok {
		return ToolID{First: iv}
	}
	return ToolID{Text: pyStr(v)}
}

// mapAt 返回 m[key]（键存在时的原值，包括 nil）。
func mapAt(m map[string]any, key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m[key]
	return v, ok
}

func extractContentBlocks(obs *PayloadObservation, content any, replace bool) {
	if s, ok := content.(string); ok {
		obs.TextOps = append(obs.TextOps, TextOp{Text: s, Replace: replace})
		return
	}
	parts, isList := content.([]any)
	if !isList {
		return
	}
	var texts, thinkings []string
	for _, raw := range parts {
		part := core.AsMap(raw)
		if part == nil {
			continue
		}
		switch part["type"] {
		case "text", "output_text":
			if t, ok := part["text"].(string); ok {
				texts = append(texts, t)
			}
		case "thinking":
			if th, ok := part["thinking"].(string); ok {
				thinkings = append(thinkings, th)
			}
		case "tool_use", "function_call":
			// part.get("id") or part.get("name") or "tool"
			id := part["id"]
			if !truthy(id) {
				id = part["name"]
			}
			if !truthy(id) {
				id = "tool"
			}
			obs.ToolIDs = append(obs.ToolIDs, toolIDFromScalar(id))
			obs.CompleteTools = append(obs.CompleteTools, part)
		}
	}
	obs.TextOps = append(obs.TextOps, TextOp{Text: strings.Join(texts, ""), Replace: replace})
	obs.TextOps = append(obs.TextOps, TextOp{Text: strings.Join(thinkings, ""), IsThinking: true, Replace: replace})
}

func inspectGeminiCandidates(obs *PayloadObservation, candidates any) {
	for _, raw := range core.AsSlice(candidates) {
		candidate := core.AsMap(raw)
		if candidate == nil {
			continue
		}
		var parts []any
		if truthy(candidate["content"]) {
			parts = core.GetSlice(core.AsMap(candidate["content"]), "parts")
		}
		candIdx := 0
		if iv, ok := intOrNone(candidate["index"]); ok {
			candIdx = iv
		}
		for index, rawPart := range parts {
			part := core.AsMap(rawPart)
			if part == nil {
				continue
			}
			if text, ok := part["text"].(string); ok && text != "" {
				obs.TextOps = append(obs.TextOps, TextOp{Text: text, IsThinking: truthy(part["thought"])})
			}
			fc := part["functionCall"]
			if !truthy(fc) {
				fc = part["function_call"]
			}
			if fcm := core.AsMap(fc); fcm != nil {
				obs.ToolIDs = append(obs.ToolIDs, ToolID{IsPair: true, First: candIdx, Second: index, Text: core.AsString(fcm["name"])})
				obs.CompleteTools = append(obs.CompleteTools, fcm)
			}
		}
		finish := candidate["finishReason"]
		if !truthy(finish) {
			finish = candidate["finish_reason"]
		}
		if truthy(finish) {
			obs.FinishReason = pyStr(finish)
		}
	}
}

func inspectOpenAIChoices(obs *PayloadObservation, choices any, stream bool) {
	for _, raw := range core.AsSlice(choices) {
		choice := core.AsMap(raw)
		if choice == nil {
			continue
		}
		choiceIdx := 0
		if iv, ok := intOrNone(choice["index"]); ok {
			choiceIdx = iv
		}
		_, isDelta := mapAt(choice, "delta")
		msg := choice["message"]
		if isDelta {
			msg = choice["delta"]
		}
		replace := !(isDelta || stream)
		if m := core.AsMap(msg); m != nil {
			var extraGoogle map[string]any
			if truthy(m["extra_content"]) {
				extraGoogle = core.GetMap(core.AsMap(m["extra_content"]), "google")
			}
			isExtraThought := extraGoogle != nil && extraGoogle["thought"] == true
			content, contentIsStr := m["content"].(string)
			if isExtraThought && contentIsStr {
				obs.TextOps = append(obs.TextOps, TextOp{Text: content, IsThinking: true, Replace: replace})
			} else {
				extractContentBlocks(obs, m["content"], replace)
			}
			if reasoning, ok := m["reasoning_content"].(string); ok {
				obs.TextOps = append(obs.TextOps, TextOp{Text: reasoning, IsThinking: true, Replace: replace})
			}
			toolCalls := core.GetSlice(m, "tool_calls")
			for pos, rawCall := range toolCalls {
				call := core.AsMap(rawCall)
				if call == nil {
					continue
				}
				callIdx := pos
				if iv, ok := intOrNone(call["index"]); ok {
					callIdx = iv
				}
				obs.ToolIDs = append(obs.ToolIDs, ToolID{IsPair: true, First: choiceIdx, Second: callIdx})
				if isDelta || stream {
					obs.OpenAIToolDeltas = append(obs.OpenAIToolDeltas, OpenAIToolDelta{ChoiceIndex: choiceIdx, CallIndex: callIdx, Call: call})
				} else {
					obs.CompleteTools = append(obs.CompleteTools, call)
				}
			}
		}
		if truthy(choice["finish_reason"]) {
			obs.FinishReason = pyStr(choice["finish_reason"])
		}
	}
}

func inspectResponsesObject(obs *PayloadObservation, payload map[string]any) {
	var contentParts []any
	var reasoning []string
	for _, raw := range core.AsSlice(payload["output"]) {
		item := core.AsMap(raw)
		if item == nil {
			continue
		}
		switch item["type"] {
		case "message":
			if truthy(item["content"]) {
				contentParts = append(contentParts, core.AsSlice(item["content"])...)
			}
		case "reasoning":
			for _, rawPart := range core.AsSlice(item["summary"]) {
				part := core.AsMap(rawPart)
				if part == nil || !truthy(part["text"]) {
					continue
				}
				reasoning = append(reasoning, pyStr(part["text"]))
			}
		case "function_call":
			id := item["call_id"]
			if !truthy(id) {
				id = item["id"]
			}
			if !truthy(id) {
				id = "tool"
			}
			obs.ToolIDs = append(obs.ToolIDs, toolIDFromScalar(id))
			obs.CompleteTools = append(obs.CompleteTools, item)
		}
	}
	obs.PreserveThinkingIfEmpty = true
	extractContentBlocks(obs, contentParts, true)
	if len(reasoning) > 0 {
		obs.TextOps = append(obs.TextOps, TextOp{Text: strings.Join(reasoning, ""), IsThinking: true, Replace: true})
	}
	finish := any(nil)
	if truthy(payload["incomplete_details"]) {
		finish = core.GetMap(core.AsMap(payload["incomplete_details"]), "reason")["reason"]
	}
	if !truthy(finish) {
		finish = payload["status"]
	}
	if truthy(finish) {
		obs.FinishReason = pyStr(finish)
	}
}

// InspectPayload 对应 inspect_payload(payload, stream=False)：解析任意受支持协议
// （Gemini / OpenAI Chat / Responses / Claude）的单帧或完整响应。payload 可为 map[string]any 或 *core.GeminiResponse。
func InspectPayload(payload any, stream bool) *PayloadObservation {
	return InspectPayloadInto(payload, stream, nil)
}

// InspectPayloadInto 对应 inspect_payload(..., _into=obs)：把观测结果合并进已有 obs。
func InspectPayloadInto(payload any, stream bool, obs *PayloadObservation) *PayloadObservation {
	if obs == nil {
		obs = &PayloadObservation{}
	}
	m := payloadMap(payload)
	if m == nil {
		return obs
	}
	if model, ok := m["model"].(string); ok {
		obs.Model = model
	}
	if truthy(m["error"]) || m["type"] == "error" || m["status"] == "failed" {
		obs.TerminalFailure = true
	}
	if usage := core.GetMap(m, "usage"); usage != nil {
		obs.RawUsage = usage
		obs.MergeTokens(ExtractUsageTokens(usage, false))
	}
	nativeUsage := m["usageMetadata"]
	if !truthy(nativeUsage) {
		nativeUsage = m["usage_metadata"]
	}
	if nu := core.AsMap(nativeUsage); nu != nil {
		if !truthy(obs.RawUsage) {
			obs.RawUsage = nu
		}
		obs.MergeTokens(ExtractUsageTokens(nu, true))
	}
	if truthy(m["candidates"]) {
		inspectGeminiCandidates(obs, m["candidates"])
	}
	if truthy(m["choices"]) {
		inspectOpenAIChoices(obs, m["choices"], stream)
	}
	switch m["type"] {
	case "response.output_text.delta":
		if delta, ok := m["delta"].(string); ok {
			obs.TextOps = append(obs.TextOps, TextOp{Text: delta})
		}
	case "response.reasoning_summary_text.delta":
		if delta, ok := m["delta"].(string); ok {
			obs.TextOps = append(obs.TextOps, TextOp{Text: delta, IsThinking: true})
		}
	case "response.completed", "response.incomplete", "response.failed":
		InspectPayloadInto(m["response"], false, obs)
	case "content_block_start":
		block := any(nil)
		if truthy(m["content_block"]) {
			block = m["content_block"]
		}
		if bm := core.AsMap(block); bm != nil && bm["type"] == "tool_use" {
			idx, has := mapAt(m, "index")
			if !has {
				idx = 0
			}
			id := bm["id"]
			if !truthy(id) {
				id = idx
			}
			obs.ToolIDs = append(obs.ToolIDs, toolIDFromScalar(id))
			obs.AnthropicToolStarts = append(obs.AnthropicToolStarts, AnthropicToolStart{Index: pyIndex(idx), Block: bm})
		}
	case "content_block_delta":
		delta := any(nil)
		if truthy(m["delta"]) {
			delta = m["delta"]
		}
		if dm := core.AsMap(delta); dm != nil {
			if t, ok := dm["text"].(string); ok {
				obs.TextOps = append(obs.TextOps, TextOp{Text: t})
			}
			if t, ok := dm["thinking"].(string); ok {
				obs.TextOps = append(obs.TextOps, TextOp{Text: t, IsThinking: true})
			}
			if pj, ok := dm["partial_json"].(string); ok {
				if idx, has := mapAt(m, "index"); has && idx != nil {
					obs.AnthropicToolDeltas = append(obs.AnthropicToolDeltas, AnthropicToolDelta{Index: pyIndex(idx), PartialJSON: pj})
				}
			}
		}
	case "message-start":
		InspectPayloadInto(m["message"], false, obs)
	case "message_delta":
		var stop any
		if truthy(m["delta"]) {
			stop = core.GetMap(core.AsMap(m["delta"]), "stop_reason")["stop_reason"]
		}
		if truthy(stop) {
			obs.FinishReason = pyStr(stop)
		}
	case "message":
		extractContentBlocks(obs, m["content"], true)
		if truthy(m["stop_reason"]) {
			obs.FinishReason = pyStr(m["stop_reason"])
		}
	}
	if m["object"] == "response" {
		inspectResponsesObject(obs, m)
	}
	return obs
}

// payloadMap 对应 upstream_reporting._payload：dict 原样；对象取 .data；否则 nil。
func payloadMap(value any) map[string]any {
	switch t := value.(type) {
	case map[string]any:
		return t
	case *core.GeminiResponse:
		if t != nil {
			return t.Data
		}
	case interface{ ResponseData() map[string]any }:
		return t.ResponseData()
	}
	return nil
}

// pyIndex 把 index 字段转为整数（非整数时为 0）。
func pyIndex(v any) int {
	iv, _ := intOrNone(v)
	return iv
}
