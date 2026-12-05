package debugcapture

// 对应 app/observability/payload_inspector.py：
// 统一多协议响应载荷观测器（Gemini / OpenAI Chat / OpenAI Responses / Anthropic Messages）。
// 供请求上报与调试捕获共用：一次实现，消除两份镜像 observe() 导致的高复杂度与字段漂移。
// 说明：internal/observability 尚未提供等价实现，这里作为唯一实现导出，供其直接复用。

import "strings"

// TextOp 每项为 (text, is_thinking, replace)。
type TextOp struct {
	Text       string
	IsThinking bool
	Replace    bool
}

// OpenAIToolDelta 对应 openai_tool_deltas 的 (choice_idx, call_idx, call)。
type OpenAIToolDelta struct {
	ChoiceIdx float64
	CallIdx   float64
	Call      *Obj
}

// AnthropicToolStart 对应 anthropic_tool_starts 的 (idx, block)。
type AnthropicToolStart struct {
	Idx   float64
	Block *Obj
}

// AnthropicToolDelta 对应 anthropic_tool_deltas 的 (idx, partial_json)。
type AnthropicToolDelta struct {
	Idx         float64
	PartialJSON string
}

// PayloadObservation 是单帧/单条多协议响应的结构化观测结果。
type PayloadObservation struct {
	Model           string
	TerminalFailure bool
	FinishReason    string
	RawUsage        any // dict 或 nil
	Tokens          map[string]int64
	TextOps         []TextOp
	ToolIDs         []any
	// 供完整抓包使用的细粒度工具记录
	CompleteTools           []any
	OpenAIToolDeltas        []OpenAIToolDelta
	AnthropicToolStarts     []AnthropicToolStart
	AnthropicToolDeltas     []AnthropicToolDelta
	PreserveThinkingIfEmpty bool
}

// MergeTokens 对应 merge_tokens：逐键取较大值。
func (o *PayloadObservation) MergeTokens(newTokens map[string]int64) {
	if o.Tokens == nil {
		o.Tokens = map[string]int64{}
	}
	for k, v := range newTokens {
		prev := o.Tokens[k] // 缺失对应 None → 0
		if v > prev {
			o.Tokens[k] = v
		} else {
			o.Tokens[k] = prev
		}
	}
}

// HasText 对应 has_text。
func (o *PayloadObservation) HasText() bool {
	for _, op := range o.TextOps {
		if op.Text != "" && !op.IsThinking {
			return true
		}
	}
	return false
}

// HasMeaningfulContent 对应 has_meaningful_content。
func (o *PayloadObservation) HasMeaningfulContent() bool {
	for _, op := range o.TextOps {
		if op.Text != "" {
			return true
		}
	}
	return len(o.ToolIDs) > 0 || len(o.CompleteTools) > 0 || len(o.OpenAIToolDeltas) > 0 || len(o.AnthropicToolStarts) > 0
}

// ExtractUsageTokens 从标准 OpenAI/Anthropic 或原生 Gemini usageMetadata 提取非负整型 token 计数。
func ExtractUsageTokens(usage any, native bool) map[string]int64 {
	out := map[string]int64{}
	u := asObj(usage)
	if u == nil {
		return out
	}
	details := asObj(firstTruthy(u, "completion_tokens_details", "output_tokens_details"))
	raw := NewObj()
	if native {
		raw.Set("input_tokens", getOr(u, "promptTokenCount", get(u, "prompt_token_count")))
		raw.Set("output_tokens", getOr(u, "candidatesTokenCount", get(u, "candidates_token_count")))
		raw.Set("reasoning_tokens", getOr(u, "thoughtsTokenCount", get(u, "thoughts_token_count")))
		raw.Set("total_tokens", getOr(u, "totalTokenCount", get(u, "total_token_count")))
		if o, ok := asInt(get(raw, "output_tokens")); ok {
			if r, ok2 := asInt(get(raw, "reasoning_tokens")); ok2 {
				raw.Set("output_tokens", o+r)
			}
		}
	} else {
		raw.Set("input_tokens", getOr(u, "prompt_tokens", get(u, "input_tokens")))
		raw.Set("output_tokens", getOr(u, "completion_tokens", get(u, "output_tokens")))
		if details != nil {
			raw.Set("reasoning_tokens", get(details, "reasoning_tokens"))
		} else {
			raw.Set("reasoning_tokens", nil)
		}
		raw.Set("total_tokens", get(u, "total_tokens"))
	}
	for _, k := range raw.Keys() {
		v, _ := raw.Get(k)
		if n, ok := asInt(v); ok && n >= 0 {
			out[k] = n
		}
	}
	return out
}

