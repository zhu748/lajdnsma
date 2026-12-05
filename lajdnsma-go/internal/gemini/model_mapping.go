package gemini

// 对应 app/utils/model_mapping.py：模型别名选择（精确匹配优先，其次通配匹配），
// 以及 fnmatch.fnmatchcase 的等价实现（大小写敏感的 glob 匹配）。

import (
	"sort"
	"strings"

	"lajdnsma-go/internal/core"
)

// SelectAliasModel 对应 select_alias_model：先返回精确别名目标，再返回第一个匹配的通配目标。
//
// 与 Python 的差异：Python 按 JSON 写入顺序遍历 aliases 取「第一个」匹配的通配项；Go 的 map 无序，
// 这里按模式字符串排序后取第一个匹配项。只有当多个互相重叠的通配模式同时命中且目标不同时结果才可能不同。
func SelectAliasModel(model string, aliases map[string]any) string {
	if aliases == nil {
		return ""
	}
	if v, ok := aliases[model]; ok && pyTruthy(v) {
		return core.AsString(v)
	}

	patterns := make([]string, 0, len(aliases))
	for pattern := range aliases {
		if strings.Contains(pattern, "*") {
			patterns = append(patterns, pattern)
		}
	}
	sort.Strings(patterns)
	for _, pattern := range patterns {
		if FnmatchCase(model, pattern) {
			return core.AsString(aliases[pattern])
		}
	}
	return ""
}

// FnmatchCase 对应 fnmatch.fnmatchcase(name, pat)：大小写敏感，支持 * / ? / [...]（含 ! 取反与 a-z 区间）。
// 与 Python 一致：反斜杠不是转义符；未闭合的 "[" 按字面量处理。
func FnmatchCase(name, pattern string) bool {
	n, p := []rune(name), []rune(pattern)
	ni, pi := 0, 0
	starPat, starName := -1, -1
	for ni < len(n) {
		matched := false
		if pi < len(p) {
			switch p[pi] {
			case '?':
				ni++
				pi++
				matched = true
			case '*':
				starPat, starName = pi, ni
				pi++
				matched = true
			case '[':
				if end := classEnd(p, pi); end > 0 {
					if matchClass(p[pi+1:end], n[ni]) {
						ni++
						pi = end + 1
						matched = true
					}
				} else if n[ni] == '[' {
					ni++
					pi++
					matched = true
				}
			default:
				if p[pi] == n[ni] {
					ni++
					pi++
					matched = true
				}
			}
		}
		if matched {
			continue
		}
		if starPat >= 0 {
			// 回溯：让最近的 * 多吞一个字符。
			starName++
			ni = starName
			pi = starPat + 1
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// classEnd 返回以 start 处 "[" 开始的字符类结束下标（"]" 的位置）；未闭合返回 -1。
func classEnd(p []rune, start int) int {
	j := start + 1
	if j < len(p) && p[j] == '!' {
		j++
	}
	if j < len(p) && p[j] == ']' {
		j++
	}
	for j < len(p) && p[j] != ']' {
		j++
	}
	if j >= len(p) {
		return -1
	}
	return j
}

// matchClass 判断字符类主体（不含方括号）是否匹配 c。
func matchClass(body []rune, c rune) bool {
	negate := false
	if len(body) > 0 && (body[0] == '!' || body[0] == '^') {
		negate = true
		body = body[1:]
	}
	matched := false
	for k := 0; k < len(body); k++ {
		switch {
		case k+2 < len(body) && body[k+1] == '-':
			if body[k] <= c && c <= body[k+2] {
				matched = true
			}
			k += 2
		case body[k] == c:
			matched = true
		}
	}
	return matched != negate
}
