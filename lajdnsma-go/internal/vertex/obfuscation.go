// 对应 app/vertex/obfuscation.py：Vertex 加密 / 混淆提示词转换与反混淆
// （-encrypt / -encrypt-full / auto 回退）。与主链路的标准 OpenAI→Gemini 转换解耦。

package vertex

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"lajdnsma-go/internal/core"
)

// trivialContentPattern 对应 re.compile(r"[\s.,]|(and)|(和)|(与)", re.IGNORECASE)。
// Python 的 \s 对 str 是 Unicode 空白（含 \u3000、\u00a0、\x85 等），Go 的
// \s 只匹配 ASCII，这里补 \p{Zs}、NEL 与文件分隔符以对齐。
var trivialContentPattern = regexp.MustCompile(`(?i)[\s\p{Zs}\x{85}\x{1c}-\x{1f}.,]|(and)|(和)|(与)`)

// obfuscateWord 对应 obfuscate_word：在词中间插入 ♩。
func obfuscateWord(word string) string {
	runes := []rune(word)
	if len(runes) <= 1 {
		return word
	}
	midPoint := len(runes) / 2
	return string(runes[:midPoint]) + "♩" + string(runes[midPoint:])
}

// messageHasImage 对应 _message_has_image。
func messageHasImage(message map[string]any) bool {
	if list, ok := message["content"].([]any); ok {
		for _, rawItem := range list {
			item := core.AsMap(rawItem)
			if item != nil && core.GetString(item, "type") == "image_url" {
				return true
			}
		}
		return false
	}
	if content := core.AsMap(message["content"]); content != nil {
		return core.GetString(content, "type") == "image_url"
	}
	return false
}

// pyQuote 对应 urllib.parse.quote(text)（safe 默认为 "/"）。
func pyQuote(text string) string {
	const unreserved = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_.-~/"
	var builder strings.Builder
	builder.Grow(len(text))
	for i := 0; i < len(text); i++ {
		char := text[i]
		if strings.IndexByte(unreserved, char) >= 0 {
			builder.WriteByte(char)
			continue
		}
		fmt.Fprintf(&builder, "%%%02X", char)
	}
	return builder.String()
}

// createEncryptedGeminiPrompt 对应 create_encrypted_gemini_prompt：
// URL 编码用户文本并注入解码协议指令（含图片时直接回退标准转换）。
func createEncryptedGeminiPrompt(ctx context.Context, chatMessages []map[string]any) (promptResult, error) {
	debugLog(ctx, "正在创建加密 Gemini 提示词")
	for _, message := range chatMessages {
		if messageHasImage(message) {
			return createGeminiPrompt(chatMessages)
		}
	}

	newMessages := make([]map[string]any, 0, len(chatMessages)+3)
	newMessages = append(newMessages,
		map[string]any{"role": "system", "content": encryptInstructions},
		map[string]any{"role": "system", "content": "Confirm you understand the output format."},
		map[string]any{"role": "assistant", "content": encryptAckReply},
	)

	for index, message := range chatMessages {
		if core.GetString(message, "role") != "user" {
			newMessages = append(newMessages, message)
			continue
		}
		switch content := message["content"].(type) {
		case string:
			newMessages = append(newMessages, map[string]any{
				"role":    core.GetString(message, "role"),
				"content": pyQuote(content),
			})
		case []any:
			encodedParts := make([]any, 0, len(content))
			for _, rawPart := range content {
				part := core.AsMap(rawPart)
				if part != nil && core.GetString(part, "type") == "text" {
					encodedParts = append(encodedParts, map[string]any{
						"type": "text",
						"text": pyQuote(core.GetString(part, "text")),
					})
					continue
				}
				encodedParts = append(encodedParts, rawPart)
			}
			newMessages = append(newMessages, map[string]any{
				"role":    core.GetString(message, "role"),
				"content": encodedParts,
			})
		default:
			warnLog(ctx, fmt.Sprintf("第 %d 条消息内容既非字符串也非列表，原样透传", index))
			newMessages = append(newMessages, message)
		}
	}

	debugLog(ctx, fmt.Sprintf("加密提示词已创建，共 %d 条消息", len(newMessages)))
	return createGeminiPrompt(newMessages)
}

