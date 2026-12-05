package debugcapture

// 对应 app/observability/debug_capture/serializer.py：
// 调试抓包序列化、文件名校验与无截断流式/非流式载荷组装。

import (
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

var safeRequestIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var unsafeFilenameCharsRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// IsValidRequestID 对应 is_valid_request_id：仅允许 1~64 位字母、数字、下划线与连字符。
func IsValidRequestID(requestID string) bool {
	return safeRequestIDRe.MatchString(requestID)
}

// SanitizeFilenameSegment 对应 sanitize_filename_segment：把任意值清洗为安全的文件名片段。
// fallback 为空时使用 Python 的默认值 "unknown"。
func SanitizeFilenameSegment(value, fallback string) string {
	if fallback == "" {
		fallback = "unknown"
	}
	cleaned := unsafeFilenameCharsRe.ReplaceAllString(strings.TrimSpace(pyStr(value)), "_")
	cleaned = strings.Trim(cleaned, "._-")
	if len(cleaned) > 48 {
		cleaned = cleaned[:48]
	}
	if cleaned == "" {
		return fallback
	}
	return cleaned
}

// UTCNow 对应 app/utils/request_registry.py 的 utc_now()：
// datetime.now(timezone.utc).isoformat(timespec="milliseconds")，例如 2026-12-04T16:11:43.123+00:00。
func UTCNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000-07:00")
}

// ProtocolLabelFromPath 对应 app/observability/request_params/schema.py 的 protocol_label_from_path。
// sourceProtocol 为空时完全按路径推断（与调试抓包摘要的 Python 行为一致）。
func ProtocolLabelFromPath(path, sourceProtocol string) string {
	if sourceProtocol != "" {
		switch strings.ToLower(strings.TrimSpace(sourceProtocol)) {
		case "responses":
			return "Responses"
		case "claude":
			return "Claude"
		case "gemini":
			return "Gemini"
		case "embedding":
			return "Embedding"
		case "chat":
			return "Chat"
		}
	}
	switch {
	case strings.Contains(path, "/responses"):
		return "Responses"
	case strings.Contains(path, "/messages"):
		return "Claude"
	case strings.Contains(path, "/models/"):
		return "Gemini"
	case strings.Contains(path, "embedding") || strings.Contains(path, "/vector/"):
		return "Embedding"
	}
	return "Chat"
}

// PayloadAssembler 对应 _PayloadAssembler：无截断提取并拼接流式/非流式响应中的完整正文、思考与工具调用。
type PayloadAssembler struct {
	textParts            []string
	reasoningParts       []string
	toolCalls            []any
	openaiStreamTools    map[toolKey]*Obj
	anthropicStreamTools map[float64]*Obj
	finishReason         string
	usage                any // dict 或 nil
}

// toolKey 对应 (choice_idx, call_idx) 元组键。
type toolKey struct {
	choice float64
	call   float64
}

// NewPayloadAssembler 创建空的组装器。
func NewPayloadAssembler() *PayloadAssembler {
	return &PayloadAssembler{
		openaiStreamTools:    map[toolKey]*Obj{},
		anthropicStreamTools: map[float64]*Obj{},
	}
}

func (a *PayloadAssembler) replaceText(value string) {
	if value != "" {
		a.textParts = []string{value}
	} else {
		a.textParts = nil
	}
}

func (a *PayloadAssembler) replaceReasoning(value string) {
	if value != "" {
		a.reasoningParts = []string{value}
	} else {
		a.reasoningParts = nil
	}
}

