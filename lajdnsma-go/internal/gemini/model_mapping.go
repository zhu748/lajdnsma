package gemini

// 对应 app/utils/model_mapping.py：模型别名选择（精确匹配优先，其次通配匹配），
// 以及 fnmatch.fnmatchcase 的等价实现（大小写敏感的 glob 匹配）。

import (
	"sort"
	"strings"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/fnmatch"
)

// SelectAliasModel 对应 select_alias_model：先返回精确别名目标，再返回第一个匹配的通配目标。
//
// 没有键序信息时按模式字符串排序取第一个匹配项（确定性，但与 Python 的
// 「JSON 声明顺序」可能不同）。需要严格对齐时用 SelectAliasModelOrdered。
func SelectAliasModel(model string, aliases map[string]any) string {
	return SelectAliasModelOrdered(model, aliases, nil)
}

// SelectAliasModelOrdered 按给定的键序遍历别名表，对应 Python 的 dict 插入序。
//
// order 里没有覆盖到的键会按字符串排序补在后面，因此部分保序也能工作。
func SelectAliasModelOrdered(model string, aliases map[string]any, order []string) string {
	if aliases == nil {
		return ""
	}
	if v, ok := aliases[model]; ok && pyTruthy(v) {
		return core.AsString(v)
	}

	patterns := orderedWildcardKeys(aliases, order)
	for _, pattern := range patterns {
		if FnmatchCase(model, pattern) {
			return core.AsString(aliases[pattern])
		}
	}
	return ""
}

// orderedWildcardKeys 返回别名表里含 "*" 的键：先按 order 的顺序，再补上
// order 未覆盖的键（按字符串排序，保证结果确定）。
func orderedWildcardKeys(aliases map[string]any, order []string) []string {
	out := make([]string, 0, len(aliases))
	seen := make(map[string]struct{}, len(aliases))
	for _, pattern := range order {
		if _, ok := aliases[pattern]; !ok {
			continue
		}
		if _, dup := seen[pattern]; dup {
			continue
		}
		seen[pattern] = struct{}{}
		if strings.Contains(pattern, "*") {
			out = append(out, pattern)
		}
	}
	rest := make([]string, 0, len(aliases))
	for pattern := range aliases {
		if _, dup := seen[pattern]; dup {
			continue
		}
		if strings.Contains(pattern, "*") {
			rest = append(rest, pattern)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// FnmatchCase 对应 fnmatch.fnmatchcase(name, pat)：大小写敏感，支持 * / ? / [...]（含 ! 取反与 a-z 区间）。
// 与 Python 一致：反斜杠不是转义符；未闭合的 "[" 按字面量处理；`^` 不是取反符（只有 `!` 是）。
//
// 实现复用 internal/fnmatch（与 User-Agent 白名单同一份移植），避免三份语义不一致的 glob 匹配器。
func FnmatchCase(name, pattern string) bool {
	return fnmatch.MatchCase(name, pattern)
}
