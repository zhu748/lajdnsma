// Package fnmatch 复刻 Python 3.12 的 fnmatch.fnmatchcase（Lib/fnmatch.py translate）。
//
// 对应 Python 侧的两处调用：
//   - app/api/route_runtime.py:48   User-Agent 白名单（WHITELIST_USER_AGENT）
//   - app/utils/model_mapping.py:32 模型别名匹配（ALIAS_MODELS 里含 * 的模式）
//
// 为什么单独成包：这两处原先各有一份实现，语义并不一致（一份把 `^` 当成取反、
// 用贪婪 `.*` 回溯匹配），而 Python 只有 `!` 取反、且用原子组禁止回溯。
// 合并成一份既消除重复，也保证白名单这种“安全判定”路径的语义准确。
package fnmatch

import (
	"regexp"
	"strings"
	"sync"
)

var cache sync.Map // pattern string → *regexp.Regexp

const (
	star       = "\x00*"
	neverMatch = `[^\x00-\x{10FFFF}]` // 对应 Python 的 (?!)；RE2 不支持空前瞻
)

var setOps = regexp.MustCompile(`([&~|])`)

// MatchCase 对应 fnmatch.fnmatchcase(name, pat)（区分大小写，不做 normcase）。
func MatchCase(name, pattern string) bool {
	return regexpFor(pattern).MatchString(name)
}

func regexpFor(pattern string) *regexp.Regexp {
	if compiled, ok := cache.Load(pattern); ok {
		return compiled.(*regexp.Regexp)
	}
	// pattern 来自配置，非法正则不应让进程崩溃：失败时退化为永不匹配。
	compiled, err := regexp.Compile(Translate(pattern))
	if err != nil {
		compiled = regexp.MustCompile(`[^\x00-\x{10FFFF}]`)
	}
	cache.Store(pattern, compiled)
	return compiled
}

// Translate 对应 fnmatch.translate。Python 用原子组 (?>.*?fixed) 禁止回溯，
// RE2 不支持原子组；由于每个片段之后的匹配都从当前位置向后独立搜索，
// 普通 .*? 与之等价。
func Translate(pat string) string {
	var res []string
	i, n := 0, len(pat)
	for i < n {
		c := pat[i]
		i++
		switch c {
		case '*':
			// 连续的 * 合并为一个
			if len(res) == 0 || res[len(res)-1] != star {
				res = append(res, star)
			}
		case '?':
			res = append(res, ".")
		case '[':
			j := i
			if j < n && pat[j] == '!' {
				j++
			}
			if j < n && pat[j] == ']' {
				j++
			}
			for j < n && pat[j] != ']' {
				j++
			}
			if j >= n {
				res = append(res, `\[`)
				continue
			}
			stuff := pat[i:j]
			if !strings.Contains(stuff, "-") {
				stuff = strings.ReplaceAll(stuff, `\`, `\\`)
			} else {
				chunks := []string{}
				k := i + 1
				if pat[i] == '!' {
					k = i + 2
				}
				for k < j {
					rel := strings.Index(pat[k:j], "-")
					if rel < 0 {
						break
					}
					k += rel
					chunks = append(chunks, pat[i:k])
					i = k + 1
					k = k + 3
				}
				if chunk := pat[i:j]; chunk != "" {
					chunks = append(chunks, chunk)
				} else if len(chunks) > 0 {
					chunks[len(chunks)-1] += "-"
				}
				// 删除空区间（在正则里非法）
				for k := len(chunks) - 1; k > 0; k-- {
					prev, cur := chunks[k-1], chunks[k]
					if prev == "" || cur == "" {
						continue
					}
					if prev[len(prev)-1] > cur[0] {
						chunks[k-1] = prev[:len(prev)-1] + cur[1:]
						chunks = append(chunks[:k], chunks[k+1:]...)
					}
				}
				escaped := make([]string, 0, len(chunks))
				for _, s := range chunks {
					escaped = append(escaped, strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), "-", `\-`))
				}
				stuff = strings.Join(escaped, "-")
			}
			stuff = setOps.ReplaceAllString(stuff, `\$1`)
			i = j + 1
			switch {
			case stuff == "":
				res = append(res, neverMatch)
			case stuff == "!":
				res = append(res, ".")
			default:
				if stuff[0] == '!' {
					stuff = "^" + stuff[1:]
				} else if stuff[0] == '^' || stuff[0] == '[' {
					stuff = `\` + stuff
				}
				res = append(res, "["+stuff+"]")
			}
		default:
			res = append(res, regexp.QuoteMeta(string(c)))
		}
	}

	// 处理 *：开头固定片段原样输出；"* 固定 * 固定 …" 逐段展开。
	var out []string
	i, n = 0, len(res)
	for i < n && res[i] != star {
		out = append(out, res[i])
		i++
	}
	for i < n {
		i++ // 跳过 *
		if i == n {
			out = append(out, ".*")
			break
		}
		var fixed []string
		for i < n && res[i] != star {
			fixed = append(fixed, res[i])
			i++
		}
		joined := strings.Join(fixed, "")
		if i == n {
			out = append(out, ".*", joined)
		} else {
			out = append(out, ".*?", joined)
		}
	}
	// Python 的调用方是 re.match（锚定开头），Go 的 MatchString 是“任意位置搜索”，
	// 因此必须显式补上 \A 起始锚，否则 "abc" 会匹配 "xabc"。
	return `\A(?s:` + strings.Join(out, "") + `)\z`
}
