// Package core 定义请求/响应共享类型与 JSON 工具，供各协议适配层与编排层共用。
//
// 对应 Python 侧：app/models/schemas.py、app/services/gemini_response.py、app/utils/sse.py。
package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"lajdnsma-go/internal/stealth"
)

// ---- JSON 工具 ----

// MarshalJSON 输出不转义 HTML、不转义非 ASCII 的紧凑 JSON。
func MarshalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return unescapeLineSeparators(out), nil
}

// MarshalIndent 对应 json.dumps(indent=4, ensure_ascii=False)。
func MarshalIndent(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "    ")
	if err := enc.Encode(v); err != nil {
		return fmt.Sprintf("%v", v)
	}
	out := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return string(unescapeLineSeparators(out))
}

// unescapeLineSeparators 把 encoding/json 产出的 `\u2028` / `\u2029` 还原成
// 对应的原始字符——Python json.dumps(ensure_ascii=False) 不转义这两个字符。
//
// 注意必须判断反斜杠的奇偶性：载荷里若本来就含有字面文本 `\u2028`
// （例如模型输出或工具参数里的一段文本），encoding/json 会把它编码成
// `\\u2028`，此时 `\u2028` 前面的反斜杠已被转义，不能当作转义序列还原，
// 否则会生成非法 JSON（`\` + 裸 U+2028）。无匹配时直接返回入参切片，不分配。
func unescapeLineSeparators(b []byte) []byte {
	first := -1
	for i := 0; i+5 < len(b); i++ {
		if b[i] != '\\' || b[i+1] != 'u' || b[i+2] != '2' || b[i+3] != '0' || b[i+4] != '2' {
			continue
		}
		if b[i+5] != '8' && b[i+5] != '9' {
			continue
		}
		// 统计紧邻其前的连续反斜杠数量：奇数表示这个反斜杠本身已被转义。
		n := 0
		for j := i - 1; j >= 0 && b[j] == '\\'; j-- {
			n++
		}
		if n%2 == 0 {
			first = i
			break
		}
	}
	if first < 0 {
		return b
	}
	out := make([]byte, 0, len(b))
	out = append(out, b[:first]...)
	for i := first; i < len(b); {
		if i+5 < len(b) && b[i] == '\\' && b[i+1] == 'u' && b[i+2] == '2' && b[i+3] == '0' && b[i+4] == '2' && (b[i+5] == '8' || b[i+5] == '9') {
			n := 0
			for j := i - 1; j >= 0 && b[j] == '\\'; j-- {
				n++
			}
			if n%2 == 0 {
				if b[i+5] == '8' {
					out = append(out, 0xe2, 0x80, 0xa8) // U+2028 LINE SEPARATOR
				} else {
					out = append(out, 0xe2, 0x80, 0xa9) // U+2029 PARAGRAPH SEPARATOR
				}
				i += 6
				continue
			}
		}
		out = append(out, b[i])
		i++
	}
	return out
}

// Unmarshal decodes one JSON document and preserves integers that would lose
// precision as float64.
func Unmarshal(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if len(bytes.Trim(b[dec.InputOffset():], " \t\r\n")) != 0 {
		return nil, fmt.Errorf("extra data after JSON value")
	}
	return normalizeNumbers(v), nil
}

func normalizeNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if !strings.ContainsAny(t.String(), ".eE") {
			const safeInteger = 1 << 53
			i, err := t.Int64()
			if err != nil || i < -safeInteger || i > safeInteger {
				return t
			}
			return float64(i)
		}
		f, _ := t.Float64()
		return f
	case map[string]any:
		for k, vv := range t {
			t[k] = normalizeNumbers(vv)
		}
		return t
	case []any:
		for i, vv := range t {
			t[i] = normalizeNumbers(vv)
		}
		return t
	}
	return v
}

// AsMap 安全取 map。
func AsMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// AsSlice 安全取切片。
func AsSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

// AsString 安全取字符串（非字符串返回 ""）。
func AsString(v any) string {
	s, _ := v.(string)
	return s
}

// AsFloat 安全取数字。
func AsFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	}
	return 0, false
}