// findLastTag 对应 _find_last_tag：在 [0, end) 内找最后一个命中的标签。
func findLastTag(contentLower string, tags []string, end *int) (int, string) {
	bestPos := -1
	bestTag := ""
	limit := len(contentLower)
	if end != nil {
		limit = *end
	}
	if limit > len(contentLower) {
		limit = len(contentLower)
	}
	if limit < 0 {
		limit = 0
	}
	haystack := contentLower[:limit]
	for _, tag := range tags {
		pos := strings.LastIndex(haystack, tag)
		if pos > bestPos {
			bestPos = pos
			bestTag = tag
		}
	}
	return bestPos, bestTag
}

// obfuscationSpan 对应 _find_obfuscation_span 的返回值元组。
type obfuscationSpan struct {
	openIndex  int
	openPos    int
	openLen    int
	closeIndex int
	closePos   int
}

// findObfuscationSpan 对应 _find_obfuscation_span：
// 从末尾向前寻找最近一对包含有效正文的 <think>/<thinking> 标签跨度。
func findObfuscationSpan(ctx context.Context, chatMessages []map[string]any) *obfuscationSpan {
	for closeIndex := len(chatMessages) - 1; closeIndex >= 0; closeIndex-- {
		closeMessage := chatMessages[closeIndex]
		role := core.GetString(closeMessage, "role")
		if (role != "user" && role != "system") || messageHasImage(closeMessage) {
			continue
		}
		closeContent, ok := closeMessage["content"].(string)
		if !ok {
			continue
		}
		closePos, closeTag := findLastTag(strings.ToLower(closeContent), []string{"</think>", "</thinking>"}, nil)
		if closePos == -1 {
			continue
		}
		debugLog(ctx, fmt.Sprintf("第 %d 条消息的位置 %d 检测到候选结束标签 %s", closeIndex, closePos, closeTag))

		for openIndex := closeIndex; openIndex >= 0; openIndex-- {
			openMessage := chatMessages[openIndex]
			openRole := core.GetString(openMessage, "role")
			if (openRole != "user" && openRole != "system") || messageHasImage(openMessage) {
				continue
			}
			openContent, ok := openMessage["content"].(string)
			if !ok {
				continue
			}
			searchEnd := len(openContent)
			if openIndex == closeIndex {
				searchEnd = closePos
			}
			openPos, openTag := findLastTag(strings.ToLower(openContent), []string{"<think>", "<thinking>"}, &searchEnd)
			if openPos == -1 || openTag == "" {
				continue
			}
			openLen := len(openTag)
			debugLog(ctx, fmt.Sprintf(
				"第 %d 条消息的位置 %d 检测到候选起始标签 %s，对应结束消息=%d",
				openIndex, openPos, openTag, closeIndex,
			))

			extractedParts := make([]string, 0, closeIndex-openIndex+1)
			for k := openIndex; k <= closeIndex; k++ {
				msgContent, ok := chatMessages[k]["content"].(string)
				if !ok {
					continue
				}
				start := 0
				if k == openIndex {
					start = openPos + openLen
				}
				endPos := len(msgContent)
				if k == closeIndex {
					endPos = closePos
				}
				if start < 0 {
					start = 0
				}
				if start > len(msgContent) {
					start = len(msgContent)
				}
				if endPos < start {
					endPos = start
				}
				if endPos > len(msgContent) {
					endPos = len(msgContent)
				}
				extractedParts = append(extractedParts, msgContent[start:endPos])
			}

			cleaned := trivialContentPattern.ReplaceAllString(strings.Join(extractedParts, ""), "")
			if strings.TrimSpace(cleaned) != "" {
				infoLog(ctx, fmt.Sprintf("标签对（%d, %d）包含有效正文，已选为处理目标", openIndex, closeIndex))
				return &obfuscationSpan{
					openIndex:  openIndex,
					openPos:    openPos,
					openLen:    openLen,
					closeIndex: closeIndex,
					closePos:   closePos,
				}
			}
			infoLog(ctx, fmt.Sprintf("标签对（%d, %d）无有效正文，继续检查更早的起始标签", openIndex, closeIndex))
		}
	}
	return nil
}

