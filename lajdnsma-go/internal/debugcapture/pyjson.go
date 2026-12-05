package debugcapture

// Python 兼容的轻量 JSON 值模型，供调试捕获的序列化、落盘与纯文本导出复用：
// - Obj：保持键插入顺序的 JSON 对象（对应 Python dict，json.loads / json.dumps 均保序）；
// - parseJSON：区分整数字面量与浮点字面量（对应 json.loads：1 → int，1.0 → float）；
// - pyDumps：对应 json.dumps(value, ensure_ascii=False, indent=...)，含 Python 的 float repr；
// - pyStr / pyRepr / truthy：对应 str() / repr() / 真值判断，供 f-string 风格的文本导出使用。

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

var errInvalidJSON = errors.New("invalid JSON")

// Obj 是保持键插入顺序的 JSON 对象，对应 Python 的 dict。
type Obj struct {
	keys []string
	vals []any
}

// NewObj 创建一个空对象（对应 {}）。
func NewObj() *Obj { return &Obj{} }

// Len 返回键的数量。
func (o *Obj) Len() int { return len(o.keys) }

// Keys 按插入顺序返回键的拷贝。
func (o *Obj) Keys() []string { return append([]string(nil), o.keys...) }

func (o *Obj) indexOf(key string) int {
	for i, k := range o.keys {
		if k == key {
			return i
		}
	}
	return -1
}

// Get 对应 dict.get(key)：返回值以及键是否存在。
func (o *Obj) Get(key string) (any, bool) {
	if i := o.indexOf(key); i >= 0 {
		return o.vals[i], true
	}
	return nil, false
}

// Set 对应 dict[key] = value：已存在时原位覆盖（保持位置），否则追加到末尾。
func (o *Obj) Set(key string, value any) {
	if i := o.indexOf(key); i >= 0 {
		o.vals[i] = value
		return
	}
	o.keys = append(o.keys, key)
	o.vals = append(o.vals, value)
}

// Delete 对应 dict.pop(key)（键不存在时忽略）。
func (o *Obj) Delete(key string) {
	if i := o.indexOf(key); i >= 0 {
		o.keys = append(o.keys[:i], o.keys[i+1:]...)
		o.vals = append(o.vals[:i], o.vals[i+1:]...)
	}
}

// Clone 是浅拷贝（对应 dict(obj)）。
func (o *Obj) Clone() *Obj {
	return &Obj{keys: append([]string(nil), o.keys...), vals: append([]any(nil), o.vals...)}
}

// objList 把 []*Obj 转成 []any（对应 list[dict]）。
func objList(items []*Obj) []any {
	out := make([]any, len(items))
	for i, it := range items {
		out[i] = it
	}
	return out
}

// asObj 把 dict 类的值统一成 *Obj（Go map 按键排序）；非对象返回 nil。
func asObj(v any) *Obj {
	switch x := v.(type) {
	case *Obj:
		return x
	case map[string]any:
		return mapToObj(x)
	}
	return nil
}

// mapToObj 把 Go map 转成 *Obj；Go map 无序，这里按键排序，保证输出稳定。
func mapToObj(m map[string]any) *Obj {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	o := NewObj()
	for _, k := range keys {
		o.Set(k, m[k])
	}
	return o
}

// stringMapToObj 把 map[string]string 转成按键排序的 *Obj。
func stringMapToObj(m map[string]string) *Obj {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	o := NewObj()
	for _, k := range keys {
		o.Set(k, m[k])
	}
	return o
}

// toPlain 把值转成 PORTING.md 约定的 map[string]any / []any 形式（供外部 API 返回）。
func toPlain(v any) any {
	switch x := v.(type) {
	case *Obj:
		out := make(map[string]any, x.Len())
		for i, k := range x.keys {
			out[k] = toPlain(x.vals[i])
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = toPlain(x[i])
		}
		return out
	}
	return v
}

// get 对应 dict.get(key)：v 不是对象时返回 nil。
func get(v any, key string) any {
	switch x := v.(type) {
	case *Obj:
		w, _ := x.Get(key)
		return w
	case map[string]any:
		return x[key]
	}
	return nil
}

// getOr 对应 d.get(key, default)：键存在（即使值为 None）即返回其值。
func getOr(v any, key string, def any) any {
	switch x := v.(type) {
	case *Obj:
		if w, ok := x.Get(key); ok {
			return w
		}
	case map[string]any:
		if w, ok := x[key]; ok {
			return w
		}
	}
	return def
}

