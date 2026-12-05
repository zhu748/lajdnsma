// 对应 app/utils/protocol_common.py：protocol 系列共享底座——时间戳、usage 归一化、
// SSE 解析，以及上游 Chat Completions 流的统一生命周期（_iter_chat_stream_events）。
package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"lajdnsma-go/internal/core"
)

// NowISORFC3339 对应 _now_iso_rfc3339：RFC 3339 UTC 时间戳，例如 `2024-01-01T00:00:00.000Z`
// （Anthropic ping 事件的 timestamp 字段使用）。
func NowISORFC3339() string {
	return timeNow().UTC().Format("2006-01-02T15:04:05.000") + "Z"
}

// ExtractOpenAIUsage 对应 _extract_openai_usage：把 chat usage 归一化为
// {input_tokens, output_tokens, total_tokens[, output_tokens_details]}。
func ExtractOpenAIUsage(usage map[string]any) map[string]any {
	promptRaw, hasPrompt := usage["prompt_tokens"]
	if !hasPrompt {
		promptRaw = usage["input_tokens"]
	}
	prompt := pyIntOrZero(promptRaw)
	total := pyIntOrZero(usage["total_tokens"])
	completion := 0
	if v, ok := usage["completion_tokens"]; ok && v != nil {
		completion = pyIntOrZero(v)
	} else if v, ok := usage["output_tokens"]; ok && v != nil {
		completion = pyIntOrZero(v)
	} else if total != 0 && prompt != 0 {
		completion = total - prompt
		if completion < 0 {
			completion = 0
		}
	} else {
		completion = total
	}
	if total == 0 {
		total = prompt + completion
	}
	result := map[string]any{
		"input_tokens":  prompt,
		"output_tokens": completion,
		"total_tokens":  total,
	}
	if details := core.AsMap(usage["completion_tokens_details"]); details != nil {
		if reasoning, ok := details["reasoning_tokens"]; ok && reasoning != nil {
			result["output_tokens_details"] = map[string]any{"reasoning_tokens": reasoning}
		}
	}
	return result
}

// MergeStreamUsage 对应 _merge_stream_usage：把流式 usage 合并到最新值上。
// usage 为空时原样返回 latest。
func MergeStreamUsage(latest, usage map[string]any) map[string]any {
	if len(usage) == 0 {
		return latest
	}
	merged := make(map[string]any, len(latest)+1)
	for k, v := range latest {
		merged[k] = v
	}
	if v, ok := usage["prompt_tokens"]; ok && v != nil {
		merged["input_tokens"] = pyIntOrZero(v)
	} else if v, ok := usage["input_tokens"]; ok && v != nil {
		merged["input_tokens"] = pyIntOrZero(v)
	}

	if v, ok := usage["completion_tokens"]; ok && v != nil {
		merged["output_tokens"] = pyIntOrZero(v)
	} else if v, ok := usage["output_tokens"]; ok && v != nil {
		merged["output_tokens"] = pyIntOrZero(v)
	} else if v, ok := usage["total_tokens"]; ok && v != nil {
		totalTokens := pyIntOrZero(v)
		if input := pyIntOrZero(merged["input_tokens"]); input != 0 {
			output := totalTokens - input
			if output < 0 {
				output = 0
			}
			merged["output_tokens"] = output
		} else {
			merged["output_tokens"] = totalTokens
		}
	}

	if v, ok := usage["total_tokens"]; ok && v != nil {
		merged["total_tokens"] = pyIntOrZero(v)
	} else {
		merged["total_tokens"] = pyIntOrZero(merged["input_tokens"]) + pyIntOrZero(merged["output_tokens"])
	}
	if details := core.AsMap(usage["completion_tokens_details"]); details != nil {
		if reasoning, ok := details["reasoning_tokens"]; ok && reasoning != nil {
			merged["output_tokens_details"] = map[string]any{"reasoning_tokens": reasoning}
		}
	}
	return merged
}

// OpenAIFinishReasonToClaudeStopReason 对应 _openai_finish_reason_to_claude_stop_reason。
func OpenAIFinishReasonToClaudeStopReason(finishReason any) string {
	s, isStr := finishReason.(string)
	if !isStr {
		return "end_turn"
	}
	switch strings.ToLower(s) {
	case "tool_calls", "function_call":
		return "tool_use"
	case "length", "max_tokens", "max_output_tokens":
		return "max_tokens"
	case "stop", "stop_sequence", "end_turn":
		return "end_turn"
	case "content_filter", "safety", "recitation", "refusal":
		return "refusal"
	}
	return "end_turn"
}

