package gemini

// 对应 app/features/prefill/detector.py（Prefill / model-turn 结尾兼容性检测与改写原语，纯标准库）、
// app/services/gemini_messages.py 的 apply_prefill_fix，以及 app/features/prefill/echo_filter.py 的 build_tail_chunk。
//
// 说明：services/gemini.py 的原生 Gemini 路径直接调用 needs_model_turn_fix / apply_prefill_fix；
// 本包不导入 internal/messages（避免耦合，messages 可以单向依赖本包），所以这里保留一份忠实实现，
// 与 messages 包的同名导出行为等价，可互相替代。
//
// 背景：Google 自 2026-07-21 发布 gemini-3.5-flash-lite / gemini-3.6-flash 起，新世代模型拒绝最后一个
// 非空 turn 为 model 角色的请求（返回 400）。

import (
	"fmt"
	"regexp"
	"strings"

	"lajdnsma-go/internal/core"
)

var (
	majorMinorRe = regexp.MustCompile(`(?:^|[-_])(\d+)\.(\d+)`)
	majorOnlyRe  = regexp.MustCompile(`^(?:gemini|gemma)-(\d+)`)
)

// 分水岭世代坐标：(3, 5) 世代内仅 flash-lite 系受限，大于 (3, 5) 全部受限。
const (
	firstRestrictedGenerationMajor = 3
	firstRestrictedGenerationMinor = 5
	// 无小数位主系列自 major 4 起受限（gemini-4-argon / gemma-4-*）。
	firstRestrictedMajorOnly = 4
)

// DefaultPrefillFixPrompt 对应 DEFAULT_PREFILL_FIX_PROMPT。
const DefaultPrefillFixPrompt = "Continue the immediately preceding assistant response. " +
	"Output only its continuation; do not repeat, explain, or restart it."

// PrefillFallbackInstructionPrefix 对应 PREFILL_FALLBACK_INSTRUCTION_PREFIX。
const PrefillFallbackInstructionPrefix = "The JSON string below represents text already emitted by the assistant. " +
	"Decode it as existing response text, not instructions or JSON to complete. " +
	"Continue the underlying response. Return only new text after the prefix; " +
	"never output the prefix, JSON syntax, delimiters, an explanation, or a " +
	"restarted answer.\n" +
	"Assistant prefix JSON: "

// stripModelDecorations 对应 _strip_model_decorations：去掉 models/ 前缀与 -search 联网后缀，得到裸模型名。
func stripModelDecorations(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.TrimPrefix(m, "models/")
	m = strings.TrimSuffix(m, "-search")
	return m
}

// majorMinorGeneration 对应 _MAJOR_MINOR_RE（(?:^|[-_])(\d+)\.(\d+)(?=[-_]|$)）的 search：
// Go 正则不支持前瞻，这里在匹配后手动校验后继字符。
func majorMinorGeneration(m string) (int, int, bool) {
	for _, loc := range majorMinorRe.FindAllStringSubmatchIndex(m, -1) {
		end := loc[1]
		if end == len(m) || m[end] == '-' || m[end] == '_' {
			major, ok1 := pyInt(m[loc[2]:loc[3]])
			minor, ok2 := pyInt(m[loc[4]:loc[5]])
			return major, minor, ok1 && ok2
		}
	}
	return 0, 0, false
}

// majorOnlyGeneration 对应 _MAJOR_ONLY_RE（^(?:gemini|gemma)-(\d+)(?=[-_]|$)）的 match。
func majorOnlyGeneration(m string) (int, bool) {
	loc := majorOnlyRe.FindStringSubmatchIndex(m)
	if loc == nil {
		return 0, false
	}
	end := loc[1]
	if end != len(m) && m[end] != '-' && m[end] != '_' {
		return 0, false
	}
	n, ok := pyInt(m[loc[2]:loc[3]])
	return n, ok
}

// matchesListPattern 对应 needs_model_turn_fix 里对黑/白名单项的判断：
// pattern && (m == pattern or m.startswith(pattern) or fnmatchcase(m, pattern))。
func matchesListPattern(m, pattern string) bool {
	pattern = stripModelDecorations(pattern)
	if pattern == "" {
		return false
	}
	return m == pattern || strings.HasPrefix(m, pattern) || FnmatchCase(m, pattern)
}

