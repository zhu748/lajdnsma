package handlers

// 本文件按 CPython json 模块（C 扫描器）的语义重新扫描非法 JSON，
// 还原 FastAPI/pydantic 在 422 响应里给出的 ctx.error 文案与 loc 位置。
//
// 之所以不复用 encoding/json 的报错字符串：Go 标准库的语法错误文案在版本之间
// 会变（例如 Go 1.27 把 "in string literal" 改成了 "in string"），
// 依赖它做字符串匹配会在换工具链时静默退化。这里直接实现扫描器，
// 只依赖文档本身，结果与 Go 版本无关。语料见 testdata/pyjson_errors.json
// （由 CPython 3.12 的 json.loads 生成）。

// pyJSONErr 描述一次 CPython 风格的解析失败。
type pyJSONErr struct {
	Msg     string
	Pos     int // 字符（rune）偏移，对应 CPython JSONDecodeError.pos
	TooDeep bool
}

// pyJSONScan 按 CPython 的规则扫描 doc。
// 文档合法时返回 ok=true；否则返回 CPython 会给出的文案与位置。
func pyJSONScan(doc []byte) (err *pyJSONErr, ok bool) {
	runes := []rune(string(doc))
	if len(runes) > 0 && runes[0] == '\ufeff' {
		// CPython: json.loads('\ufeff{}') → Unexpected UTF-8 BOM (decode using utf-8-sig)
		return &pyJSONErr{Msg: "Unexpected UTF-8 BOM (decode using utf-8-sig)", Pos: 0}, false
	}
	p := &pyScanner{s: runes, n: len(runes)}
	// CPython 的 decode() 先跳过前导空白，再调用 raw_decode。
	start := p.skipWS(0)
	next, scanErr := p.scanOnce(start)
	if scanErr != nil {
		return scanErr, false
	}
	end := p.skipWS(next)
	if end != p.n {
		// raw_decode 在顶层值之后仍有非空白内容时报 Extra data。
		return &pyJSONErr{Msg: "Extra data", Pos: end}, false
	}
	return nil, true
}

type pyScanner struct {
	s     []rune
	n     int
	depth int
}