func extractContentBlocks(obs *PayloadObservation, content any, replace bool) {
	if s, ok := content.(string); ok {
		obs.TextOps = append(obs.TextOps, TextOp{Text: s, Replace: replace})
		return
	}
	parts, ok := content.([]any)
	if !ok {
		return
	}
	var texts, thinkings []string
	for _, item := range parts {
		part := asObj(item)
		if part == nil {
			continue
		}
		switch get(part, "type") {
		case "text", "output_text":
			if t, ok := get(part, "text").(string); ok {
				texts = append(texts, t)
			}
		case "thinking":
			if th, ok := get(part, "thinking").(string); ok {
				thinkings = append(thinkings, th)
			}
		case "tool_use", "function_call":
			obs.ToolIDs = append(obs.ToolIDs, orElse(get(part, "id"), get(part, "name"), "tool"))
			obs.CompleteTools = append(obs.CompleteTools, part)
		}
	}
	obs.TextOps = append(obs.TextOps,
		TextOp{Text: strings.Join(texts, ""), Replace: replace},
		TextOp{Text: strings.Join(thinkings, ""), IsThinking: true, Replace: replace},
	)
}

func inspectGeminiCandidates(obs *PayloadObservation, candidates any) {
	for _, c := range asList(candidates) {
		candidate := asObj(c)
		if candidate == nil {
			continue
		}
		content := asObj(firstTruthy(candidate, "content")) // (candidate.get("content") or {})
		var parts []any
		if content != nil {
			parts = asList(firstTruthy(content, "parts"))
		}
		candIdx := getOr(candidate, "index", int64(0))
		for index, item := range parts {
			part := asObj(item)
			if part == nil {
				continue
			}
			if text, ok := get(part, "text").(string); ok && text != "" {
				obs.TextOps = append(obs.TextOps, TextOp{Text: text, IsThinking: truthy(get(part, "thought"))})
			}
			if fc := asObj(firstTruthy(part, "functionCall", "function_call")); fc != nil {
				obs.ToolIDs = append(obs.ToolIDs, []any{candIdx, int64(index), get(fc, "name")})
				obs.CompleteTools = append(obs.CompleteTools, fc)
			}
		}
		if finish := firstTruthy(candidate, "finishReason", "finish_reason"); truthy(finish) {
			obs.FinishReason = pyStr(finish)
		}
	}
}

func inspectOpenAIChoices(obs *PayloadObservation, choices any, stream bool) {
	for _, c := range asList(choices) {
		choice := asObj(c)
		if choice == nil {
			continue
		}
		choiceIdx := getOr(choice, "index", int64(0))
		msgVal, isDelta := choice.Get("delta")
		if !isDelta {
			msgVal = get(choice, "message")
		}
		replace := !(isDelta || stream)
		if msg := asObj(msgVal); msg != nil {
			extraGoogle := asObj(firstTruthy(firstTruthy(msg, "extra_content"), "google"))
			isExtraThought := extraGoogle != nil && get(extraGoogle, "thought") == true
			if isExtraThought {
				if content, ok := get(msg, "content").(string); ok {
					obs.TextOps = append(obs.TextOps, TextOp{Text: content, IsThinking: true, Replace: replace})
				} else {
					extractContentBlocks(obs, get(msg, "content"), replace)
				}
			} else {
				extractContentBlocks(obs, get(msg, "content"), replace)
			}
			if reasoning, ok := get(msg, "reasoning_content").(string); ok {
				obs.TextOps = append(obs.TextOps, TextOp{Text: reasoning, IsThinking: true, Replace: replace})
			}
			for pos, item := range asList(firstTruthy(msg, "tool_calls")) {
				call := asObj(item)
				if call == nil {
					continue
				}
				callIdx := getOr(call, "index", int64(pos))
				obs.ToolIDs = append(obs.ToolIDs, []any{choiceIdx, callIdx})
				if isDelta || stream {
					obs.OpenAIToolDeltas = append(obs.OpenAIToolDeltas,
						OpenAIToolDelta{ChoiceIdx: numKey(choiceIdx), CallIdx: numKey(callIdx), Call: call})
				} else {
					obs.CompleteTools = append(obs.CompleteTools, call)
				}
			}
		}
		if reason := get(choice, "finish_reason"); truthy(reason) {
			obs.FinishReason = pyStr(reason)
		}
	}
}