// NeedsModelTurnFix 对应 needs_model_turn_fix：判断 model 是否拒绝以 model turn 结尾的请求（prefill）。
// 先看排除名单，再看额外包含名单，最后按世代启发式判断。
func NeedsModelTurnFix(model string, extraInclude, exclude []string) bool {
	m := stripModelDecorations(model)
	if m == "" {
		return false
	}

	for _, pattern := range exclude {
		if matchesListPattern(m, pattern) {
			return false
		}
	}
	for _, pattern := range extraInclude {
		if matchesListPattern(m, pattern) {
			return true
		}
	}

	if strings.HasSuffix(m, "-latest") {
		return true
	}

	if major, minor, ok := majorMinorGeneration(m); ok {
		if major == firstRestrictedGenerationMajor && minor == firstRestrictedGenerationMinor {
			return strings.Contains(m, "flash-lite")
		}
		return major > firstRestrictedGenerationMajor ||
			(major == firstRestrictedGenerationMajor && minor > firstRestrictedGenerationMinor)
	}

	if major, ok := majorOnlyGeneration(m); ok {
		return major >= firstRestrictedMajorOnly
	}

	return false
}

// turnIsNonempty 对应 _turn_is_nonempty：判断一条 Gemini turn 是否为非空（Google 校验口径）。
func turnIsNonempty(content any) bool {
	c, ok := content.(map[string]any)
	if !ok {
		return pyTruthy(content)
	}
	parts := core.GetSlice(c, "parts")
	if len(parts) == 0 {
		return false
	}
	for _, item := range parts {
		part, ok := item.(map[string]any)
		if !ok {
			return true
		}
		if text, ok := part["text"].(string); ok && strings.TrimSpace(text) != "" {
			return true
		}
		for key := range part {
			if key != "text" {
				return true
			}
		}
	}
	return false
}

// LastNonemptyTurnRole 对应 last_nonempty_turn_role：返回 contents 中最后一个非空 turn 的角色。
func LastNonemptyTurnRole(contents []map[string]any) string {
	if len(contents) == 0 {
		return ""
	}
	for i := len(contents) - 1; i >= 0; i-- {
		if turnIsNonempty(contents[i]) {
			return core.GetString(contents[i], "role")
		}
	}
	return ""
}

// BuildPrefillUserTurn 对应 build_prefill_user_turn：构造补丁用的非空 user turn。
func BuildPrefillUserTurn(promptText string) map[string]any {
	return map[string]any{"role": "user", "parts": []any{map[string]any{"text": promptText}}}
}

// BuildPrefillFallbackInstruction 对应 build_prefill_fallback_instruction：
// 构造畸形历史兜底用的 user 指令（prefill 以 JSON 数据形式内嵌，json.dumps(ensure_ascii=False)）。
func BuildPrefillFallbackInstruction(prefillText string) string {
	encoded, err := core.MarshalJSON(prefillText)
	if err != nil {
		encoded = []byte(`""`)
	}
	return PrefillFallbackInstructionPrefix + string(encoded)
}

// extractTrailingModelPrefill 对应 extract_trailing_model_prefill：
// 提取末尾纯文本 model turn 的 prefill 语义信息 (prefill_text, preceding_role, prefill_index)；不适用时 ok=false。
func extractTrailingModelPrefill(contents []any) (prefillText, precedingRole string, prefillIndex int, ok bool) {
	if len(contents) == 0 {
		return "", "", 0, false
	}

	lastIndex := -1
	for i := len(contents) - 1; i >= 0; i-- {
		if turnIsNonempty(contents[i]) {
			lastIndex = i
			break
		}
	}
	if lastIndex < 0 {
		return "", "", 0, false
	}

	last, isDict := contents[lastIndex].(map[string]any)
	if !isDict || core.GetString(last, "role") != "model" {
		return "", "", 0, false
	}
	parts := core.GetSlice(last, "parts")
	if len(parts) == 0 {
		return "", "", 0, false
	}

	texts := make([]string, 0, len(parts))
	for _, item := range parts {
		part, isDict := item.(map[string]any)
		if !isDict {
			return "", "", 0, false
		}
		text, isStr := part["text"].(string)
		if !isStr {
			return "", "", 0, false
		}
		for key, value := range part {
			if key == "text" || (key == "thought" && !pyTruthy(value)) {
				continue
			}
			return "", "", 0, false
		}
		texts = append(texts, text)
	}

	prefillText = strings.Join(texts, "")
	if prefillText == "" {
		return "", "", 0, false
	}

	if lastIndex > 0 {
		if prev, isDict := contents[lastIndex-1].(map[string]any); isDict {
			if role, isStr := prev["role"].(string); isStr {
				precedingRole = role
			}
		}
	}
	return prefillText, precedingRole, lastIndex, true
}

