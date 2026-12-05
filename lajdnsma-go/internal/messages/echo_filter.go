package messages

// echo_filter.go 移植自 Python 项目的 app/features/prefill/echo_filter.py：
//   - PrefillEchoStreamFilter（filter_text / filter_gemini_chunk / filter_complete_response / finalize_text /
//     finalize_gemini / build_tail_chunk / _candidate_filter_index / _append_ordinary_text）
//   - set_current_prefill_echo / get_current_prefill_echo（contextvar；见 prefill.go）
// app/utils/prefill_echo.py 只是对该模块的再导出，没有额外逻辑。
//
// 过滤器对首个候选（index 0）与其它候选分别维护状态；流式场景下先把与 prefill 前缀匹配的文本暂扣，
// 直到确认是回显（全部匹配后放行后续文本）或不是回显（把暂扣文本原样放回）。

import (
	"encoding/json"
	"math"

	"lajdnsma-go/internal/core"
)

// PrefillTail 对应 finalize_gemini() 返回的 (index, text) 元组。
type PrefillTail struct {
	Index int
	Text  string
}

type candidateFilterState struct {
	matched int
	decided bool
}

// EchoStreamFilter 对应 Python 的 PrefillEchoStreamFilter(prefill)。
type EchoStreamFilter struct {
	prefill     string
	primary     candidateFilterState
	primarySeen bool
	others      map[int]*candidateFilterState
	otherOrder  []int
	lastModel   string
}

// NewEchoStreamFilter 创建回显过滤器；prefill 为空字符串时所有过滤都是透传。
func NewEchoStreamFilter(echo string) *EchoStreamFilter {
	return &EchoStreamFilter{prefill: echo, others: map[int]*candidateFilterState{}}
}

// NewPrefillEchoFilter 与 NewEchoStreamFilter 等价（名称对齐 Python 类名）。
func NewPrefillEchoFilter(prefill string) *EchoStreamFilter {
	return NewEchoStreamFilter(prefill)
}

// Prefill 返回构造时传入的 prefill 文本。
func (f *EchoStreamFilter) Prefill() string { return f.prefill }

func (f *EchoStreamFilter) stateFor(index int) *candidateFilterState {
	if index == 0 {
		f.primarySeen = true
		return &f.primary
	}
	state := f.others[index]
	if state == nil {
		state = &candidateFilterState{}
		f.others[index] = state
		f.otherOrder = append(f.otherOrder, index)
	}
	return state
}

// FilterText 对应 filter_text(text, final=False, index=0)：按码点比较并返回过滤后的文本。
// final=True 表示这是该候选的最后一段输入，暂扣的前缀要么被确认是回显而丢弃，要么原样放回。
func (f *EchoStreamFilter) FilterText(text string, final bool, index int) string {
	if f.prefill == "" {
		return text
	}
	state := f.stateFor(index)
	if state.decided {
		return text
	}
	previouslyMatched := state.matched
	remaining := f.prefill[runeStart(f.prefill, previouslyMatched):]
	matchedNow, matchedBytes := commonPrefixLength(text, remaining)
	if matchedNow == countRunes(remaining) {
		// prefill 已全部匹配：丢弃这段回显，放行其余文本
		state.matched += matchedNow
		state.decided = true
		return text[matchedBytes:]
	}
	if matchedBytes < len(text) {
		// 出现不匹配字符：之前暂扣的不是回显，原样放回
		out := text
		if previouslyMatched > 0 {
			out = f.prefill[:runeStart(f.prefill, previouslyMatched)] + text
		}
		state.matched = 0
		state.decided = true
		return out
	}
	// 整段 text 都是 prefill 的前缀：继续暂扣
	state.matched += matchedNow
	if !final {
		return ""
	}
	out := f.prefill[:runeStart(f.prefill, state.matched)]
	state.matched = 0
	state.decided = true
	return out
}

// FinalizeText 对应 finalize_text(index=0)。
func (f *EchoStreamFilter) FinalizeText(index int) string {
	return f.FilterText("", true, index)
}

// filterCandidateParts 对应 _filter_candidate_parts：原地改写候选里非 thought 的 text part。
func (f *EchoStreamFilter) filterCandidateParts(candidate map[string]any, index int) {
	content, ok := asMap(candidate["content"])
	if !ok {
		return
	}
	parts, ok := content["parts"].([]any)
	if !ok {
		return
	}
	for _, raw := range parts {
		part, isMap := asMap(raw)
		if !isMap || truthy(part["thought"]) {
			continue
		}
		if text, isString := part["text"].(string); isString && text != "" {
			part["text"] = f.FilterText(text, false, index)
		}
	}
}

// FilterGeminiChunk 对应 filter_gemini_chunk：原地过滤一个流式分片。
// 候选带有 finishReason（且不是 FINISH_REASON_UNSPECIFIED）时视为该候选已结束，放回暂扣的非回显文本。
func (f *EchoStreamFilter) FilterGeminiChunk(chunk map[string]any) {
	if f.prefill == "" || chunk == nil {
		return
	}
	candidates, ok := chunk["candidates"].([]any)
	if !ok {
		return
	}
	for position, raw := range candidates {
		candidate, isMap := asMap(raw)
		if !isMap {
			continue
		}
		index := candidateFilterIndex(candidate, position)
		f.filterCandidateParts(candidate, index)
		finish := candidate["finishReason"]
		if truthy(finish) && finish != "FINISH_REASON_UNSPECIFIED" {
			if tail := f.FilterText("", true, index); tail != "" {
				appendOrdinaryText(candidate, tail)
			}
		}
	}
}