// firstTruthy 依次返回第一个为真的 d.get(key)，对应 a.get(k1) or a.get(k2) ...。
func firstTruthy(v any, keys ...string) any {
	for _, k := range keys {
		if w := get(v, k); truthy(w) {
			return w
		}
	}
	return nil
}

// orElse 对应 v1 or v2 or ...：返回第一个为真的值，都不为真时返回最后一个。
func orElse(values ...any) any {
	for i, v := range values {
		if truthy(v) || i == len(values)-1 {
			return v
		}
	}
	return nil
}

// asList 把 list 类的值统一成 []any；非列表返回 nil。
func asList(v any) []any {
	x, _ := v.([]any)
	return x
}

func isNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	}
	return 0, false
}

// asInt 对应 isinstance(v, int) and not isinstance(v, bool)。
func asInt(v any) (int64, bool) {
	x, ok := v.(int64)
	return x, ok
}

// numKey 把 JSON 中的索引值（int 或 float，Python 中 0 与 0.0 是同一个 dict 键）归一为 float64。
func numKey(v any) float64 {
	f, ok := isNumber(v)
	if !ok {
		return 0
	}
	return f
}

// ---- 解析（对应 json.loads） ----

// parseJSON 解析 JSON 文本：对象保持键顺序，整数字面量为 int64、浮点字面量为 float64。
func parseJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeJSONValue(dec)
	if err != nil {
		return nil, err
	}
	// Python json.loads 拒绝值之后的额外内容（Extra data）。
	if _, err := dec.Token(); err != io.EOF {
		return nil, errInvalidJSON
	}
	return v, nil
}

func decodeJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := NewObj()
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				v, err := decodeJSONValue(dec)
				if err != nil {
					return nil, err
				}
				o.Set(key, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			arr := []any{}
			for dec.More() {
				v, err := decodeJSONValue(dec)
				if err != nil {
					return nil, err
				}
				arr = append(arr, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return arr, nil
		}
		return nil, errInvalidJSON
	case json.Number:
		s := t.String()
		if strings.ContainsAny(s, ".eE") {
			return t.Float64()
		}
		if i, err := t.Int64(); err == nil {
			return i, nil
		}
		// 超出 int64 的整数保留原始字面量（Python 为任意精度 int）。
		return t, nil
	}
	return tok, nil
}

// parseBodyOrBytes 解析上游/客户端的 JSON 载荷字节：空内容对应 None；
// 不是合法 JSON 时按 Python 对 bytes 的 to_jsonable 规则记录为 base64 字典。
func parseBodyOrBytes(body []byte) any {
	if len(body) == 0 {
		return nil
	}
	if v, err := parseJSON(body); err == nil {
		return v
	}
	return bytesBase64(body)
}

func bytesBase64(raw []byte) *Obj {
	o := NewObj()
	o.Set("__type__", "bytes_base64")
	o.Set("length", int64(len(raw)))
	o.Set("base64", base64.StdEncoding.EncodeToString(raw))
	return o
}

// decodeUTF8Replace 对应 bytes.decode("utf-8", errors="replace")。
func decodeUTF8Replace(raw []byte) string {
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

// ---- 编码（对应 json.dumps(value, ensure_ascii=False, indent=indent)） ----

// pyDumps 输出 Python 风格的 JSON 文本；indent < 0 表示不缩进，
// 此时使用 Python 的默认分隔符（", " 与 ": "）。
func pyDumps(value any, indent int) string {
	var b strings.Builder
	writePyJSON(&b, value, indent, 0)
	return b.String()
}

func writePyJSON(b *strings.Builder, v any, indent, depth int) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writePyJSONString(b, x)
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case int:
		b.WriteString(strconv.Itoa(x))
	case json.Number:
		b.WriteString(x.String())
	case float64:
		switch {
		case math.IsNaN(x):
			b.WriteString("NaN")
		case math.IsInf(x, 1):
			b.WriteString("Infinity")
		case math.IsInf(x, -1):
			b.WriteString("-Infinity")
		default:
			b.WriteString(pyFloatRepr(x))
		}
	case *Obj:
		if x == nil {
			b.WriteString("null")
			return
		}
		writePyJSONObj(b, x, indent, depth)
	case map[string]any:
		writePyJSONObj(b, mapToObj(x), indent, depth)
	case []any:
		writePyJSONArray(b, x, indent, depth)
	default:
		// 其他 Go 类型（整数位宽、map[string]string、结构体……）统一先经 to_jsonable 规则转换。
		writePyJSON(b, ToJSONable(v), indent, depth)
	}
}

