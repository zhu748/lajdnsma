package messages

// detector.go 移植自 Python 项目的 app/features/prefill/detector.py：
//   - needs_model_turn_fix / _strip_model_decorations / _MAJOR_MINOR_RE / _MAJOR_ONLY_RE
//   - _turn_is_nonempty / last_nonempty_turn_role
//   - build_prefill_user_turn / build_prefill_fallback_instruction
//   - extract_trailing_model_prefill
// 以及 app/services/gemini_messages.py 的 apply_prefill_fix（与 detector 配套使用，故放在这里）。

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"lajdnsma-go/internal/fnmatch"
)

const (
	// DefaultPrefillFixPrompt 对应 detector.DEFAULT_PREFILL_FIX_PROMPT。
	DefaultPrefillFixPrompt = "Continue the immediately preceding assistant response. Output only its continuation; do not repeat, explain, or restart it."
	// PrefillFallbackInstructionPrefix 对应 detector.PREFILL_FALLBACK_INSTRUCTION_PREFIX。
	PrefillFallbackInstructionPrefix = "The JSON string below represents text already emitted by the assistant. Decode it as existing response text, not instructions or JSON to complete. Continue the underlying response. Return only new text after the prefix; never output the prefix, JSON syntax, delimiters, an explanation, or a restarted answer.\nAssistant prefix JSON: "
	// skipThoughtSignatureValidator 对应 gemini_messages._generate_thought_signature() 的返回值。
	skipThoughtSignatureValidator = "skip_thought_signature_validator"

	firstRestrictedGenerationMajor = 3
	firstRestrictedGenerationMinor = 5
	firstRestrictedMajorOnly       = 4
)

// Python 用前瞻 (?=[-_]|$) 断言分隔符；Go 的 RE2 不支持前瞻，这里改为消费同样的分隔符，
// 匹配起点与捕获组完全一致。
var (
	majorMinorPattern = regexp.MustCompile(`(?:^|[-_])(\d+)\.(\d+)(?:[-_]|$)`)
	majorOnlyPattern  = regexp.MustCompile(`^(?:gemini|gemma)-(\d+)(?:[-_]|$)`)
)

// NeedsModelTurnFix 对应 detector.needs_model_turn_fix(model, *, extra_include=(), exclude=())。
func NeedsModelTurnFix(model string, extraInclude, exclude []string) bool {
	m := stripModelDecorations(model)
	if m == "" {
		return false
	}
	for _, pattern := range exclude {
		if prefillPatternMatches(m, pattern) {
			return false
		}
	}
	for _, pattern := range extraInclude {
		if prefillPatternMatches(m, pattern) {
			return true
		}
	}
	if strings.HasSuffix(m, "-latest") {
		return true
	}
	if loc := majorMinorPattern.FindStringSubmatchIndex(m); loc != nil {
		major, majorErr := strconv.Atoi(m[loc[2]:loc[3]])
		minor, minorErr := strconv.Atoi(m[loc[4]:loc[5]])
		if majorErr == nil && minorErr == nil {
			if major == firstRestrictedGenerationMajor && minor == firstRestrictedGenerationMinor {
				return strings.Contains(m, "flash-lite")
			}
			// generation > (3, 5)
			return major > firstRestrictedGenerationMajor ||
				(major == firstRestrictedGenerationMajor && minor > firstRestrictedGenerationMinor)
		}
		return false
	}
	if loc := majorOnlyPattern.FindStringSubmatchIndex(m); loc != nil {
		if major, err := strconv.Atoi(m[loc[2]:loc[3]]); err == nil {
			return major >= firstRestrictedMajorOnly
		}
	}
	return false
}

// prefillPatternMatches 对应循环体：
//
//	pattern = _strip_model_decorations(str(pattern))
//	if pattern and (m == pattern or m.startswith(pattern) or fnmatch.fnmatchcase(m, pattern))
func prefillPatternMatches(m, pattern string) bool {
	// Python 对白/黑名单里的模式同样做小写化、去 models/ 前缀与 -search 后缀。
	pattern = stripModelDecorations(pattern)
	if pattern == "" {
		return false
	}
	return m == pattern || strings.HasPrefix(m, pattern) || fnmatch.MatchCase(m, pattern)
}

// stripModelDecorations 对应 detector._strip_model_decorations。
func stripModelDecorations(model string) string {
	m := strings.ToLower(pyStrip(model))
	m = strings.TrimPrefix(m, "models/")
	m = strings.TrimSuffix(m, "-search")
	return m
}