// FilterCompleteResponse 对应 filter_complete_response：处理完整的非流式响应，
// 每个候选过滤完后无条件执行收尾（暂扣的非回显文本追加为新的 text part）。
func (f *EchoStreamFilter) FilterCompleteResponse(data map[string]any) {
	if f.prefill == "" || data == nil {
		return
	}
	candidates, ok := data["candidates"].([]any)
	if !ok {
		return
	}
	for position, raw := range candidates {
		candidate, isMap := asMap(raw)
		if !isMap {
			continue
		}
		index := candidateFilterIndex(candidate, position)
		f.filterCandidateParts(candidate, index)
		if tail := f.FilterText("", true, index); tail != "" {
			appendOrdinaryText(candidate, tail)
		}
	}
}

// FinalizeGemini 对应 finalize_gemini()：流结束后调用，返回仍被暂扣的 (index, text) 列表，
// 由 BuildTailChunk 合成一个补发分片。
func (f *EchoStreamFilter) FinalizeGemini() []PrefillTail {
	tails := []PrefillTail{}
	if f.prefill == "" {
		return tails
	}
	if f.primarySeen {
		if text := f.FilterText("", true, 0); text != "" {
			tails = append(tails, PrefillTail{Index: 0, Text: text})
		}
	}
	for _, index := range f.otherOrder {
		if text := f.FilterText("", true, index); text != "" {
			tails = append(tails, PrefillTail{Index: index, Text: text})
		}
	}
	return tails
}

// candidateFilterIndex 对应 _candidate_filter_index。
func candidateFilterIndex(candidate map[string]any, fallback int) int {
	switch index := candidate["index"].(type) {
	case bool, nil:
		return fallback
	case float64:
		if index == math.Trunc(index) && index >= 0 && index <= 1<<30 {
			return int(index)
		}
	case int:
		if index >= 0 && index <= 1<<30 {
			return index
		}
	case json.Number:
		if value, err := index.Float64(); err == nil && value == math.Trunc(value) && value >= 0 && value <= 1<<30 {
			return int(value)
		}
	}
	return fallback
}

// appendOrdinaryText 对应 _append_ordinary_text。
func appendOrdinaryText(candidate map[string]any, text string) {
	if text == "" {
		return
	}
	content, ok := asMap(candidate["content"])
	if !ok {
		content = map[string]any{"role": "model"}
		candidate["content"] = content
	}
	parts, ok := content["parts"].([]any)
	if !ok {
		parts = []any{}
	}
	content["parts"] = append(parts, map[string]any{"text": text})
}

// BuildTailChunk 对应 build_tail_chunk(tails)：tails 为空时返回 nil（Python 的 None）。
func BuildTailChunk(tails []PrefillTail) map[string]any {
	if len(tails) == 0 {
		return nil
	}
	candidates := make([]any, 0, len(tails))
	for _, tail := range tails {
		candidates = append(candidates, map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": tail.Text}}},
			"index":   tail.Index,
		})
	}
	return map[string]any{"candidates": candidates}
}

// Filter 处理一个流式分片：原地过滤 chunk.Data 并刷新其缓存的文本/结束原因（core.GeminiResponse 的
// 缓存字段在 WrapGemini 时计算，因此过滤后需要重新包装）。等价于 Python 的
// echo_filter.filter_gemini_chunk(chunk) 之后再用同一个 chunk 构造 GeminiResponse。
func (f *EchoStreamFilter) Filter(chunk *core.GeminiResponse) *core.GeminiResponse {
	if chunk == nil {
		return nil
	}
	model := chunk.Model()
	f.lastModel = model
	f.FilterGeminiChunk(chunk.Data)
	rewrapped := core.WrapGemini(chunk.Data)
	rewrapped.SetModel(model)
	*chunk = *rewrapped
	return chunk
}

// Tail 对应流结束时的 build_tail_chunk(echo_filter.finalize_gemini())：
// 没有被暂扣的文本时返回 nil（Python 的 None，调用方不应下发该分片）。
func (f *EchoStreamFilter) Tail() *core.GeminiResponse {
	data := BuildTailChunk(f.FinalizeGemini())
	if data == nil {
		return nil
	}
	tail := core.WrapGemini(data)
	if f.lastModel != "" {
		tail.SetModel(f.lastModel)
	}
	return tail
}

// StripEchoFromResponse 对应非流式路径：
//
//	if settings.PREFILL_FIX_STRIP_ECHO:
//		PrefillEchoStreamFilter(get_current_prefill_echo()).filter_complete_response(resp.data)
//
// 回显为空或关闭了 PREFILL_FIX_STRIP_ECHO 时原样返回；否则原地过滤并刷新缓存后返回同一个对象。
func StripEchoFromResponse(resp *core.GeminiResponse, echo string) *core.GeminiResponse {
	if resp == nil || echo == "" || !PrefillStripEchoEnabled() {
		return resp
	}
	model := resp.Model()
	NewEchoStreamFilter(echo).FilterCompleteResponse(resp.Data)
	rewrapped := core.WrapGemini(resp.Data)
	rewrapped.SetModel(model)
	*resp = *rewrapped
	return resp
}
