package gemini

// 本文件是 Python 语义的小工具集合（真值判断 / int() / repr() / 深拷贝），
// 供本包各文件复用，不对应单一 Python 文件。

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

// pyTruthy 对应 Python 的真值判断：None / False / 0 / "" / 空容器为假。
func pyTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// pyFloat 返回数值本体（对应 isinstance(v, (int, float))；bool 不算数值），非数值时 ok=false。
func pyFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// floatToInt 对应 Python 的 int(float)：向零截断；NaN/Inf（Python 抛 OverflowError）视为不可转换；
// 超出 int 范围的值夹到边界（Python 的大整数在后续比较中的行为与夹取一致）。
func floatToInt(f float64) (int, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	if f >= float64(math.MaxInt) {
		return math.MaxInt, true
	}
	if f <= float64(math.MinInt) {
		return math.MinInt, true
	}
	return int(f), true
}

// pyInt 对应 Python 的 int(value)：float 截断、数字字符串（允许首尾空白与正负号）、bool → 0/1；
// 无法转换（对应 TypeError / ValueError）时 ok=false。
func pyInt(value any) (int, bool) {
	switch x := value.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int:
		return x, true
	case int64:
		if x > int64(math.MaxInt) {
			return math.MaxInt, true
		}
		if x < int64(math.MinInt) {
			return math.MinInt, true
		}
		return int(x), true
	case float64:
		return floatToInt(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return pyInt(i)
		}
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return floatToInt(f)
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		sign := 1
		body := s
		if body[0] == '+' || body[0] == '-' {
			if body[0] == '-' {
				sign = -1
			}
			body = body[1:]
		}
		if body == "" {
			return 0, false
		}
		for _, c := range body {
			if c < '0' || c > '9' {
				return 0, false
			}
		}
		n, err := strconv.Atoi(s)
		if err != nil {
			if errors.Is(err, strconv.ErrRange) {
				if sign < 0 {
					return math.MinInt, true
				}
				return math.MaxInt, true
			}
			return 0, false
		}
		return n, true
	}
	return 0, false
}

// pyIntFromFloat 对应日志里的 int(budget)：向零截断，越界夹取。
func pyIntFromFloat(f float64) int {
	n, _ := floatToInt(f)
	return n
}

// pyRepr 近似 Python 的 repr()，仅用于还原日志文本中的 {value!r}。
func pyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return pyReprString(x)
	case float64:
		return pyReprFloat(x)
	case int:
		return strconv.Itoa(x)
	case json.Number:
		return x.String()
	case []any, map[string]any:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprintf("%v", x)
		}
		return string(b)
	}
	return fmt.Sprintf("%v", v)
}

// pyReprFloat 对应 Python 的 repr(float)：整数值保留 ".0"。
func pyReprFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	if f == math.Trunc(f) && math.Abs(f) < 1e16 {
		return fmt.Sprintf("%.1f", f)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// pyReprString 对应 Python 的 repr(str)：默认单引号，含单引号且不含双引号时用双引号。
func pyReprString(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = `"`
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r == rune(quote[0]) {
				b.WriteString(`\` + string(r))
			} else if unicode.IsPrint(r) {
				b.WriteRune(r)
			} else if r < 0x100 {
				fmt.Fprintf(&b, `\x%02x`, r)
			} else {
				fmt.Fprintf(&b, `\u%04x`, r)
			}
		}
	}
	b.WriteString(quote)
	return b.String()
}

// deepCopy 深拷贝 JSON 风格的值（对应 pydantic model_dump 产生的新容器，
// 避免原地清洗影响调用方持有的 req.Payload）。
func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			out[k] = deepCopy(item)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = deepCopy(item)
		}
		return out
	}
	return v
}

// clampInt 把 v 夹到 [lo, hi]（对应 max(lo, min(v, hi))）。
func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func containsString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}
