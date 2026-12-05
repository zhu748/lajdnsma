package messages

// 本文件只放置"复刻 Python 语义"的小工具（真值判断、dict 复制、str()/repr()、list.insert），
// 供包内各移植函数使用，不对应任何单一 Python 源文件。

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// truthy 复刻 Python 的 bool()：None/False/0/空串/空列表/空字典为假，其余为真。
func truthy(v any) bool {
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
	case int64:
		return t != 0
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	case json.Number:
		f, err := t.Float64()
		return err == nil && f != 0
	}
	return true
}

// pyStrip 复刻 str.strip()：Python 的空白集合比 unicode.IsSpace 多 U+001C–U+001F。
func pyStrip(s string) string {
	return strings.TrimFunc(s, isPySpace)
}

func isPySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// asMap 对应 isinstance(value, dict)（typed nil map 也算 dict，与 Python 的 {} 一致）。
func asMap(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

// cloneMapShallow 对应 dict(source)：浅拷贝。
func cloneMapShallow(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src)+2)
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// insertTurn 复刻 list.insert(i, x) 的下标语义（负数自尾部起、越界两端夹紧）。
func insertTurn(history []map[string]any, index int, turn map[string]any) []map[string]any {
	n := len(history)
	if index < 0 {
		index += n
		if index < 0 {
			index = 0
		}
	}
	if index > n {
		index = n
	}
	history = append(history, nil)
	copy(history[index+1:], history[index:])
	history[index] = turn
	return history
}

// runeStart 返回 s 中第 n 个码点的字节偏移（超出长度时取 len(s)）。
func runeStart(s string, n int) int {
	for i := range s {
		if n == 0 {
			return i
		}
		n--
	}
	return len(s)
}

// countRunes 对应 len(str)（按码点计数）。
func countRunes(s string) int { return utf8.RuneCountInString(s) }

// commonPrefixLength 对应 echo_filter._common_prefix_length，按码点比较；
// 同时返回该公共前缀在 left 中的字节长度。
func commonPrefixLength(left, right string) (runes int, bytes int) {
	for len(left) > 0 && len(right) > 0 {
		rl, sl := utf8.DecodeRuneInString(left)
		rr, sr := utf8.DecodeRuneInString(right)
		if rl != rr || sl != sr {
			break
		}
		runes++
		bytes += sl
		left = left[sl:]
		right = right[sr:]
	}
	return runes, bytes
}

// ---- str() / repr()（仅用于错误文案里内嵌的值） ----

// pyStr 对应 f"{value}"：str 本身原样输出，其余类型与 repr 相同。
func pyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return pyRepr(v)
}

// pyRepr 近似 Python 的 repr()：支持 JSON 解码后的通用结构（dict 键按字典序，Python 为插入序）。
func pyRepr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case bool:
		if t {
			return "True"
		}
		return "False"
	case string:
		return pyReprString(t)
	case float64:
		return pyReprNumber(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case json.Number:
		return t.String()
	case []any:
		var sb strings.Builder
		sb.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(pyRepr(item))
		}
		sb.WriteByte(']')
		return sb.String()
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var sb strings.Builder
		sb.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				sb.WriteString(", ")
			}
			sb.WriteString(pyReprString(k))
			sb.WriteString(": ")
			sb.WriteString(pyRepr(t[k]))
		}
		sb.WriteByte('}')
		return sb.String()
	}
	return fmt.Sprintf("%v", v)
}

// pyReprNumber 近似 repr(float)/repr(int)：整数值按 int 输出（JSON 整数在 Go 侧也是 float64），其余按 Python 最短往返格式。
func pyReprNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case f == math.Trunc(f) && math.Abs(f) < 1e16:
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	mant, exp := splitExponent(strconv.FormatFloat(f, 'e', -1, 64))
	if exp >= -4 && exp < 16 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return mant + "e" + formatExponent(exp)
}

func splitExponent(s string) (mant string, exp int) {
	if i := strings.IndexByte(s, 'e'); i >= 0 {
		exp, _ = strconv.Atoi(s[i+1:])
		return s[:i], exp
	}
	return s, 0
}

func formatExponent(exp int) string {
	sign := "+"
	if exp < 0 {
		sign = "-"
		exp = -exp
	}
	digits := strconv.Itoa(exp)
	for len(digits) < 2 {
		digits = "0" + digits
	}
	return sign + digits
}

// pyJSONDumpsString 对应 json.dumps(s, ensure_ascii=False)：只转义引号、反斜杠与控制字符，
// 与 Go 标准库的差异在于 \b/\f 的写法以及不转义 U+2028/U+2029。
func pyJSONDumpsString(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		case '\b':
			sb.WriteString(`\b`)
		case '\f':
			sb.WriteString(`\f`)
		default:
			if r < 0x20 {
				sb.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// pyReprString 复刻 Python 字符串 repr：优先单引号，含单引号且不含双引号时用双引号，转义不可打印字符。
func pyReprString(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var sb strings.Builder
	sb.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == rune(quote) || r == '\\':
			sb.WriteByte('\\')
			sb.WriteRune(r)
		case r == '\n':
			sb.WriteString(`\n`)
		case r == '\r':
			sb.WriteString(`\r`)
		case r == '\t':
			sb.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			sb.WriteString(`\x` + fmt.Sprintf("%02x", r))
		case r < 0x7f || unicode.IsPrint(r):
			sb.WriteRune(r)
		case r <= 0xffff:
			sb.WriteString(`\u` + fmt.Sprintf("%04x", r))
		default:
			sb.WriteString(`\U` + fmt.Sprintf("%08x", r))
		}
	}
	sb.WriteByte(quote)
	return sb.String()
}
