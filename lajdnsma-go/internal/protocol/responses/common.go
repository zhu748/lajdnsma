// Package responses 对应 Python 侧 app/utils/responses_requests.py 与 responses_stream.py：
// OpenAI Responses API 的入站请求转换（→ ChatCompletionRequest）、SSE 流编码器
// （openai_stream_to_responses_stream）以及非流式响应对象构造。
//
// 共享的协议底座（protocol_common.py / protocol_validation.py / response.py /
// protocol_nonstream.py）由 internal/protocol/openai 提供，本包只做 Responses 特有的适配。
package responses

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/logging"
)

// AvailableModels 返回可用 Gemini 模型列表（对应 GeminiClient.AVAILABLE_MODELS）。
// Python 在启动时由 main.py 用首个有效密钥加载（失败则保持空列表），internal/gemini
// 尚未提供该列表，因此由编排层在启动时注入；nil（默认）等价于 Python 的空列表。
var AvailableModels func() []string

func availableModels() []string {
	if AvailableModels == nil {
		return nil
	}
	return AvailableModels()
}

// ResolveModelAlias 对应 protocol_handlers._resolve_responses_model_alias →
// _map_to_available_model(request, "RESPONSES_MODEL_ALIASES", "RESPONSES_DEFAULT_MODEL",
// "Responses 模型已映射到 Gemini 模型")：把 OpenAI / Codex 的模型名映射到可用的 Gemini 模型。
// 返回映射后的模型名；无法映射时原样返回。
func ResolveModelAlias(ctx context.Context, model string) string {
	settings := config.Get()
	if settings.EnableVertex {
		// Vertex 模式：先查别名；模型名本身不是 gemini-* 时才回落到默认模型。
		mapped := selectAliasModel(model, settings.ResponsesModelAliases)
		if mapped == "" && !strings.HasPrefix(baseModelName(model), "gemini-") {
			mapped = settings.ResponsesDefaultModel
		}
		if mapped != "" {
			return mapped
		}
		return model
	}

	available := availableModels()
	if containsString(available, model) {
		return model
	}
	fallback := selectAliasModel(model, settings.ResponsesModelAliases)
	if fallback != "" && !containsString(available, fallback) {
		fallback = ""
	}
	if fallback == "" {
		fallback = settings.ResponsesDefaultModel
	}
	if fallback != "" && !containsString(available, fallback) {
		fallback = ""
	}
	if fallback == "" {
		// 白名单为空表示不限制，否则取第一个在白名单内的可用模型。
		for _, candidate := range available {
			if len(settings.WhitelistModels) == 0 || containsString(settings.WhitelistModels, candidate) {
				fallback = candidate
				break
			}
		}
	}
	if fallback != "" {
		logging.Infof(ctx, "Responses 模型已映射到 Gemini 模型", "model", model, "mapped_model", fallback)
		return fallback
	}
	return model
}

// selectAliasModel 对应 app/utils/model_mapping.select_alias_model：先取精确别名，
// 再取第一个带 * 通配且 fnmatchcase 命中的别名目标。
// Python 按字典插入顺序遍历；Go 的 map 无序，这里按模式名排序以保证结果确定
// （只有多个通配模式同时命中同一模型时才会与 Python 的“第一个”不同）。
func selectAliasModel(model string, aliases map[string]any) string {
	if exact, ok := aliases[model]; ok && pyTruthy(exact) {
		return asString(exact)
	}
	patterns := make([]string, 0, len(aliases))
	for pattern := range aliases {
		if strings.Contains(pattern, "*") {
			patterns = append(patterns, pattern)
		}
	}
	// Go 的 map 没有插入顺序：按“字面前缀越长越优先”排序，等价于更具体的通配优先。
	sort.Slice(patterns, func(i, j int) bool {
		li, lj := literalPrefixLen(patterns[i]), literalPrefixLen(patterns[j])
		if li != lj {
			return li > lj
		}
		return patterns[i] < patterns[j]
	})
	for _, pattern := range patterns {
		if fnmatchCase(model, pattern) {
			return asString(aliases[pattern])
		}
	}
	return ""
}

// literalPrefixLen 返回通配符之前（含 '?' 之前）的字面长度。
func literalPrefixLen(pattern string) int {
	n := 0
	for _, r := range pattern {
		if r == '*' || r == '?' || r == '[' {
			break
		}
		n++
	}
	return n
}