// AsInt 安全取整数（float 向下取整）。
func AsInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), int64(int(n)) == n
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), int64(int(i)) == i
		}
	}
	f, ok := AsFloat(v)
	if !ok || math.IsNaN(f) || f < float64(math.MinInt) || f >= -float64(math.MinInt) {
		return 0, false
	}
	return int(f), true
}

// AsBool 安全取布尔。
func AsBool(v any) bool {
	b, _ := v.(bool)
	return b
}

// GetMap 取 m[key] 并断言为 map。
func GetMap(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	return AsMap(m[key])
}

// GetSlice 取 m[key] 并断言为切片。
func GetSlice(m map[string]any, key string) []any {
	if m == nil {
		return nil
	}
	return AsSlice(m[key])
}

// GetString 取 m[key] 并断言为字符串。
func GetString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	return AsString(m[key])
}

// ---- SSE ----

// SSEData 对应 sse_data："data: {json}\n\n"。
func SSEData(payload any) string {
	b, err := MarshalJSON(payload)
	if err != nil {
		return ""
	}
	return "data: " + string(b) + "\n\n"
}

// SSEText 对应 sse_text。
func SSEText(data string) string { return "data: " + data + "\n\n" }

// SSEDone 对应 sse_done。
func SSEDone() string { return "data: [DONE]\n\n" }

// SSEEvent 对应 sse_event。
func SSEEvent(event string, payload any) string {
	return "event: " + event + "\n" + SSEData(payload)
}

// ---- 请求类型 ----