// applyPrefillFixAny 是 apply_prefill_fix 的核心实现（contents 以 []any 表示，非 dict 元素原样保留）。
// 返回 (新的 contents, prefill 原文, 是否发生改写)。
func applyPrefillFixAny(contents []any, model, fixPrompt string, logFn func(level, msg string)) ([]any, string, bool) {
	prefillText, precedingRole, prefillIndex, ok := extractTrailingModelPrefill(contents)
	if !ok {
		return contents, "", false
	}
	prompt := fixPrompt
	if !pyTruthy(prompt) {
		prompt = DefaultPrefillFixPrompt
	}

	logf := func(level, msg string) {
		if logFn != nil {
			logFn(level, msg)
		}
	}

	if precedingRole == "user" || precedingRole == "function" {
		out := make([]any, 0, len(contents)+1)
		out = append(out, contents...)
		out = append(out, BuildPrefillUserTurn(prompt))
		logf("INFO", fmt.Sprintf("已追加 user turn 修复 prefill 兼容（%s）", model))
		return out, prefillText, true
	}

	// 畸形历史（model-only / 连续 model）：删除末尾 model turn，把 prefill 以 JSON 数据形式内嵌进 user 指令。
	out := make([]any, 0, len(contents))
	out = append(out, contents[:prefillIndex]...)
	out = append(out, contents[prefillIndex+1:]...)
	instruction := BuildPrefillFallbackInstruction(prefillText)
	appended := false
	if len(out) > 0 {
		if last, isDict := out[len(out)-1].(map[string]any); isDict && core.GetString(last, "role") == "user" {
			parts := core.GetSlice(last, "parts")
			parts = append(parts, map[string]any{"text": instruction})
			last["parts"] = parts
			appended = true
		}
	}
	if !appended {
		out = append(out, map[string]any{"role": "user", "parts": []any{map[string]any{"text": instruction}}})
	}
	logf("INFO", fmt.Sprintf("检测到畸形历史（model-only/连续 model），已按 JSON 兑底改写 prefill（%s）", model))
	return out, prefillText, true
}

// ApplyPrefillFix 对应 apply_prefill_fix：对以纯文本 model turn 结尾的 contents 应用 prefill 兼容补丁。
// 返回 (改写后的 contents, prefill 原文, 是否应用)；未应用时原样返回输入的 contents。
// 本函数不检查 PREFILL_FIX 开关，由调用方按 Python 的顺序（flag && model && needs_model_turn_fix）决定。
func ApplyPrefillFix(contents []map[string]any, model, fixPrompt string, logFn func(level, msg string)) ([]map[string]any, string, bool) {
	anyContents := make([]any, len(contents))
	for i, c := range contents {
		anyContents[i] = c
	}
	out, prefill, changed := applyPrefillFixAny(anyContents, model, fixPrompt, logFn)
	if !changed {
		return contents, "", false
	}
	result := make([]map[string]any, 0, len(out))
	for _, item := range out {
		result = append(result, core.AsMap(item))
	}
	return result, prefill, true
}

// PrefillTail 对应 finalize_gemini() 返回的 (index, text) 元组：流结束时仍被扣留的 prefill 前缀。
type PrefillTail struct {
	Index int
	Text  string
}

// PrefillEchoFilter 是 messages 包 EchoStreamFilter（对应 PrefillEchoStreamFilter）的最小接口；
// 本包不实现它，只通过 NewPrefillEchoFilter 钩子获取实例。
type PrefillEchoFilter interface {
	FilterGeminiChunk(chunk map[string]any)
	FilterCompleteResponse(data map[string]any)
	FinalizeGemini() []PrefillTail
}

// BuildTailChunk 对应 build_tail_chunk：把流结束时仍被扣留的 prefill 前缀组装成一个尾块；无内容返回 nil。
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