// ResponsesCompletionStatus 对应 _responses_completion_status：
// 返回 ("completed", nil) 或 ("incomplete", {"reason": ...})。
func ResponsesCompletionStatus(finishReason any) (string, map[string]any) {
	reason := strings.ToLower(pyStr(finishReason))
	switch reason {
	case "length", "max_tokens", "max_output_tokens":
		return "incomplete", map[string]any{"reason": "max_output_tokens"}
	case "content_filter", "safety", "recitation":
		return "incomplete", map[string]any{"reason": "content_filter"}
	}
	return "completed", nil
}

// EnsureList 对应 _ensure_list：None → []，list 原样，其他 → 单元素列表。
func EnsureList(value any) []any {
	switch t := value.(type) {
	case nil:
		return []any{}
	case []any:
		return t
	case []map[string]any:
		return toAnySlice(t)
	default:
		return []any{value}
	}
}

// ---- 上游字节流来源（对应 Python 的 body_iterator） ----

// ChunkSource 对应 _iter_sse_json_events(body_iterator) 的 body_iterator。
// Next 返回下一段字节；io.EOF 表示正常结束；其他错误表示上游中断。
type ChunkSource interface {
	Next() ([]byte, error)
}

// NextFunc 把 pull 函数适配为 ChunkSource。
type NextFunc func() ([]byte, error)

// Next 实现 ChunkSource。
func (f NextFunc) Next() ([]byte, error) { return f() }

type readerSource struct {
	r   io.Reader
	buf [32 * 1024]byte
	err error
}

// ReaderSource adapts a reader to a ChunkSource. A chunk is valid until the
// next call to Next.
func ReaderSource(r io.Reader) ChunkSource { return &readerSource{r: r} }

func (s *readerSource) Next() ([]byte, error) {
	if s.err != nil {
		return nil, s.err
	}
	for {
		n, err := s.r.Read(s.buf[:])
		if n > 0 {
			s.err = err
			return s.buf[:n], nil
		}
		if err != nil {
			return nil, err
		}
	}
}

type sliceSource struct {
	chunks [][]byte
}

// SliceSource 把一组字节片段适配为 ChunkSource（测试或一次性输入）。
func SliceSource(chunks ...[]byte) ChunkSource { return &sliceSource{chunks: chunks} }

func (s *sliceSource) Next() ([]byte, error) {
	if len(s.chunks) == 0 {
		return nil, io.EOF
	}
	chunk := s.chunks[0]
	s.chunks = s.chunks[1:]
	return chunk, nil
}

// ---- SSE 解析 ----

const sseEventSizeLimit = 4 * 1024 * 1024

var (
	// ErrSSEEventTooLarge 对应 ValueError("SSE event exceeds the size limit")。
	ErrSSEEventTooLarge = errors.New("SSE event exceeds the size limit")
	// ErrSSEDataNotObject 对应 ValueError("SSE data must be an object")。
	ErrSSEDataNotObject = errors.New("SSE data must be an object")
)

// SSEEventIterator 对应异步生成器 _iter_sse_json_events：独立于传输分块地解码 UTF-8 并切分 SSE 事件。
// 结束（[DONE]、EOF 或出错）时自动关闭实现了 io.Closer 的来源。
type SSEEventIterator struct {
	src        ChunkSource
	dec        utf8StreamDecoder
	buffer     string
	finished   bool // 见到 data: [DONE]
	inputEnded bool
	done       bool
	closed     bool
}

// IterSSEJSONEvents 创建迭代器。
func IterSSEJSONEvents(src ChunkSource) *SSEEventIterator {
	return &SSEEventIterator{src: src}
}