// ChatCompletionRequest 对应 schemas.ChatCompletionRequest（OpenAI 兼容请求）。
// 可选字段使用指针以区分“未提供”与默认值；MaxTokens 同时接受 max_completion_tokens。
type ChatCompletionRequest struct {
	Model            string           `json:"model"`
	Messages         []map[string]any `json:"messages"`
	Temperature      *float64         `json:"temperature,omitempty"`
	TopP             *float64         `json:"top_p,omitempty"`
	TopK             *float64         `json:"top_k,omitempty"`
	N                *int             `json:"n,omitempty"`
	Stream           bool             `json:"stream,omitempty"`
	Stop             any              `json:"stop,omitempty"`
	MaxTokens        *int             `json:"max_tokens,omitempty"`
	ResponseFormat   map[string]any   `json:"response_format,omitempty"`
	PresencePenalty  *float64         `json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64         `json:"frequency_penalty,omitempty"`
	Seed             *int             `json:"seed,omitempty"`
	Logprobs         bool             `json:"logprobs,omitempty"`
	ResponseLogprobs bool             `json:"response_logprobs,omitempty"`
	ThinkingBudget   *int             `json:"thinking_budget,omitempty"`
	EnableThinking   *bool            `json:"enable_thinking,omitempty"`
	ReasoningEffort  string           `json:"reasoning_effort,omitempty"`
	ExposeReasoning  bool             `json:"expose_reasoning,omitempty"`
	// ExposeReasoningProvided 表示请求体中显式出现了 expose_reasoning（用于区分 false 与未提供）。
	ExposeReasoningProvided bool             `json:"-"`
	SourceProtocol          string           `json:"source_protocol,omitempty"`
	Tools                   []map[string]any `json:"tools,omitempty"`
	ToolChoice              any              `json:"tool_choice,omitempty"`
	ParallelToolCalls       *bool            `json:"parallel_tool_calls,omitempty"`
}

type chatCompletionAlias ChatCompletionRequest

// UnmarshalJSON resolves max_completion_tokens before decoding the winning field.
func (r *ChatCompletionRequest) UnmarshalJSON(b []byte) error {
	var request chatCompletionAlias
	wire := struct {
		*chatCompletionAlias
		MaxTokens           json.RawMessage `json:"max_tokens"`
		MaxCompletionTokens json.RawMessage `json:"max_completion_tokens"`
		ExposeReasoning     json.RawMessage `json:"expose_reasoning"`
	}{chatCompletionAlias: &request}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&wire); err != nil {
		return err
	}
	tokens := wire.MaxCompletionTokens
	if len(tokens) == 0 {
		tokens = wire.MaxTokens
	}
	if len(tokens) != 0 {
		if err := json.Unmarshal(tokens, &request.MaxTokens); err != nil {
			return err
		}
	}
	if len(wire.ExposeReasoning) != 0 && !bytes.Equal(wire.ExposeReasoning, []byte("null")) {
		if err := json.Unmarshal(wire.ExposeReasoning, &request.ExposeReasoning); err != nil {
			return err
		}
		request.ExposeReasoningProvided = true
	}
	for _, message := range request.Messages {
		normalizeNumbers(message)
	}
	for _, tool := range request.Tools {
		normalizeNumbers(tool)
	}
	normalizeNumbers(request.ResponseFormat)
	request.Stop = normalizeNumbers(request.Stop)
	request.ToolChoice = normalizeNumbers(request.ToolChoice)
	*r = ChatCompletionRequest(request)
	return nil
}

// TemperatureOrDefault 返回 temperature（默认 0.7）。
func (r *ChatCompletionRequest) TemperatureOrDefault() float64 {
	if r.Temperature != nil {
		return *r.Temperature
	}
	return 0.7
}

// NOrDefault 返回 n（默认 1）。
func (r *ChatCompletionRequest) NOrDefault() int {
	if r.N != nil {
		return *r.N
	}
	return 1
}

// ToolChoiceOrDefault 返回 tool_choice（默认 "auto"）。
func (r *ChatCompletionRequest) ToolChoiceOrDefault() any {
	if r.ToolChoice == nil {
		return "auto"
	}
	return r.ToolChoice
}

// EnableThinkingOrDefault 返回 enable_thinking（默认 true）。
func (r *ChatCompletionRequest) EnableThinkingOrDefault() bool {
	if r.EnableThinking != nil {
		return *r.EnableThinking
	}
	return true
}

// Request 是统一的入站请求表示（对应 AIRequest 与 ChatCompletionRequest 的公共面）。
// FormatType 为 "gemini" 时 Payload 承载 Gemini 原生请求；否则 OpenAI 承载 OpenAI 兼容请求。
type Request struct {
	FormatType string
	Model      string
	Stream     bool
	APIVersion string
	Payload    map[string]any // Gemini 原生
	OpenAI     *ChatCompletionRequest
}

// NewOpenAIRequest 由 ChatCompletionRequest 构造。
func NewOpenAIRequest(r *ChatCompletionRequest) *Request {
	return &Request{FormatType: "openai", Model: r.Model, Stream: r.Stream, OpenAI: r}
}

// NewGeminiRequest 对应 AIRequest(payload=ChatRequestGemini, model, stream, format_type="gemini", api_version)。
func NewGeminiRequest(payload map[string]any, model string, stream bool, apiVersion string) *Request {
	return &Request{FormatType: "gemini", Model: model, Stream: stream, APIVersion: apiVersion, Payload: payload}
}

// IsGemini 对应 is_gemini_request。
func (r *Request) IsGemini() bool { return r.FormatType == "gemini" }

// GeminiPayload 返回 Gemini 原生 payload（systemInstruction 别名归一为 system_instruction）。
func (r *Request) GeminiPayload() map[string]any { return r.Payload }

// ---- Gemini 响应包装 ----

// GeminiResponse 对应 GeminiResponseWrapper。
type GeminiResponse struct {
	Data             map[string]any
	WireBytes        int // Decompressed upstream JSON size before parsing.
	model            string
	finishReason     string
	text             string
	thoughts         *string
	functionCalls    []map[string]any
	promptTokens     *int
	candidatesTokens *int
	totalTokens      *int
	thoughtsTokens   *int
}

// CacheSizeBytes is the upstream JSON size used for cache capacity accounting.
func (r *GeminiResponse) CacheSizeBytes() int64 {
	if r == nil {
		return 0
	}
	return int64(r.WireBytes)
}

// WrapGemini 构造包装器。
func WrapGemini(data map[string]any) *GeminiResponse {
	r := &GeminiResponse{Data: data, model: "gemini"}
	first := firstMap(GetSlice(data, "candidates"))
	if first != nil {
		if fr, ok := first["finishReason"].(string); ok {
			r.finishReason = fr
		}
		var textParts, thoughtParts []string
		for _, p := range GetSlice(GetMap(first, "content"), "parts") {
			part := AsMap(p)
			if part == nil {
				continue
			}
			if AsBool(part["thought"]) {
				if t, ok := part["text"].(string); ok {
					thoughtParts = append(thoughtParts, t)
				}
			} else if t, ok := part["text"].(string); ok {
				textParts = append(textParts, t)
			}
			if fc := AsMap(part["functionCall"]); fc != nil {
				call := map[string]any{}
				for k, v := range fc {
					call[k] = v
				}
				sig := AsString(part["thoughtSignature"])
				if sig == "" {
					sig = AsString(part["thought_signature"])
				}
				if sig != "" {
					call["extra_content"] = map[string]any{"google": map[string]any{"thought_signature": sig}}
				}
				r.functionCalls = append(r.functionCalls, call)
			}
		}
		r.text = strings.Join(textParts, "")
		if len(thoughtParts) > 0 {
			s := strings.Join(thoughtParts, "")
			r.thoughts = &s
		}
	}
	usage := GetMap(data, "usageMetadata")
	r.promptTokens = intPtr(usage["promptTokenCount"])
	r.candidatesTokens = intPtr(usage["candidatesTokenCount"])
	r.totalTokens = intPtr(usage["totalTokenCount"])
	r.thoughtsTokens = intPtr(usage["thoughtsTokenCount"])
	return r
}

func firstMap(items []any) map[string]any {
	if len(items) == 0 {
		return nil
	}
	return AsMap(items[0])
}

func intPtr(v any) *int {
	if n, ok := AsInt(v); ok {
		return &n
	}
	return nil
}

// SetModel 设置响应模型名。
func (r *GeminiResponse) SetModel(model string) { r.model = model }

// Model 返回模型名。
func (r *GeminiResponse) Model() string { return r.model }

// Text 返回正文。
func (r *GeminiResponse) Text() string { return r.text }

// FinishReason 返回 finishReason（可能为空）。
func (r *GeminiResponse) FinishReason() string { return r.finishReason }

// Thoughts 返回思考内容（nil 表示没有）。
func (r *GeminiResponse) Thoughts() *string { return r.thoughts }

// FunctionCalls 返回函数调用（nil 表示没有）。
func (r *GeminiResponse) FunctionCalls() []map[string]any { return r.functionCalls }

// PromptTokenCount / CandidatesTokenCount / TotalTokenCount / ThoughtsTokenCount 返回 usage（nil 表示缺失）。
func (r *GeminiResponse) PromptTokenCount() *int     { return r.promptTokens }
func (r *GeminiResponse) CandidatesTokenCount() *int { return r.candidatesTokens }
func (r *GeminiResponse) TotalTokenCount() *int      { return r.totalTokens }
func (r *GeminiResponse) ThoughtsTokenCount() *int   { return r.thoughtsTokens }

// IsEmpty 对应 is_empty_gemini_response：无正文且无函数调用。
func (r *GeminiResponse) IsEmpty() bool {
	return r == nil || (r.text == "" && len(r.functionCalls) == 0)
}

// HasNativeOutput recognizes outputs the Chat adapter does not represent.
func (r *GeminiResponse) HasNativeOutput() bool {
	if r == nil {
		return false
	}
	for _, candidate := range GetSlice(r.Data, "candidates") {
		for _, value := range GetSlice(GetMap(AsMap(candidate), "content"), "parts") {
			part := AsMap(value)
			if AsBool(part["thought"]) {
				continue
			}
			if GetString(part, "text") != "" || len(GetMap(part, "functionCall")) > 0 ||
				GetString(GetMap(part, "inlineData"), "data") != "" ||
				GetString(GetMap(part, "fileData"), "fileUri") != "" ||
				len(GetMap(part, "executableCode")) > 0 || len(GetMap(part, "codeExecutionResult")) > 0 {
				return true
			}
		}
	}
	return false
}

// JSONDumps 对应 json_dumps（indent=4）。
func (r *GeminiResponse) JSONDumps() string { return MarshalIndent(r.Data) }

// Usage 对应 schemas.Usage。
type Usage struct {
	PromptTokens        int            `json:"prompt_tokens"`
	CompletionTokens    int            `json:"completion_tokens"`
	TotalTokens         int            `json:"total_tokens"`
	CompletionTokensDet map[string]int `json:"completion_tokens_details"`
}

// NewOpenAIChunkID 生成 chatcmpl-* 标识。
func NewOpenAIChunkID() string { return stealth.GenOpenAIChunkID() }
