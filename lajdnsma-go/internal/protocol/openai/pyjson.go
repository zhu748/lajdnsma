// Python json.dumps(ensure_ascii=False) 的等价实现：协议层需要把参数对象序列化为字符串
// （openAI_from_Gemini 的 tool_calls.function.arguments、function_arguments 校验），
// 输出格式需与 Python 逐字节一致（", " / ": " 分隔符，非 ASCII 原样输出，浮点用 repr 形式）。
package openai

import (
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
)

// ErrNonFiniteJSON 对应 json.dumps(..., allow_nan=False) 对 NaN / Infinity 的报错文案。
var ErrNonFiniteJSON = errors.New("Out of range float values are not JSON compliant")

// pyDumps 对应 json.dumps(value, ensure_ascii=False, allow_nan=False)。
// 已知差异：Go 的 map 无插入顺序，对象键按字典序输出（Python 保留插入顺序）；
// 经 core.Unmarshal 解析后所有数字都是 float64，整数值按整数形式输出（Python 保留 1 与 1.0 的区别）。
func pyDumps(v any) (string, error) {
	var sb strings.Builder
	if err := pyDumpsValue(&sb, v); err != nil {
		return "", err
	}
	return sb.String(), nil
}

// PyDumps 是 pyDumps 的导出版本，供其他协议包复用同一套格式化规则。
func PyDumps(v any) (string, error) { return pyDumps(v) }

func pyDumpsValue(sb *strings.Builder, v any) error {
	switch t := v.(type) {
	case nil:
		sb.WriteString("null")
	case bool:
		if t {
			sb.WriteString("true")
		} else {
			sb.WriteString("false")
		}
	case string:
		pyWriteJSONString(sb, t)
	case json.Number:
		sb.WriteString(t.String())
	case float64:
		return pyWriteFloat(sb, t)
	case float32:
		return pyWriteFloat(sb, float64(t))
	case int:
		sb.WriteString(strconv.Itoa(t))
	case int8:
		sb.WriteString(strconv.FormatInt(int64(t), 10))
	case int16:
		sb.WriteString(strconv.FormatInt(int64(t), 10))
	case int32:
		sb.WriteString(strconv.FormatInt(int64(t), 10))
	case int64:
		sb.WriteString(strconv.FormatInt(t, 10))
	case uint:
		sb.WriteString(strconv.FormatUint(uint64(t), 10))
	case uint64:
		sb.WriteString(strconv.FormatUint(t, 10))
	case []any:
		return pyDumpsSlice(sb, t)
	case []map[string]any:
		items := make([]any, len(t))
		for i := range t {
			items[i] = t[i]
		}
		return pyDumpsSlice(sb, items)
	case []string:
		items := make([]any, len(t))
		for i := range t {
			items[i] = t[i]
		}
		return pyDumpsSlice(sb, items)
	case map[string]any:
		return pyDumpsObject(sb, t)
	default:
		// 其他切片 / 映射类型退回到标准编码再去掉 HTML 转义差异。
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		sb.Write(b)
	}
	return nil
}

func pyDumpsSlice(sb *strings.Builder, items []any) error {
	sb.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			sb.WriteString(", ")
		}
		if err := pyDumpsValue(sb, item); err != nil {
			return err
		}
	}
	sb.WriteByte(']')
	return nil
}

func pyDumpsObject(sb *strings.Builder, m map[string]any) error {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sb.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			sb.WriteString(", ")
		}
		pyWriteJSONString(sb, k)
		sb.WriteString(": ")
		if err := pyDumpsValue(sb, m[k]); err != nil {
			return err
		}
	}
	sb.WriteByte('}')
	return nil
}

// pyWriteJSONString 对应 Python 的 ensure_ascii=False：只转义 " \ 与控制字符，非 ASCII 原样输出。
func pyWriteJSONString(sb *strings.Builder, s string) {
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString("\\\"")
		case '\\':
			sb.WriteString("\\\\")
		case '\n':
			sb.WriteString("\\n")
		case '\r':
			sb.WriteString("\\r")
		case '\t':
			sb.WriteString("\\t")
		case '\b':
			sb.WriteString("\\b")
		case '\f':
			sb.WriteString("\\f")
		default:
			if r < 0x20 {
				sb.WriteString("\\u00")
				const hexDigits = "0123456789abcdef"
				sb.WriteByte(hexDigits[byte(r)>>4])
				sb.WriteByte(hexDigits[byte(r)&0x0f])
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
}

// pyWriteFloat 复刻 Python 的 float.__repr__：最短往返表示，指数 < -4 或 >= 16 时用科学计数法，
// 否则定点表示并保证含小数点（100.0）；整数值的 float64 以整数形式输出。
func pyWriteFloat(sb *strings.Builder, f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return ErrNonFiniteJSON
	}
	if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		sb.WriteString(strconv.FormatInt(int64(f), 10))
		return nil
	}
	s := strconv.FormatFloat(f, 'e', -1, 64)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	mant, expText, _ := strings.Cut(s, "e")
	exp, _ := strconv.Atoi(expText)
	digits := strings.Replace(mant, ".", "", 1)
	digits = strings.TrimRight(digits, "0")
	if digits == "" {
		digits = "0"
	}
	if neg {
		sb.WriteByte('-')
	}
	if exp < -4 || exp >= 16 {
		sb.WriteByte(digits[0])
		if len(digits) > 1 {
			sb.WriteByte('.')
			sb.WriteString(digits[1:])
		}
		sb.WriteByte('e')
		if exp < 0 {
			sb.WriteByte('-')
			exp = -exp
		} else {
			sb.WriteByte('+')
		}
		if exp < 10 {
			sb.WriteByte('0')
		}
		sb.WriteString(strconv.Itoa(exp))
		return nil
	}
	var intPart, fracPart string
	if exp >= 0 {
		if exp+1 >= len(digits) {
			intPart = digits + strings.Repeat("0", exp+1-len(digits))
		} else {
			intPart = digits[:exp+1]
			fracPart = digits[exp+1:]
		}
	} else {
		intPart = "0"
		fracPart = strings.Repeat("0", -exp-1) + digits
	}
	if fracPart == "" {
		fracPart = "0"
	}
	sb.WriteString(intPart)
	sb.WriteByte('.')
	sb.WriteString(fracPart)
	return nil
}