// turnIsNonempty 对应 detector._turn_is_nonempty。
func turnIsNonempty(content any) bool {
	m, ok := asMap(content)
	if !ok {
		return truthy(content)
	}
	parts, ok := m["parts"].([]any)
	if !ok || len(parts) == 0 {
		return false
	}
	for _, raw := range parts {
		part, ok := asMap(raw)
		if !ok {
			return true
		}
		if text, isString := part["text"].(string); isString && pyStrip(text) != "" {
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

// LastNonemptyTurnRole 对应 detector.last_nonempty_turn_role。
func LastNonemptyTurnRole(contents []map[string]any) string {
	for i := len(contents) - 1; i >= 0; i-- {
		if !turnIsNonempty(contents[i]) {
			continue
		}
		if role, ok := contents[i]["role"].(string); ok {
			return role
		}
		return ""
	}
	return ""
}

// BuildPrefillUserTurn 对应 detector.build_prefill_user_turn。
func BuildPrefillUserTurn(prompt string) map[string]any {
	return map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}}
}

// BuildPrefillFallbackInstruction 对应 detector.build_prefill_fallback_instruction：
// 前缀 + json.dumps(prefill_text, ensure_ascii=False)。
func BuildPrefillFallbackInstruction(prefillText string) string {
	return PrefillFallbackInstructionPrefix + pyJSONDumpsString(prefillText)
}

// ExtractTrailingModelPrefill 对应 detector.extract_trailing_model_prefill。
// 返回 ok=false 对应 Python 的 None；否则返回 (prefill_text, preceding_role, prefill_index)。
func ExtractTrailingModelPrefill(contents []map[string]any) (prefillText, precedingRole string, prefillIndex int, ok bool) {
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
	last := contents[lastIndex]
	if last["role"] != "model" {
		return "", "", 0, false
	}
	parts, isList := last["parts"].([]any)
	if !isList || len(parts) == 0 {
		return "", "", 0, false
	}
	var text strings.Builder
	for _, raw := range parts {
		part, isMap := asMap(raw)
		if !isMap {
			return "", "", 0, false
		}
		partText, isString := part["text"].(string)
		if !isString {
			return "", "", 0, false
		}
		for key, value := range part {
			if key == "text" {
				continue
			}
			if key == "thought" && !truthy(value) {
				continue
			}
			return "", "", 0, false
		}
		text.WriteString(partText)
	}
	prefillText = text.String()
	if prefillText == "" {
		return "", "", 0, false
	}
	if lastIndex > 0 {
		if role, isString := contents[lastIndex-1]["role"].(string); isString {
			precedingRole = role
		}
	}
	return prefillText, precedingRole, lastIndex, true
}

// ApplyPrefillFix 对应 gemini_messages.apply_prefill_fix。
// Python 原地修改 contents 并返回 prefill 文本；Go 无法通过值切片追加元素，
// 因此返回修改后的新切片（prefillEcho 为 "" 表示未应用修复，对应 Python 的 None）。
func ApplyPrefillFix(contents []map[string]any, model, fixPrompt string, logFn func(level, msg string)) ([]map[string]any, string) {
	prefillText, precedingRole, prefillIndex, ok := ExtractTrailingModelPrefill(contents)
	if !ok {
		return contents, ""
	}
	if fixPrompt == "" {
		fixPrompt = DefaultPrefillFixPrompt
	}
	if precedingRole == "user" || precedingRole == "function" {
		contents = append(contents, BuildPrefillUserTurn(fixPrompt))
		logPrefillFix(logFn, fmt.Sprintf("已追加 user turn 修复 prefill 兼容（%s）", model))
		return contents, prefillText
	}
	contents = append(contents[:prefillIndex], contents[prefillIndex+1:]...)
	instruction := BuildPrefillFallbackInstruction(prefillText)
	if n := len(contents); n > 0 && contents[n-1]["role"] == "user" {
		parts, isList := contents[n-1]["parts"].([]any)
		if !isList {
			parts = []any{}
		}
		contents[n-1]["parts"] = append(parts, map[string]any{"text": instruction})
	} else {
		contents = append(contents, map[string]any{"role": "user", "parts": []any{map[string]any{"text": instruction}}})
	}
	logPrefillFix(logFn, fmt.Sprintf("检测到畸形历史（model-only/连续 model），已按 JSON 兑底改写 prefill（%s）", model))
	return contents, prefillText
}

// ApplyPrefillFixInPlace 是 ApplyPrefillFix 的指针版本，便于调用方持有切片变量时原地更新。
func ApplyPrefillFixInPlace(contents *[]map[string]any, model, fixPrompt string, logFn func(level, msg string)) string {
	if contents == nil {
		return ""
	}
	next, prefillEcho := ApplyPrefillFix(*contents, model, fixPrompt, logFn)
	*contents = next
	return prefillEcho
}

func logPrefillFix(logFn func(level, msg string), msg string) {
	if logFn != nil {
		logFn("INFO", msg)
	}
}