// copyMessages 对应 [msg.model_copy(deep=True) for msg in messages]（map 浅拷贝足够，
// 因为后续只替换整条 content）。
func copyMessages(chatMessages []map[string]any) []map[string]any {
	copied := make([]map[string]any, 0, len(chatMessages))
	for _, message := range chatMessages {
		duplicate := make(map[string]any, len(message))
		for key, value := range message {
			duplicate[key] = value
		}
		copied = append(copied, duplicate)
	}
	return copied
}

// clampRange 对应 max(0, min(start, len)) / max(start, min(end, len))。
func clampRange(start, end, length int) (int, int) {
	if start < 0 {
		start = 0
	}
	if start > length {
		start = length
	}
	if end < start {
		end = start
	}
	if end > length {
		end = length
	}
	return start, end
}

// obfuscateSegment 对应 " ".join(obfuscate_word(w) for w in text.split(" "))。
func obfuscateSegment(text string) string {
	words := strings.Split(text, " ")
	for index, word := range words {
		words[index] = obfuscateWord(word)
	}
	return strings.Join(words, " ")
}

// createEncryptedFullGeminiPrompt 对应 create_encrypted_full_gemini_prompt：
// -encrypt-full 模式：在 <think> 区间或末尾注入混淆指令后再走加密转换。
func createEncryptedFullGeminiPrompt(ctx context.Context, chatMessages []map[string]any) (promptResult, error) {
	processedMessages := copyMessages(chatMessages)
	span := findObfuscationSpan(ctx, processedMessages)

	if span != nil {
		debugLog(ctx, fmt.Sprintf("开始混淆第 %d 至 %d 条消息", span.openIndex, span.closeIndex))
		for k := span.openIndex; k <= span.closeIndex; k++ {
			message := processedMessages[k]
			text, ok := message["content"].(string)
			if !ok {
				continue
			}
			start := 0
			if k == span.openIndex {
				start = span.openPos + span.openLen
			}
			endPos := len(text)
			if k == span.closeIndex {
				endPos = span.closePos
			}
			start, endPos = clampRange(start, endPos, len(text))
			obfuscated := obfuscateSegment(text[start:endPos])
			processedMessages[k] = map[string]any{
				"role":    core.GetString(message, "role"),
				"content": text[:start] + obfuscated + text[endPos:],
			}
			debugLog(ctx, fmt.Sprintf("第 %d 条消息已完成混淆", k))
		}

		targetMessage := processedMessages[span.openIndex]
		targetContent := core.GetString(targetMessage, "content")
		cut := span.openPos + span.openLen
		if cut > len(targetContent) {
			cut = len(targetContent)
		}
		processedMessages[span.openIndex] = map[string]any{
			"role":    core.GetString(targetMessage, "role"),
			"content": targetContent[:cut] + obfuscationPrompt + targetContent[cut:],
		}
		infoLog(ctx, fmt.Sprintf("已在第 %d 条消息中注入混淆提示词", span.openIndex))
	} else {
		infoLog(ctx, "未找到包含有效正文的完整标签对，使用备用提示词")
		lastUserOrSystem := -1
		for index, message := range processedMessages {
			role := core.GetString(message, "role")
			if role == "user" || role == "system" {
				lastUserOrSystem = index
			}
		}
		switch {
		case lastUserOrSystem != -1:
			insertAt := lastUserOrSystem + 1
			processedMessages = append(processedMessages, nil)
			copy(processedMessages[insertAt+1:], processedMessages[insertAt:])
			processedMessages[insertAt] = map[string]any{"role": "user", "content": obfuscationPrompt}
			infoLog(ctx, "已追加一条备用混淆提示词")
		case len(processedMessages) == 0:
			processedMessages = append(processedMessages, map[string]any{"role": "user", "content": obfuscationPrompt})
			infoLog(ctx, "消息列表为空，已添加备用混淆提示词")
		}
	}

	return createEncryptedGeminiPrompt(ctx, processedMessages)
}

// deobfuscateText 对应 deobfuscate_text：移除模型回复中的混淆字符，同时保护三反引号代码块。
func deobfuscateText(text string) string {
	if text == "" {
		return text
	}
	const placeholder = "___TRIPLE_BACKTICK_PLACEHOLDER___"
	text = strings.ReplaceAll(text, "```", placeholder)
	for _, token := range []string{"``", "♩", "`♡`", "♡", "` `", "`"} {
		text = strings.ReplaceAll(text, token, "")
	}
	return strings.ReplaceAll(text, placeholder, "```")
}
