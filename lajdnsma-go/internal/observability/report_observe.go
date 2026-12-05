package observability

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"lajdnsma-go/internal/core"
)

// 本文件对应 request_reporting.py 中的响应观测：observe / _text / capture 及流式解码器。

// Observe 对应 observe(payload, stream=False)：用一条（已解码的）响应载荷更新报告。
func (r *RequestReport) Observe(payload any, stream bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observeLocked(payload, stream)
}

func (r *RequestReport) observeLocked(payload any, stream bool) {
	obs := InspectPayload(payload, stream)
	if obs.Model != "" {
		r.model = obs.Model
	}
	if obs.TerminalFailure {
		r.terminalFail = true
	}
	for name, value := range obs.Tokens {
		r.tokens.maxAssign(name, value)
	}
	prevChars, prevPreview := r.thinkingChars, r.thinkingPreview
	sawThinking := false
	for _, op := range obs.TextOps {
		if op.IsThinking && op.Text != "" {
			sawThinking = true
		}
		r.textLocked(op.Text, op.IsThinking, op.Replace)
	}
	if obs.PreserveThinkingIfEmpty && !sawThinking {
		r.thinkingChars, r.thinkingPreview = prevChars, prevPreview
	}
	for _, id := range obs.ToolIDs {
		r.toolIDs[id] = struct{}{}
	}
	if obs.FinishReason != "" {
		r.finishedReason = obs.FinishReason
	}
}

// textLocked 对应 _text(value, thinking=False, replace=False)；len / 切片均按码点。
func (r *RequestReport) textLocked(value string, thinking, replace bool) {
	if value != "" {
		if r.firstOutputMS == nil {
			ms := r.elapsedLocked()
			r.firstOutputMS = &ms
		}
		if !thinking && r.firstTextMS == nil {
			ms := r.elapsedLocked()
			r.firstTextMS = &ms
		}
	}
	count, preview := &r.textChars, &r.textPreview
	if thinking {
		count, preview = &r.thinkingChars, &r.thinkingPreview
	}
	if replace {
		*count = runeLen(value)
		*preview = runePrefix(value, r.previewLimit)
		return
	}
	*count += runeLen(value)
	remaining := r.previewLimit - runeLen(*preview)
	if remaining > 0 {
		*preview += runePrefix(value, remaining)
	}
}

// Capture 对应 capture(body, final)：累积响应字节并解析其中的 JSON / SSE 事件。
// final 为 true 表示响应体已结束（对应 more_body=False）。
func (r *RequestReport) Capture(body []byte, final bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.responseBytes += len(body)
	if r.captureTruncated {
		return
	}
	// 对应中间件对 capture 的 try/except：任何解析异常都只是停止抓取。
	defer func() {
		if recover() != nil {
			r.captureTruncated = true
		}
	}()
	decoded := r.decoder.decode(body, final)
	r.bufferRunes += runeLen(decoded)
	r.buffer += decoded
	if r.bufferRunes > MaxCaptureBytes {
		r.buffer = ""
		r.bufferRunes = 0
		r.captureTruncated = true
		return
	}
	if r.mediaType == "text/event-stream" {
		for {
			i := strings.Index(r.buffer, "\n\n")
			if i < 0 {
				break
			}
			event := r.buffer[:i]
			r.buffer = r.buffer[i+2:]
			var dataLines []string
			for _, line := range pySplitlines(event) {
				if strings.HasPrefix(line, "data:") {
					dataLines = append(dataLines, strings.TrimLeft(line[len("data:"):], " "))
				}
			}
			data := strings.Join(dataLines, "\n")
			if data == "" || data == "[DONE]" {
				continue
			}
			payload, err := core.Unmarshal([]byte(data))
			if err != nil {
				continue
			}
			r.observeLocked(payload, true)
		}
		r.bufferRunes = runeLen(r.buffer)
		return
	}
	if final && strings.TrimSpace(r.buffer) != "" {
		if payload, err := core.Unmarshal([]byte(r.buffer)); err == nil {
			r.observeLocked(payload, false)
		}
		r.buffer = ""
		r.bufferRunes = 0
	}
}

// captureDecoder 对应 codecs.getincrementaldecoder("utf-8-sig")(errors="replace") 外包
// io.IncrementalNewlineDecoder(..., translate=True)：去掉流首 BOM，把 \r\n / \r 归一为 \n，
// 末尾孤立的 \r 暂存到下一块（流结束时转换为 \n），不完整的 UTF-8 尾序列也暂存。
type captureDecoder struct {
	started     bool
	pendingCR   bool
	pendingUTF8 []byte
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

func (d *captureDecoder) decode(body []byte, final bool) string {
	data := body
	if d.pendingCR {
		data = append([]byte{'\r'}, data...)
		d.pendingCR = false
	}
	if !d.started {
		for {
			if len(data) >= 3 && bytes.HasPrefix(data, utf8BOM) {
				data = data[3:]
				break
			}
			if !final && len(data) < 3 && bytes.HasPrefix(utf8BOM, data) {
				return "" // 可能是 BOM 的前缀，等待更多输入
			}
			break
		}
		d.started = true
	}
	if len(d.pendingUTF8) > 0 {
		data = append(d.pendingUTF8, data...)
		d.pendingUTF8 = nil
	}
	if !final {
		if n := incompleteUTF8Suffix(data); n > 0 {
			d.pendingUTF8 = append([]byte(nil), data[len(data)-n:]...)
			data = data[:len(data)-n]
		}
	}
	text := string(data)
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c != '\r' {
			b.WriteByte(c)
			continue
		}
		if i+1 < len(text) {
			if text[i+1] == '\n' {
				i++
			}
			b.WriteByte('\n')
		} else if final {
			b.WriteByte('\n')
		} else {
			d.pendingCR = true
		}
	}
	return b.String()
}

// incompleteUTF8Suffix 返回 data 末尾可能是某个多字节序列开头的最长字节数（0 表示没有）。
func incompleteUTF8Suffix(data []byte) int {
	for size := 1; size <= 3 && size <= len(data); size++ {
		start := len(data) - size
		if start < 0 {
			continue
		}
		if !utf8.FullRune(data[start:]) {
			return size
		}
	}
	return 0
}