func writePyJSONNewline(b *strings.Builder, indent, depth int) {
	if indent >= 0 {
		b.WriteByte('\n')
		b.WriteString(strings.Repeat(" ", indent*depth))
	}
}

func writePyJSONObj(b *strings.Builder, o *Obj, indent, depth int) {
	if o.Len() == 0 {
		b.WriteString("{}")
		return
	}
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
			if indent < 0 {
				b.WriteByte(' ')
			}
		}
		writePyJSONNewline(b, indent, depth+1)
		writePyJSONString(b, k)
		b.WriteString(": ")
		writePyJSON(b, o.vals[i], indent, depth+1)
	}
	writePyJSONNewline(b, indent, depth)
	b.WriteByte('}')
}

func writePyJSONArray(b *strings.Builder, arr []any, indent, depth int) {
	if len(arr) == 0 {
		b.WriteString("[]")
		return
	}
	b.WriteByte('[')
	for i, item := range arr {
		if i > 0 {
			b.WriteByte(',')
			if indent < 0 {
				b.WriteByte(' ')
			}
		}
		writePyJSONNewline(b, indent, depth+1)
		writePyJSON(b, item, indent, depth+1)
	}
	writePyJSONNewline(b, indent, depth)
	b.WriteByte(']')
}

// writePyJSONString 对应 ensure_ascii=False 时的字符串转义：
// 只转义引号、反斜杠与控制字符（\b \f \n \r \t，其余为 \u00xx），非 ASCII 原样输出。
func writePyJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b.WriteByte(s[i])
			i++
			continue
		}
		switch r {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteString(s[i : i+size])
			}
		}
		i += size
	}
	b.WriteByte('"')
}

// ---- Python 标量语义 ----

// pyFloatRepr 对应 Python 的 repr(float)：最短往返十进制、整数值补 ".0"、
// 十进制指数 <= -4 或 > 16 时使用 e 记法（指数至少两位）。
func pyFloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	mant := strconv.FormatFloat(math.Abs(f), 'e', -1, 64) // 形如 d.ddde±XX
	e := strings.IndexByte(mant, 'e')
	digits := strings.Replace(mant[:e], ".", "", 1)
	exp, _ := strconv.Atoi(mant[e+1:])
	decpt := exp + 1
	var s string
	switch {
	case decpt <= -4 || decpt > 16:
		s = digits[:1]
		if len(digits) > 1 {
			s += "." + digits[1:]
		}
		sign := "+"
		if exp < 0 {
			sign = "-"
			exp = -exp
		}
		s += fmt.Sprintf("e%s%02d", sign, exp)
	case decpt <= 0:
		s = "0." + strings.Repeat("0", -decpt) + digits
	case decpt >= len(digits):
		s = digits + strings.Repeat("0", decpt-len(digits)) + ".0"
	default:
		s = digits[:decpt] + "." + digits[decpt:]
	}
	if math.Signbit(f) {
		s = "-" + s
	}
	return s
}

// pyRound2 对应 Python 的 round(x, 2)（对二进制浮点的精确十进制展开做四舍六入五成双）。
func pyRound2(x float64) float64 {
	v, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 2, 64), 64)
	if err != nil {
		return x
	}
	return v
}

// pyStr 对应 str(value)。
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	case float64:
		return pyFloatRepr(x)
	case json.Number:
		return x.String()
	case *Obj, []any, map[string]any:
		return pyRepr(v)
	case error:
		return x.Error()
	case fmt.Stringer:
		return x.String()
	}
	return fmt.Sprint(v)
}

// pyRepr 对应 repr(value)（容器与字符串使用 Python 的字面量形式）。
func pyRepr(v any) string {
	switch x := v.(type) {
	case string:
		return pyReprString(x)
	case *Obj:
		var b strings.Builder
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pyReprString(k))
			b.WriteString(": ")
			b.WriteString(pyRepr(x.vals[i]))
		}
		b.WriteByte('}')
		return b.String()
	case map[string]any:
		return pyRepr(mapToObj(x))
	case []any:
		var b strings.Builder
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pyRepr(item))
		}
		b.WriteByte(']')
		return b.String()
	}
	return pyStr(v)
}