// Observe 对应 observe(payload, stream=False)。
func (a *PayloadAssembler) Observe(payload any, stream bool) {
	obs := InspectPayload(payload, stream)
	if obs.RawUsage != nil {
		a.usage = obs.RawUsage
	}
	for _, op := range obs.TextOps {
		if op.IsThinking {
			if op.Replace {
				if op.Text != "" {
					a.replaceReasoning(op.Text)
				}
			} else if op.Text != "" {
				a.reasoningParts = append(a.reasoningParts, op.Text)
			}
		} else {
			if op.Replace {
				if op.Text != "" || !obs.PreserveThinkingIfEmpty {
					a.replaceText(op.Text)
				}
			} else if op.Text != "" {
				a.textParts = append(a.textParts, op.Text)
			}
		}
	}
	if len(obs.CompleteTools) > 0 {
		if obs.PreserveThinkingIfEmpty {
			a.toolCalls = append([]any(nil), obs.CompleteTools...)
		} else {
			a.toolCalls = append(a.toolCalls, obs.CompleteTools...)
		}
	}
	for _, d := range obs.OpenAIToolDeltas {
		key := toolKey{choice: d.ChoiceIdx, call: d.CallIdx}
		slot, ok := a.openaiStreamTools[key]
		if !ok {
			fn := NewObj()
			fn.Set("name", "")
			fn.Set("arguments", "")
			slot = NewObj()
			slot.Set("id", "")
			slot.Set("type", getOr(d.Call, "type", "function"))
			slot.Set("function", fn)
			a.openaiStreamTools[key] = slot
		}
		if id := get(d.Call, "id"); truthy(id) {
			slot.Set("id", id)
		}
		if t := get(d.Call, "type"); truthy(t) {
			slot.Set("type", t)
		}
		if fn := asObj(firstTruthy(d.Call, "function")); fn != nil {
			if name := get(fn, "name"); truthy(name) {
				fnObj, _ := slot.Get("function")
				slotFn := fnObj.(*Obj)
				slotFn.Set("name", pyStr(get(slotFn, "name"))+pyStr(name))
			}
			if args := get(fn, "arguments"); truthy(args) {
				fnObj, _ := slot.Get("function")
				slotFn := fnObj.(*Obj)
				slotFn.Set("arguments", pyStr(get(slotFn, "arguments"))+pyStr(args))
			}
		}
	}
	for _, start := range obs.AnthropicToolStarts {
		item := NewObj()
		item.Set("type", "tool_use")
		item.Set("id", getOr(start.Block, "id", ""))
		item.Set("name", getOr(start.Block, "name", ""))
		item.Set("input_raw", "")
		item.Set("input", get(start.Block, "input"))
		a.anthropicStreamTools[start.Idx] = item
	}
	for _, delta := range obs.AnthropicToolDeltas {
		if item, ok := a.anthropicStreamTools[delta.Idx]; ok {
			item.Set("input_raw", pyStr(get(item, "input_raw"))+delta.PartialJSON)
		}
	}
	if obs.FinishReason != "" {
		a.finishReason = obs.FinishReason
	}
}

// Build 对应 build()：组装 {text, reasoning, tool_calls, finish_reason, usage}。
func (a *PayloadAssembler) Build() *Obj {
	tools := append([]any(nil), a.toolCalls...)
	if len(a.openaiStreamTools) > 0 {
		keys := make([]toolKey, 0, len(a.openaiStreamTools))
		for k := range a.openaiStreamTools {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].choice != keys[j].choice {
				return keys[i].choice < keys[j].choice
			}
			return keys[i].call < keys[j].call
		})
		for _, k := range keys {
			tools = append(tools, a.openaiStreamTools[k])
		}
	}
	if len(a.anthropicStreamTools) > 0 {
		idxs := make([]float64, 0, len(a.anthropicStreamTools))
		for idx := range a.anthropicStreamTools {
			idxs = append(idxs, idx)
		}
		sort.Float64s(idxs)
		for _, idx := range idxs {
			item := a.anthropicStreamTools[idx].Clone()
			raw, _ := item.Get("input_raw")
			item.Delete("input_raw")
			if rawStr, ok := raw.(string); ok && rawStr != "" {
				if parsed, err := parseJSON([]byte(rawStr)); err == nil {
					item.Set("input", parsed)
				} else {
					item.Set("input", rawStr)
				}
			}
			tools = append(tools, item)
		}
	}
	out := NewObj()
	out.Set("text", strings.Join(a.textParts, ""))
	out.Set("reasoning", strings.Join(a.reasoningParts, ""))
	out.Set("tool_calls", tools)
	out.Set("finish_reason", a.finishReason)
	out.Set("usage", a.usage)
	return out
}

func isPyLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

// pySplitlines 对应 str.splitlines()：按 Python 认定的行边界切分，末尾换行不产生空行。
func pySplitlines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		if isPyLineBreak(r) {
			next := i + size
			if r == '\r' && next < len(s) && s[next] == '\n' {
				next++
			}
			lines = append(lines, s[start:i])
			start = next
			i = next
			continue
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// AssembleSSEText 对应 _assemble_sse_text：把 SSE 文本按事件块重组为完整载荷。
func AssembleSSEText(rawText string) *Obj {
	assembler := NewPayloadAssembler()
	normalized := strings.ReplaceAll(strings.ReplaceAll(rawText, "\r\n", "\n"), "\r", "\n")
	for _, block := range strings.Split(normalized, "\n\n") {
		var dataLines []string
		for _, line := range pySplitlines(block) {
			if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimLeft(line[5:], " "))
			}
		}
		data := strings.Join(dataLines, "\n")
		if data == "" || data == "[DONE]" {
			continue
		}
		payload, err := parseJSON([]byte(data))
		if err != nil {
			continue
		}
		assembler.Observe(payload, true)
	}
	return assembler.Build()
}

// AssemblePayload 对应 _assemble_payload：优先用流式分片，否则用完整响应组装。
func AssemblePayload(rawResponse any, rawChunks []any) *Obj {
	assembler := NewPayloadAssembler()
	if len(rawChunks) > 0 {
		for _, chunk := range rawChunks {
			assembler.Observe(chunk, true)
		}
	} else if rawResponse != nil {
		assembler.Observe(rawResponse, false)
	}
	return assembler.Build()
}