func inspectResponsesObject(obs *PayloadObservation, payload *Obj) {
	var contentParts []any
	var reasoning []string
	for _, item := range asList(firstTruthy(payload, "output")) {
		it := asObj(item)
		if it == nil {
			continue
		}
		switch get(it, "type") {
		case "message":
			contentParts = append(contentParts, asList(firstTruthy(it, "content"))...)
		case "reasoning":
			for _, p := range asList(firstTruthy(it, "summary")) {
				part := asObj(p)
				if part == nil {
					continue
				}
				if text := get(part, "text"); truthy(text) {
					reasoning = append(reasoning, pyStr(text))
				}
			}
		case "function_call":
			obs.ToolIDs = append(obs.ToolIDs, orElse(get(it, "call_id"), get(it, "id"), "tool"))
			obs.CompleteTools = append(obs.CompleteTools, it)
		}
	}

	obs.PreserveThinkingIfEmpty = true
	extractContentBlocks(obs, contentParts, true)
	if len(reasoning) > 0 {
		obs.TextOps = append(obs.TextOps, TextOp{Text: strings.Join(reasoning, ""), IsThinking: true, Replace: true})
	}
	finish := firstTruthy(firstTruthy(payload, "incomplete_details"), "reason")
	if !truthy(finish) {
		finish = get(payload, "status")
	}
	if truthy(finish) {
		obs.FinishReason = pyStr(finish)
	}
}

// InspectPayload 解析任意受支持协议（Gemini / OpenAI / Responses / Claude）的单帧或完整响应。
func InspectPayload(payload any, stream bool) *PayloadObservation {
	obs := &PayloadObservation{}
	inspectPayloadInto(obs, payload, stream)
	return obs
}

func inspectPayloadInto(obs *PayloadObservation, payload any, stream bool) {
	p := asObj(payload)
	if p == nil {
		return
	}
	if m, ok := p.Get("model"); ok {
		if s, isStr := m.(string); isStr {
			obs.Model = s
		}
	}
	if truthy(get(p, "error")) || get(p, "type") == "error" || get(p, "status") == "failed" {
		obs.TerminalFailure = true
	}
	if u, ok := p.Get("usage"); ok {
		if uu := asObj(u); uu != nil {
			obs.RawUsage = uu
			obs.MergeTokens(ExtractUsageTokens(uu, false))
		}
	}
	if nativeUsage := asObj(firstTruthy(p, "usageMetadata", "usage_metadata")); nativeUsage != nil {
		if !truthy(obs.RawUsage) {
			obs.RawUsage = nativeUsage
		}
		obs.MergeTokens(ExtractUsageTokens(nativeUsage, true))
	}
	if truthy(get(p, "candidates")) {
		inspectGeminiCandidates(obs, get(p, "candidates"))
	}
	if truthy(get(p, "choices")) {
		inspectOpenAIChoices(obs, get(p, "choices"), stream)
	}

	kind := any("")
	if k, ok := p.Get("type"); ok {
		kind = k
	}
	switch kind {
	case "response.output_text.delta":
		if d, ok := p.Get("delta"); ok {
			if s, isStr := d.(string); isStr {
				obs.TextOps = append(obs.TextOps, TextOp{Text: s})
			}
		}
	case "response.reasoning_summary_text.delta":
		if d, ok := p.Get("delta"); ok {
			if s, isStr := d.(string); isStr {
				obs.TextOps = append(obs.TextOps, TextOp{Text: s, IsThinking: true})
			}
		}
	case "response.completed", "response.incomplete", "response.failed":
		inspectPayloadInto(obs, get(p, "response"), false)
	case "content_block_start":
		if block := asObj(firstTruthy(p, "content_block")); block != nil && get(block, "type") == "tool_use" {
			idx := getOr(p, "index", int64(0))
			obs.ToolIDs = append(obs.ToolIDs, orElse(get(block, "id"), idx))
			obs.AnthropicToolStarts = append(obs.AnthropicToolStarts, AnthropicToolStart{Idx: numKey(idx), Block: block})
		}
	case "content_block_delta":
		if delta := asObj(firstTruthy(p, "delta")); delta != nil {
			if s, ok := get(delta, "text").(string); ok {
				obs.TextOps = append(obs.TextOps, TextOp{Text: s})
			}
			if s, ok := get(delta, "thinking").(string); ok {
				obs.TextOps = append(obs.TextOps, TextOp{Text: s, IsThinking: true})
			}
			if s, ok := get(delta, "partial_json").(string); ok {
				if idx, present := p.Get("index"); present && idx != nil {
					obs.AnthropicToolDeltas = append(obs.AnthropicToolDeltas, AnthropicToolDelta{Idx: numKey(idx), PartialJSON: s})
				}
			}
		}
	case "message_start":
		inspectPayloadInto(obs, get(p, "message"), false)
	case "message_delta":
		if stop := firstTruthy(firstTruthy(p, "delta"), "stop_reason"); truthy(stop) {
			obs.FinishReason = pyStr(stop)
		}
	case "message":
		extractContentBlocks(obs, get(p, "content"), true)
		if reason := get(p, "stop_reason"); truthy(reason) {
			obs.FinishReason = pyStr(reason)
		}
	}

	if get(p, "object") == "response" {
		inspectResponsesObject(obs, p)
	}
}
