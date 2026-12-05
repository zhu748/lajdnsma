package observability

import (
	crand "crypto/rand"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ---- Python 语义小工具（供本包各文件共用）----

// utcNow 对应 request_registry.utc_now：datetime.now(timezone.utc).isoformat(timespec="milliseconds")。
func utcNow() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000-07:00")
}

// randomHex 对应 uuid.uuid4().hex[:n]。
func randomHex(n int) string {
	raw := make([]byte, n)
	if _, err := crand.Read(raw); err != nil {
		for i := range raw {
			raw[i] = byte(time.Now().UnixNano() >> (uint(i) % 8))
		}
	}
	const digits = "0123456789abcdef"
	out := make([]byte, n)
	for i, v := range raw {
		out[i] = digits[int(v)%16]
	}
	return string(out)
}

// truthy 实现 Python 的真值判断（None/False/0/""/{} /[] 为假）。
func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case int:
		return t != 0
	case int32:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0 // NaN 在 Python 中为真
	case map[string]any:
		return len(t) > 0
	case []any:
		return len(t) > 0
	}
	return true
}

// pyStr 近似 Python 的 str(value)：None/布尔/整数/浮点逐字一致，容器退化为 Go 的 %v 文本。
func pyStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(t)
	case int32:
		return strconv.Itoa(int(t))
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return pyFloatRepr(t)
	}
	return fmt.Sprint(v)
}

// pyFloatRepr 对应 Python repr(float)：最短往返表示；绝对值 < 1e-4 或 >= 1e16 用指数记法，其余必带小数点。
func pyFloatRepr(f float64) string {
	if math.IsNaN(f) {
		return "nan"
	}
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if i := strings.IndexAny(s, "eE"); i >= 0 {
		// Go 最短格式在 exp >= 6 时即切换指数记法，Python 的阈值是 exp >= 16。
		exp, _ := strconv.Atoi(s[i+1:])
		if exp < -4 || exp >= 16 {
			return s
		}
		s = strconv.FormatFloat(f, 'f', -1, 64)
	}
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// intOrNone 对应 _int_or_none：bool/None/非整数值 → (0,false)；整数值的 float 也接受。
// 说明：本仓库 JSON 数字统一解码为 float64，Python 中 isinstance(v, int) 的判断在这里按“整数值”处理。
func intOrNone(v any) (int, bool) {
	switch t := v.(type) {
	case bool:
		return 0, false
	case int:
		return t, true
	case int32:
		return int(t), true
	case int64:
		return int(t), true
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) || t != math.Trunc(t) || math.Abs(t) >= 1e15 {
			return 0, false
		}
		return int(t), true
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i), true
		}
		return 0, false
	}
	return 0, false
}

// posIntOrNone 对应 _pos_int_or_none：正整数才有效。
func posIntOrNone(v any) (int, bool) {
	iv, ok := intOrNone(v)
	if !ok || iv <= 0 {
		return 0, false
	}
	return iv, true
}

// numOrNone 对应 _num_or_none：bool/None → nil；int 原样；有限浮点保留 4 位小数。
func numOrNone(v any) any {
	switch t := v.(type) {
	case bool:
		return nil
	case int:
		return t
	case int32:
		return int(t)
	case int64:
		return int(t)
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			return nil
		}
		return math.RoundToEven(t*1e4) / 1e4
	}
	return nil
}

// cleanLevel 对应 _clean_level：字符串去空白并小写，空串视为未提供。
func cleanLevel(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// round2 对应 round(x, 2)。
func round2(x float64) float64 { return math.Round(x*100) / 100 }

// runeLen 对应 len(str)：按码点计数。
func runeLen(s string) int { return utf8.RuneCountInString(s) }

// runePrefix 对应 str[:n]：按码点截取。
func runePrefix(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if runeLen(s) <= n {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if n == 0 {
			break
		}
		b.WriteRune(r)
		n--
	}
	return b.String()
}

// pySplitlines 对应 str.splitlines()：按 \n \r \v \f \x1c \x1d \x1e \x85 \u2028 \u2029 切分，末尾分隔符不产生空行。
func pySplitlines(s string) []string {
	var lines []string
	start := 0
	for i, r := range s {
		switch r {
		case '\n', '\r', '\v', '\f', '\x1c', '\x1d', '\x1e', '\u0085', '\u2028', '\u2029':
			lines = append(lines, s[start:i])
			start = i + utf8.RuneLen(r)
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// deepCopyValue 对应 copy.deepcopy：递归复制 map / slice，标量共享。
func deepCopyValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, vv := range t {
			out[k] = deepCopyValue(vv)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, vv := range t {
			out[i] = deepCopyValue(vv)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(t))
		for i, vv := range t {
			out[i] = deepCopyValue(vv).(map[string]any)
		}
		return out
	}
	return v
}

// copyStringMap 返回字符串映射的浅拷贝（nil 返回 nil）。
func copyStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// isPyInt 把 JSON / Go 数值当作 Python int 读取（float64 仅接受整数值）。
func isPyInt(v any) (int64, bool) {
	switch t := v.(type) {
	case int:
		return int64(t), true
	case int32:
		return int64(t), true
	case int64:
		return t, true
	case float64:
		if t == math.Trunc(t) && !math.IsInf(t, 0) && math.Abs(t) < 1e15 {
			return int64(t), true
		}
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return n, true
		}
	}
	return 0, false
}
