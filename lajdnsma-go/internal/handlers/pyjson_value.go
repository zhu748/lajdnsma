package handlers

// CPython 与 encoding/json 对“合法 JSON”的边界并不重合：CPython 默认接受
// NaN / Infinity / -Infinity 字面量，1e999 解析为 inf、1e-999 解析为 0.0，
// 任意长的整数字面量都是精确 int；Go 的 json.Unmarshal 会拒绝前两者、
// 把溢出报成错误。FastAPI 走的是 CPython 语义，因此这些请求在 Python 侧
// 能进入 pydantic 字段校验（例如 {"model": NaN} → 422 string_type, input=NaN），
// 而 Go 侧会在 ReadJSONObject 里把空指针当位置用（见 parse.go）。
//
// pyParseJSON 为这些文档提供 lenient 解析：文档先经 pyJSONScan 确认
// CPython 合法，再在这里取值。取值策略与 encoding/json 的行为对齐：
//   - 普通数字（含整数字面量）→ float64（调用方现有类型断言不变）；
//   - NaN / ±Infinity / 1e999 溢出 → PyFloat（序列化时输出 Python 风格字面量）；
//   - 超出 float64 范围的整数字面量 → PyInt（保留原文回显）；
//   - 1e-999 下溢 → 0.0。
//
// 已知的剩余差异（与 PARITY.md 记录一致）：float64 回显格式（Go 输出 1，
// Python 输出 1.0）、大整数精度、孤立代理项字符（Python 保留、Go 归一为
// U+FFFD）、NaN 进入已接受的数值字段后 Go 报 500 而 Python 放行。

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// PyFloat 表示 Python 的非有限浮点值（NaN / Infinity / -Infinity）。
// MarshalJSON 输出 json.dumps(allow_nan=True) 的字面量，与 FastAPI 一致。
type PyFloat struct {
	Value float64
}

func (f PyFloat) MarshalJSON() ([]byte, error) {
	switch {
	case math.IsNaN(f.Value):
		return []byte("NaN"), nil
	case math.IsInf(f.Value, 1):
		return []byte("Infinity"), nil
	case math.IsInf(f.Value, -1):
		return []byte("-Infinity"), nil
	default:
		return json.Marshal(f.Value)
	}
}

// PyInt 表示超出 float64 表示范围的整数字面量，保留原文回显。
type PyInt struct {
	Raw string
}

func (i PyInt) MarshalJSON() ([]byte, error) {
	if i.Raw == "-0" {
		// Python: json.dumps(-0) == "0"
		return []byte("0"), nil
	}
	return []byte(i.Raw), nil
}

// pyParseJSON 解析一份 CPython 合法的 JSON 文档（调用前须通过 pyJSONScan）。
func pyParseJSON(doc []byte) any {
	runes := []rune(string(doc))
	p := &pyScanner{s: runes, n: len(runes)}
	v, _ := p.parseValue(p.skipWS(0))
	return v
}

func (p *pyScanner) parseValue(i int) (any, int) {
	if i >= p.n {
		return nil, i
	}
	switch c := p.s[i]; {
	case c == '"':
		return p.parseString(i)
	case c == '{':
		return p.parseObject(i)
	case c == '[':
		return p.parseArray(i)
	case c == 'n':
		return nil, i + 4
	case c == 't':
		return true, i + 4
	case c == 'f':
		return false, i + 5
	case c == 'N':
		return PyFloat{math.NaN()}, i + 3
	case c == 'I':
		return PyFloat{math.Inf(1)}, i + 8
	case c == '-':
		if p.hasLiteral(i, "-Infinity") {
			return PyFloat{math.Inf(-1)}, i + 9
		}
		return p.parseNumber(i)
	default:
		return p.parseNumber(i)
	}
}

func (p *pyScanner) parseString(i int) (string, int) {
	var b strings.Builder
	i++ // 起始引号（scanString 已确认文档合法）
	for p.s[i] != '"' {
		if p.s[i] != '\\' {
			b.WriteRune(p.s[i])
			i++
			continue
		}
		switch esc := p.s[i+1]; esc {
		case '"':
			b.WriteByte('"')
			i += 2
		case '\\':
			b.WriteByte('\\')
			i += 2
		case '/':
			b.WriteByte('/')
			i += 2
		case 'b':
			b.WriteByte('\b')
			i += 2
		case 'f':
			b.WriteByte('\f')
			i += 2
		case 'n':
			b.WriteByte('\n')
			i += 2
		case 'r':
			b.WriteByte('\r')
			i += 2
		case 't':
			b.WriteByte('\t')
			i += 2
		case 'u':
			r := hex4Val(p.s[i+2 : i+6])
			i += 6
			// 代理项对：\uD83D\uDE00 → 一个码点。孤立代理项由
			// WriteRune 归一为 U+FFFD（与 Python 的差异见文件头注释）。
			if r >= 0xD800 && r <= 0xDBFF && i+1 < p.n &&
				p.s[i] == '\\' && p.s[i+1] == 'u' {
				if lo := hex4Val(p.s[i+2 : i+6]); lo >= 0xDC00 && lo <= 0xDFFF {
					r = 0x10000 + (r-0xD800)<<10 + (lo - 0xDC00)
					i += 6
				}
			}
			b.WriteRune(r)
		}
	}
	return b.String(), i + 1
}

func (p *pyScanner) parseObject(i int) (any, int) {
	out := make(map[string]any)
	i++ // '{'
	i = p.skipWS(i)
	if p.s[i] == '}' {
		return out, i + 1
	}
	for {
		key, next := p.parseString(i)
		i = next
		i = p.skipWS(i)
		i++ // ':'
		i = p.skipWS(i)
		v, next2 := p.parseValue(i)
		out[key] = v
		i = p.skipWS(next2)
		if p.s[i] == '}' {
			return out, i + 1
		}
		i++ // ','
		i = p.skipWS(i)
	}
}

func (p *pyScanner) parseArray(i int) (any, int) {
	out := []any{}
	i++ // '['
	i = p.skipWS(i)
	if p.s[i] == ']' {
		return out, i + 1
	}
	for {
		v, next := p.parseValue(i)
		out = append(out, v)
		i = p.skipWS(next)
		if p.s[i] == ']' {
			return out, i + 1
		}
		i++ // ','
		i = p.skipWS(i)
	}
}

func (p *pyScanner) parseNumber(i int) (any, int) {
	next, _ := p.scanNumber(i)
	raw := string(p.s[i:next])

	isInt := !strings.ContainsAny(raw, ".eE")
	if f, err := strconv.ParseFloat(raw, 64); err == nil {
		return f, next
	} else if math.IsInf(f, 0) {
		if isInt {
			// 整数字面量溢出 float64：保留原文（Python 侧是精确 int）。
			return PyInt{Raw: raw}, next
		}
		// 1e999 / -1e999 → ±Infinity
		return PyFloat{f}, next
	} else {
		// 1e-999 之类下溢 → 0.0（ParseFloat 返回 0, ErrRange）。
		return 0.0, next
	}
}

func hex4Val(s []rune) rune {
	var v rune
	for _, c := range s {
		v <<= 4
		switch {
		case c >= '0' && c <= '9':
			v |= c - '0'
		case c >= 'a' && c <= 'f':
			v |= c - 'a' + 10
		case c >= 'A' && c <= 'F':
			v |= c - 'A' + 10
		}
	}
	return v
}