func pyReprString(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == rune(quote) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case !unicode.IsPrint(r):
			switch {
			case r < 0x100:
				fmt.Fprintf(&b, "\\x%02x", r)
			case r < 0x10000:
				fmt.Fprintf(&b, "\\u%04x", r)
			default:
				fmt.Fprintf(&b, "\\U%08x", r)
			}
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// truthy 对应 Python 的真值判断。
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int64:
		return x != 0
	case int:
		return x != 0
	case float64:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	case *Obj:
		return x != nil && x.Len() > 0
	case []any:
		return len(x) > 0
	case []byte:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map:
		return rv.Len() > 0
	case reflect.Pointer, reflect.Interface:
		return !rv.IsNil()
	}
	return true
}

// pyLen 对应 len(value)：字符串按码点计数，容器按元素计数，其余为 0。
func pyLen(v any) int {
	switch x := v.(type) {
	case string:
		return utf8.RuneCountInString(x)
	case *Obj:
		return x.Len()
	case []any:
		return len(x)
	case []byte:
		return len(x)
	case map[string]any:
		return len(x)
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Map, reflect.Array:
		return rv.Len()
	}
	return 0
}

// ---- to_jsonable ----

type visitKey struct {
	kind byte
	id   uintptr
}

// ToJSONable 对应 to_jsonable：递归转换为 JSON 可序列化结构，不做任何长度或深度截断。
// 产出 only：nil / bool / string / int64 / float64 / json.Number / *Obj / []any。
func ToJSONable(value any) any {
	return toJSONable(value, map[visitKey]bool{})
}

func toJSONable(value any, seen map[visitKey]bool) any {
	switch v := value.(type) {
	case nil:
		return nil
	case bool, string, json.Number:
		return v
	case int64:
		return v
	case int:
		return int64(v)
	case int8:
		return int64(v)
	case int16:
		return int64(v)
	case int32:
		return int64(v)
	case uint:
		return int64(v)
	case uint8:
		return int64(v)
	case uint16:
		return int64(v)
	case uint32:
		return int64(v)
	case uint64:
		return int64(v)
	case float32:
		return toJSONable(float64(v), seen)
	case float64:
		if math.IsInf(v, 0) || math.IsNaN(v) {
			return pyStr(v)
		}
		return v
	case []byte:
		return bytesBase64(v)
	case *Obj:
		if v == nil {
			return nil
		}
		key := visitKey{'o', reflect.ValueOf(v).Pointer()}
		if seen[key] {
			return "<recursive_reference>"
		}
		seen[key] = true
		defer delete(seen, key)
		out := NewObj()
		for i, k := range v.keys {
			out.Set(k, toJSONable(v.vals[i], seen))
		}
		return out
	case map[string]any:
		return toJSONable(mapToObj(v), seen)
	case []any:
		if len(v) == 0 {
			return []any{}
		}
		key := visitKey{'s', reflect.ValueOf(v).Pointer()}
		if seen[key] {
			return "<recursive_reference>"
		}
		seen[key] = true
		defer delete(seen, key)
		out := make([]any, len(v))
		for i := range v {
			out[i] = toJSONable(v[i], seen)
		}
		return out
	case error:
		return v.Error()
	case fmt.Stringer:
		return v.String()
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return nil
		}
		key := visitKey{'p', rv.Pointer()}
		if seen[key] {
			return "<recursive_reference>"
		}
		seen[key] = true
		defer delete(seen, key)
		return toJSONable(rv.Elem().Interface(), seen)
	case reflect.Map:
		type kvPair struct {
			k string
			v any
		}
		pairs := make([]kvPair, 0, rv.Len())
		items := rv.MapRange()
		for items.Next() {
			pairs = append(pairs, kvPair{k: fmt.Sprint(items.Key().Interface()), v: items.Value().Interface()})
		}
		sort.Slice(pairs, func(i, j int) bool { return pairs[i].k < pairs[j].k })
		out := NewObj()
		for _, p := range pairs {
			out.Set(p.k, toJSONable(p.v, seen))
		}
		return out
	case reflect.Slice, reflect.Array:
		n := rv.Len()
		out := make([]any, n)
		for i := 0; i < n; i++ {
			out[i] = toJSONable(rv.Index(i).Interface(), seen)
		}
		return out
	case reflect.Struct:
		// 近似 pydantic model_dump：按 json 标签序列化后解析回有序对象。
		if b, err := json.Marshal(value); err == nil {
			if parsed, err := parseJSON(b); err == nil {
				return parsed
			}
		}
	}
	return fmt.Sprint(value)
}
