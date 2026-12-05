package handlers

// The fallback value parser preserves CPython JSON inputs that need special
// treatment when they appear in validation errors.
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
			// A surrogate pair becomes one Unicode code point.
			if r >= 0xD800 && r <= 0xDBFF && i+1 < p.n &&
				p.s[i] == '\\' && p.s[i+1] == 'u' {
				if lo := hex4Val(p.s[i+2 : i+6]); lo >= 0xDC00 && lo <= 0xDFFF {
					r = 0x10000 + (r-0xD800)<<10 + (lo - 0xDC00)
					i += 6
				}
			}
			if r >= 0xD800 && r <= 0xDFFF {
				// Preserve the distinction until validation serialization.
				b.WriteByte(byte(0xE0 | r>>12))
				b.WriteByte(byte(0x80 | (r>>6)&63))
				b.WriteByte(byte(0x80 | r&63))
			} else {
				b.WriteRune(r)
			}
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
		if isInt && (f <= -(1<<53) || f >= 1<<53) {
			return json.Number(raw), next
		}
		if isInt && f == 0 {
			return float64(0), next
		}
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
