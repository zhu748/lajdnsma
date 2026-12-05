package requestparams

import (
	"math"
	"strconv"
	"strings"
)

// 本文件只存放 Python 语义的 Go 等价小工具（真值判断、or 链、round(x, 4)、千分位、深拷贝），
// 不对应任何单个 Python 函数。

// intBits 是本平台 int 的位宽（32 或 64），用于 float → int 的范围检查。
const intBits = 32 << (^uint(0) >> 63)

// pyTruthy 对应 Python 的真值判断：None/False/空字符串/空容器/0 为假，其余为真。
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
	case map[string]any:
		return len(t) > 0
	case Params:
		return len(t) > 0
	case []any:
		return len(t) > 0
	}
	return true
}

// pyOr 对应 Python 的 `a or b or c`：返回第一个真值；全部为假时返回最后一个操作数。
func pyOr(vals ...any) any {
	var last any
	for _, v := range vals {
		last = v
		if pyTruthy(v) {
			return v
		}
	}
	return last
}

// pyIntValue 对应 `isinstance(value, int) and not isinstance(value, bool)`。
// JSON 解码后整数统一是 float64（core.Unmarshal 约定），而 JSON 文本不区分 2 与 2.0，
// 因此整数值的 float64 同样视为 Python int。
func pyIntValue(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case float64:
		return floatToInt(t)
	}
	return 0, false
}

// floatToInt 对应 Python `int(value)` 对整数值 float 的转换；
// 非整数值、NaN/Inf 或超出本平台 int 范围时返回 false（Python 会得到任意精度整数，Go 无法表达）。
func floatToInt(f float64) (int, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, false
	}
	limit := math.Ldexp(1, intBits-1) // 2^(intBits-1)：int 的取值范围是 [-limit, limit)
	if f < -limit || f >= limit {
		return 0, false
	}
	return int(f), true
}

// round4 对应 Python round(value, 4)：按精确十进制四舍五入到 4 位小数（半数取偶）后转回 float64。
// strconv 的定点格式化对 float64 的精确十进制展开做正确舍入，与 Python 的 dtoa + strtod 流程一致。
func round4(v float64) float64 {
	s := strconv.FormatFloat(v, 'f', 4, 64)
	r, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return v
	}
	return r
}

// formatThousands 对应 Python f"{n:,}"：整数每三位插入英文逗号。
func formatThousands(n int) string {
	s := strconv.Itoa(n)
	neg := strings.HasPrefix(s, "-")
	if neg {
		s = s[1:]
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteByte(s[i])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// asMap 把值视作 dict：兼容 map[string]any 与 Params，其余类型对应“非 dict”。
func asMap(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case Params:
		return map[string]any(t)
	}
	return nil
}

// deepCopyValue 深拷贝 JSON 形状的值（map / slice），标量原样返回；保证合并结果不与入参共享容器。
func deepCopyValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return copyMap(t)
	case Params:
		return copyMap(map[string]any(t))
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = deepCopyValue(item)
		}
		return out
	}
	return v
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyValue(v)
	}
	return out
}