// Next 返回下一个 data 事件（JSON 对象）；流结束返回 io.EOF。
func (it *SSEEventIterator) Next() (map[string]any, error) {
	for {
		if it.done {
			return nil, io.EOF
		}
		buffered := len(it.buffer)
		event, ok, err := it.nextFromBuffer()
		if err != nil {
			it.terminate()
			return nil, err
		}
		if ok {
			return event, nil
		}
		if !it.finished && len(it.buffer) < buffered {
			// Drain any events buffered after a comment before reading upstream.
			continue
		}
		if it.finished || it.inputEnded {
			// An unfinished event at EOF is discarded, as required by SSE framing.
			if utf8.RuneCountInString(it.buffer) > sseEventSizeLimit {
				it.terminate()
				return nil, ErrSSEEventTooLarge
			}
			it.terminate()
			return nil, io.EOF
		}
		if !strings.Contains(it.buffer, "\n\n") && utf8.RuneCountInString(it.buffer) > sseEventSizeLimit {
			it.terminate()
			return nil, ErrSSEEventTooLarge
		}
		chunk, err := it.src.Next()
		if errors.Is(err, io.EOF) {
			it.inputEnded = true
			text, derr := it.dec.Decode(nil, true)
			if derr != nil {
				it.terminate()
				return nil, derr
			}
			it.buffer += text
			continue
		}
		if err != nil {
			it.terminate()
			return nil, err
		}
		if len(chunk) == 0 {
			continue
		}
		text, derr := it.dec.Decode(chunk, false)
		if derr != nil {
			it.terminate()
			return nil, derr
		}
		it.buffer += text
	}
}

// Close 提前结束迭代并关闭来源（对应 finally 中的 aclose）。
func (it *SSEEventIterator) Close() error {
	it.done = true
	return it.closeSource()
}

func (it *SSEEventIterator) terminate() {
	it.done = true
	_ = it.closeSource()
}