func (p *pyScanner) skipWS(i int) int {
	for i < p.n {
		switch p.s[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

// scanOnce 解析一个值，返回其后的索引。
func (p *pyScanner) scanOnce(i int) (int, *pyJSONErr) {
	if i >= p.n {
		return 0, &pyJSONErr{Msg: "Expecting value", Pos: i}
	}
	if p.s[i] == '{' || p.s[i] == '[' {
		const maxDepth = 1000
		if p.depth >= maxDepth {
			return 0, &pyJSONErr{Msg: "JSON nesting exceeds the parser limit", Pos: i, TooDeep: true}
		}
		p.depth++
		defer func() { p.depth-- }()
	}
	switch c := p.s[i]; {
	case c == '"':
		return p.scanString(i)
	case c == '{':
		return p.scanObject(i)
	case c == '[':
		return p.scanArray(i)
	case c == 'n':
		if p.hasLiteral(i, "null") {
			return i + 4, nil
		}
	case c == 't':
		if p.hasLiteral(i, "true") {
			return i + 4, nil
		}
	case c == 'f':
		if p.hasLiteral(i, "false") {
			return i + 5, nil
		}
	case c == 'N':
		// CPython 默认 parse_constant 接受 NaN / Infinity / -Infinity。
		if p.hasLiteral(i, "NaN") {
			return i + 3, nil
		}
	case c == 'I':
		if p.hasLiteral(i, "Infinity") {
			return i + 8, nil
		}
	case c == '-':
		// CPython 的 parse_constant 还接受 -Infinity（注意 -Inf 不行）。
		if p.hasLiteral(i, "-Infinity") {
			return i + 9, nil
		}
		return p.scanNumber(i)
	case c >= '0' && c <= '9':
		return p.scanNumber(i)
	}
	return 0, &pyJSONErr{Msg: "Expecting value", Pos: i}
}

func (p *pyScanner) hasLiteral(i int, lit string) bool {
	r := []rune(lit)
	if i+len(r) > p.n {
		return false
	}
	for k, c := range r {
		if p.s[i+k] != c {
			return false
		}
	}
	return true
}

// scanNumber 对应 CPython 的 NUMBER_RE：
//
//	(-?(?:0|[1-9]\d*))(\.\d+)?([eE][-+]?\d+)?
//
// 正则只取**最长合法前缀**：`1.` 被解析成 1，剩下的 `.` 交回上层，
// 于是对象解析器报 "Expecting ',' delimiter" 而不是数字错误（与 CPython 实测一致）。
// 完全没有匹配时（例如单独的 `-`）报 "Expecting value"，位置在记号起点。
func (p *pyScanner) scanNumber(i int) (int, *pyJSONErr) {
	start := i
	j := i
	if j < p.n && p.s[j] == '-' {
		j++
	}
	if j < p.n && p.s[j] == '0' {
		j++
	} else if j < p.n && p.s[j] >= '1' && p.s[j] <= '9' {
		for j < p.n && p.s[j] >= '0' && p.s[j] <= '9' {
			j++
		}
	} else {
		return 0, &pyJSONErr{Msg: "Expecting value", Pos: start}
	}
	// 小数部分：点号后必须紧跟数字，否则整体不匹配（点号留给上层）。
	if j+1 < p.n && p.s[j] == '.' && p.s[j+1] >= '0' && p.s[j+1] <= '9' {
		j += 2
		for j < p.n && p.s[j] >= '0' && p.s[j] <= '9' {
			j++
		}
	}
	// 指数部分：e/E 后可有正负号，但必须紧跟数字。
	if j < p.n && (p.s[j] == 'e' || p.s[j] == 'E') {
		k := j + 1
		if k < p.n && (p.s[k] == '+' || p.s[k] == '-') {
			k++
		}
		if k < p.n && p.s[k] >= '0' && p.s[k] <= '9' {
			j = k
			for j < p.n && p.s[j] >= '0' && p.s[j] <= '9' {
				j++
			}
		}
	}
	return j, nil
}

// scanString 解析字符串字面量，i 指向起始双引号。
func (p *pyScanner) scanString(i int) (int, *pyJSONErr) {
	begin := i
	i++ // 起始引号
	for {
		if i >= p.n {
			return 0, &pyJSONErr{Msg: "Unterminated string starting at", Pos: begin}
		}
		c := p.s[i]
		if c == '"' {
			return i + 1, nil
		}
		if c < 0x20 {
			return 0, &pyJSONErr{Msg: "Invalid control character at", Pos: i}
		}
		if c != '\\' {
			i++
			continue
		}
		// 转义序列。
		esc := i + 1
		if esc >= p.n {
			return 0, &pyJSONErr{Msg: "Unterminated string starting at", Pos: begin}
		}
		switch p.s[esc] {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			i = esc + 1
		case 'u':
			// CPython 的 C 扫描器用 end+4 >= length 判定：4 位十六进制
			// 之后必须还剩至少一个字符，否则报 "Invalid \uXXXX escape"，
			// 位置在 'u'（例如 json.loads('"\\u0041') → pos=2）。
			if !p.hasHex4(esc+1) || esc+5 >= p.n {
				return 0, &pyJSONErr{Msg: "Invalid \\uXXXX escape", Pos: esc}
			}
			i = esc + 5
		default:
			return 0, &pyJSONErr{Msg: "Invalid \\escape", Pos: i}
		}
	}
}

func (p *pyScanner) hasHex4(i int) bool {
	if i+4 > p.n {
		return false
	}
	for k := 0; k < 4; k++ {
		c := p.s[i+k]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// scanObject 解析对象，i 指向 '{'。
func (p *pyScanner) scanObject(i int) (int, *pyJSONErr) {
	i++ // '{'
	i = p.skipWS(i)
	if i < p.n && p.s[i] == '}' {
		return i + 1, nil
	}
	for {
		if i >= p.n || p.s[i] != '"' {
			return 0, &pyJSONErr{Msg: "Expecting property name enclosed in double quotes", Pos: i}
		}
		next, err := p.scanString(i)
		if err != nil {
			return 0, err
		}
		i = next
		if i >= p.n || p.s[i] != ':' {
			i = p.skipWS(i)
			if i >= p.n || p.s[i] != ':' {
				return 0, &pyJSONErr{Msg: "Expecting ':' delimiter", Pos: i}
			}
		}
		i++ // ':'
		i = p.skipWS(i)
		next, err = p.scanOnce(i)
		if err != nil {
			return 0, err
		}
		i = p.skipWS(next)
		if i < p.n && p.s[i] == '}' {
			return i + 1, nil
		}
		if i >= p.n || p.s[i] != ',' {
			return 0, &pyJSONErr{Msg: "Expecting ',' delimiter", Pos: i}
		}
		i++ // ','
		i = p.skipWS(i)
	}
}

// scanArray 解析数组，i 指向 '['。
func (p *pyScanner) scanArray(i int) (int, *pyJSONErr) {
	i++ // '['
	i = p.skipWS(i)
	if i < p.n && p.s[i] == ']' {
		return i + 1, nil
	}
	for {
		next, err := p.scanOnce(i)
		if err != nil {
			return 0, err
		}
		i = p.skipWS(next)
		if i < p.n && p.s[i] == ']' {
			return i + 1, nil
		}
		if i >= p.n || p.s[i] != ',' {
			return 0, &pyJSONErr{Msg: "Expecting ',' delimiter", Pos: i}
		}
		i++ // ','
		i = p.skipWS(i)
	}
}