// baseModelName 对应 app/vertex/model_names.parse_model_request(model).base_model_name：
// 先剥离 "[EXPRESS] " / "[PAY]" 前缀，再剥离至多一个已知后缀。
func baseModelName(model string) string {
	const (
		openAIDirectSuffix = "-openai"
		experimentalMarker = "-exp-"
		payPrefix          = "[PAY]"
		expressPrefix      = "[EXPRESS] "
	)
	// -openai 仅在组合了 [PAY] 前缀或实验标记时才视为可剥离后缀。
	isOpenAIDirect := false
	if strings.HasSuffix(model, openAIDirectSuffix) {
		head := model[:len(model)-len(openAIDirectSuffix)]
		isOpenAIDirect = strings.HasPrefix(head, payPrefix) || strings.Contains(head, experimentalMarker)
	}

	base := model
	if strings.HasPrefix(base, expressPrefix) {
		base = base[len(expressPrefix):]
	}
	if strings.HasPrefix(base, payPrefix) {
		base = base[len(payPrefix):]
	}

	switch {
	case isOpenAIDirect:
		base = strings.TrimSuffix(base, openAIDirectSuffix)
	case strings.HasSuffix(base, "-auto"):
		base = strings.TrimSuffix(base, "-auto")
	case strings.HasSuffix(base, "-search"):
		base = strings.TrimSuffix(base, "-search")
	case strings.HasSuffix(base, "-encrypt-full"):
		base = strings.TrimSuffix(base, "-encrypt-full")
	case strings.HasSuffix(base, "-encrypt"):
		base = strings.TrimSuffix(base, "-encrypt")
	case strings.HasSuffix(base, "-nothinking"):
		base = strings.TrimSuffix(base, "-nothinking")
	case strings.HasSuffix(base, "-max"):
		base = strings.TrimSuffix(base, "-max")
	}
	return base
}

// fnmatchCase 对应 fnmatch.fnmatchcase(name, pat)：区分大小写的 shell 通配匹配
// （* / ? / [...]，与 Python 一致只做整串匹配）。
func fnmatchCase(name, pattern string) bool {
	translated, err := fnmatchTranslate(pattern)
	if err != nil {
		// Python 对非法模式会抛 re.error；这里降级为字面量比较（不会误匹配）。
		return name == pattern
	}
	return translated.MatchString(name)
}

// fnmatchTranslate 对应 fnmatch.translate：把 shell 通配模式编译成正则。
func fnmatchTranslate(pattern string) (*regexp.Regexp, error) {
	runes := []rune(pattern)
	n := len(runes)
	var b strings.Builder
	b.WriteString(`(?s)^`) // (?s) 等价于 Python 对带字符类的模式启用 DOTALL
	star := false
	for i := 0; i < n; i++ {
		c := runes[i]
		switch c {
		case '*':
			star = true // 连续的 * 合并为一个
			continue
		case '?':
			flushStar(&b, &star)
			b.WriteString(".")
		case '[':
			j := i + 1
			if j < n && runes[j] == '!' {
				j++
			}
			if j < n && runes[j] == ']' {
				j++
			}
			for j < n && runes[j] != ']' {
				j++
			}
			if j >= n {
				flushStar(&b, &star)
				b.WriteString(`\[`) // 未闭合的 [ 按字面量处理
				continue
			}
			flushStar(&b, &star)
			stuff := string(runes[i+1 : j])
			stuff = strings.ReplaceAll(stuff, `\`, `\\`)
			if strings.HasPrefix(stuff, "!") {
				stuff = "^" + stuff[1:]
			} else if strings.HasPrefix(stuff, "^") {
				stuff = `\^`
			}
			stuff = escapeClassSpecials(stuff)
			b.WriteString("[" + stuff + "]")
			i = j
		default:
			flushStar(&b, &star)
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	flushStar(&b, &star)
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func flushStar(b *strings.Builder, star *bool) {
	if *star {
		b.WriteString(".*")
		*star = false
	}
}

// escapeClassSpecials 对应 re.sub(r'([&~|])', r'\\\1', stuff)：字符类内的 & ~ | 转义。
func escapeClassSpecials(stuff string) string {
	return strings.NewReplacer("&", `\&`, "~", `\~`, "|", `\|`).Replace(stuff)
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// pyTruthy 对应 Python 的真值判断（None / False / 0 / "" / [] / {} 为假）。
func pyTruthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

// asString 读取字符串值；非字符串返回空串（Python 侧会原样传递并在校验时报错，
// Go 的 Model 字段为 string，这里等价于“别名目标无效”）。
func asString(v any) string {
	s, _ := v.(string)
	return s
}

// pyOr 对应 Python 的 `a or b`。
func pyOr(a, b any) any {
	if pyTruthy(a) {
		return a
	}
	return b
}