func (it *SSEEventIterator) closeSource() error {
	if it.closed {
		return nil
	}
	it.closed = true
	if c, ok := it.src.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// nextFromBuffer 处理缓冲区中的下一个完整事件；ok 为 false 且 err 为 nil 表示需要更多输入。
func (it *SSEEventIterator) nextFromBuffer() (map[string]any, bool, error) {
	idx := strings.Index(it.buffer, "\n\n")
	if idx < 0 {
		return nil, false, nil
	}
	event := it.buffer[:idx]
	it.buffer = it.buffer[idx+2:]
	if hasDoneLine(event) {
		it.finished = true
		return nil, false, nil
	}
	if utf8.RuneCountInString(event) > sseEventSizeLimit {
		return nil, false, ErrSSEEventTooLarge
	}
	data := joinDataLines(event)
	if data == "" {
		return nil, false, nil
	}
	parsed, err := core.Unmarshal([]byte(data))
	if err != nil {
		return nil, false, err
	}
	obj, isObj := parsed.(map[string]any)
	if !isObj {
		return nil, false, ErrSSEDataNotObject
	}
	return obj, true, nil
}

func hasDoneLine(event string) bool {
	for _, line := range pySplitLines(event) {
		if strings.HasPrefix(line, "data:") && strings.TrimSpace(line[5:]) == "[DONE]" {
			return true
		}
	}
	return false
}

func joinDataLines(event string) string {
	var lines []string
	for _, line := range pySplitLines(event) {
		if strings.HasPrefix(line, "data:") {
			lines = append(lines, strings.TrimLeft(line[5:], " "))
		}
	}
	return strings.Join(lines, "\n")
}

// pySplitLines 对应 str.splitlines()：按 \n \r \r\n \v \f \x1c \x1d \x1e \x85 \u2028 \u2029 切分，
// 末尾换行不产生空串。
func pySplitLines(s string) []string {
	var lines []string
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if isPyLineBreak(r) {
			lines = append(lines, s[start:i])
			i += size
			if r == '\r' && i < len(s) && s[i] == '\n' {
				i++
			}
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func isPyLineBreak(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
		return true
	}
	return false
}

var errInvalidUTF8 = errors.New("'utf-8' codec can't decode byte")

// utf8StreamDecoder 对应 io.IncrementalNewlineDecoder(codecs.getincrementaldecoder("utf-8-sig")(), translate=True)：
// 严格 UTF-8 增量解码、去掉开头 BOM、把 \r\n 与 \r 统一为 \n。
type utf8StreamDecoder struct {
	pending    []byte
	pendingCR  bool
	bomChecked bool
}

func (d *utf8StreamDecoder) Decode(b []byte, final bool) (string, error) {
	data := make([]byte, 0, len(d.pending)+len(b))
	data = append(data, d.pending...)
	data = append(data, b...)
	d.pending = nil
	var out strings.Builder
	i := 0
	for i < len(data) {
		r, size := utf8.DecodeRune(data[i:])
		if r == utf8.RuneError && size == 1 {
			if !utf8.FullRune(data[i:]) {
				if final {
					return "", errInvalidUTF8
				}
				d.pending = append([]byte(nil), data[i:]...)
				break
			}
			return "", errInvalidUTF8
		}
		if !d.bomChecked {
			d.bomChecked = true
			if r == '\uFEFF' {
				i += size
				continue
			}
		}
		out.Write(data[i : i+size])
		i += size
	}
	return d.translateNewlines(out.String(), final), nil
}

func (d *utf8StreamDecoder) translateNewlines(s string, final bool) string {
	if d.pendingCR {
		s = "\r" + s
		d.pendingCR = false
	}
	if len(s) > 0 && s[len(s)-1] == '\r' && !final {
		d.pendingCR = true
		s = s[:len(s)-1]
	}
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// ---- 上游 Chat Completions 流生命周期 ----

// InterruptedEvent 对应异常分支：{"error": {"message": "Upstream stream interrupted.", ...}}。
func InterruptedEvent() map[string]any {
	return map[string]any{
		"error": map[string]any{
			"message": "Upstream stream interrupted.",
			"type":    "server_error",
			"code":    "stream_error",
		},
	}
}

// IncompleteStreamEvent 对应流在没有 finish_reason 的情况下结束：
// {"error": {"message": "Upstream stream ended without a finish reason.", ...}}。
func IncompleteStreamEvent() map[string]any {
	return map[string]any{
		"error": map[string]any{
			"message": "Upstream stream ended without a finish reason.",
			"type":    "server_error",
			"code":    "incomplete_stream",
		},
	}
}

// ChatStreamNormalizer 是 _iter_chat_stream_events 的逐事件处理器（不含 SSE 解析）：
// 在尾部 usage 之后只发出一个终止 choice；绝不把中断的流当成成功。
// Chat Completions 可能在 finish_reason 之后发送 choices=[] 的 usage 块；
// Responses / Claude 两个适配层都消费这一归一化生命周期。
type ChatStreamNormalizer struct {
	usage        map[string]any
	finishReason any
	tools        ToolDeltaNormalizer
}

// NewChatStreamNormalizer 创建归一化器。
func NewChatStreamNormalizer() *ChatStreamNormalizer {
	return &ChatStreamNormalizer{
		usage: map[string]any{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0},
	}
}

// Push 对应 async for parsed in events 的循环体：处理一个已解析的上游事件。
//   - events：应向下发射的事件；
//   - stop：流在此终止（上游 error 事件透传后结束）；
//   - err：处理异常，对应 Python 的 except Exception 分支——调用方应发射 InterruptedEvent() 并结束。
func (n *ChatStreamNormalizer) Push(parsed map[string]any) (events []map[string]any, stop bool, err error) {
	if pyTruthy(parsed["error"]) {
		return []map[string]any{parsed}, true, nil
	}
	rawUsage := parsed["usage"]
	usage := map[string]any{}
	if rawUsage != nil {
		usage = core.AsMap(rawUsage)
		if usage == nil {
			return nil, true, errors.New("upstream usage is not an object")
		}
	}
	n.usage = MergeStreamUsage(n.usage, usage)

	rawChoices := parsed["choices"]
	if !pyTruthy(rawChoices) {
		return []map[string]any{parsed}, false, nil
	}
	choices, isList := rawChoices.([]any)
	if !isList || len(choices) == 0 {
		return nil, true, errors.New("upstream choices is not a list")
	}
	choice, isMap := choices[0].(map[string]any)
	if !isMap {
		return nil, true, errors.New("upstream choice is not an object")
	}
	if pyTruthy(choice["finish_reason"]) {
		n.finishReason = choice["finish_reason"]
	}
	rawDelta := choice["delta"]
	delta := map[string]any{}
	if rawDelta != nil {
		deltaMap := core.AsMap(rawDelta)
		if deltaMap == nil {
			return nil, true, errors.New("upstream delta is not an object")
		}
		for k, v := range deltaMap {
			delta[k] = v
		}
	}
	for _, field := range []string{"content", "reasoning_content"} {
		if v := delta[field]; v != nil {
			if _, isStr := v.(string); !isStr {
				return nil, true, &ValueError{Message: fmt.Sprintf("Invalid %s delta", field)}
			}
		}
	}
	if extra := delta["extra_content"]; extra != nil {
		extraMap, isMap := extra.(map[string]any)
		if !isMap {
			return nil, true, &ValueError{Message: "Invalid reasoning metadata"}
		}
		if google, has := extraMap["google"]; has {
			if _, isMap := google.(map[string]any); !isMap {
				return nil, true, &ValueError{Message: "Invalid reasoning metadata"}
			}
		}
	}
	// SDKs may explicitly serialize an absent optional tool array as null.
	if rawCalls := delta["tool_calls"]; rawCalls != nil {
		deltas, err := n.tools.FeedValue(rawCalls)
		if err != nil {
			return nil, true, err
		}
		delta["tool_calls"] = toAnySlice(deltas)
	}
	newChoice := make(map[string]any, len(choice)+2)
	for k, v := range choice {
		newChoice[k] = v
	}
	newChoice["delta"] = delta
	newChoice["finish_reason"] = nil
	out := make(map[string]any, len(parsed))
	for k, v := range parsed {
		out[k] = v
	}
	out["choices"] = []any{newChoice}
	return []map[string]any{out}, false, nil
}

// End 对应上游正常结束后的收尾：补齐未发射的工具增量，然后要么报告缺少 finish_reason，
// 要么发出携带 usage 的终止 choice。err 非空时调用方应发射 InterruptedEvent() 并结束。
func (n *ChatStreamNormalizer) End() ([]map[string]any, error) {
	events := []map[string]any{}
	pending, err := n.tools.Finish()
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		events = append(events, map[string]any{
			"choices": []any{map[string]any{
				"delta":         map[string]any{"tool_calls": toAnySlice(pending)},
				"finish_reason": nil,
			}},
		})
	}
	if n.finishReason == nil {
		return append(events, IncompleteStreamEvent()), nil
	}
	return append(events, map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": n.finishReason}},
		"usage":   n.usage,
	}), nil
}

// ChatStreamIterator 对应异步生成器 _iter_chat_stream_events(body_iterator)。
// 它不会以错误结束：任何异常都转换为 {"error": {...}} 事件后结束。
type ChatStreamIterator struct {
	events *SSEEventIterator
	norm   *ChatStreamNormalizer
	queue  []map[string]any
	done   bool
}

// IterChatStreamEvents 创建迭代器。
func IterChatStreamEvents(src ChunkSource) *ChatStreamIterator {
	return &ChatStreamIterator{events: IterSSEJSONEvents(src), norm: NewChatStreamNormalizer()}
}

// Next 返回下一个事件；流结束返回 io.EOF。
func (it *ChatStreamIterator) Next() (map[string]any, error) {
	for {
		if len(it.queue) > 0 {
			event := it.queue[0]
			it.queue = it.queue[1:]
			return event, nil
		}
		if it.done {
			return nil, io.EOF
		}
		parsed, err := it.events.Next()
		if errors.Is(err, io.EOF) {
			events, eerr := it.norm.End()
			if eerr != nil {
				return it.interrupt()
			}
			it.queue = events
			it.done = true
			continue
		}
		if err != nil {
			return it.interrupt()
		}
		events, stop, perr := it.norm.Push(parsed)
		if perr != nil {
			return it.interrupt()
		}
		it.queue = events
		if stop {
			it.done = true
		}
	}
}

// Close 提前结束迭代并关闭上游来源。
func (it *ChatStreamIterator) Close() error {
	it.done = true
	return it.events.Close()
}

func (it *ChatStreamIterator) interrupt() (map[string]any, error) {
	it.done = true
	_ = it.events.Close()
	return InterruptedEvent(), nil
}

// ---- Python 语义小工具 ----

// pyInt 对应 int(value)：float 向零截断，字符串按 int() 解析，bool 为 0/1；无法转换时 ok=false。
func pyInt(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		if t != t || t > float64(math.MaxInt) || t < float64(math.MinInt) {
			return 0, false
		}
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return 0, false
		}
		return pyInt(f)
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return 0, false
		}
		return n, true
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func pyIntOrZero(v any) int {
	n, ok := pyInt(v)
	if !ok {
		return 0
	}
	return n
}

// pyStr 对应 str(value)（None → ""）。
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case fmt.Stringer:
		return t.String()
	}
	return fmt.Sprintf("%v", v)
}
