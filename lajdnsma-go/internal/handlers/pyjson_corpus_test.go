package handlers

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

type corpusCase struct {
	Input string `json:"input"`
	Msg   string `json:"msg"`
	Pos   int    `json:"pos"`
}

// TestPyJSONScanCorpus：pyJSONScan 的报错文案与位置对齐 CPython 3.12 的
// json.loads。语料由 CPython 生成后裁剪（保留全部输入长度 ≤ 24 的用例，
// 覆盖全部十类 JSONDecodeError），完整生成脚本见 docs/PARITY.md。
func TestPyJSONScanCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/pyjson_errors.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []corpusCase
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) == 0 {
		t.Fatal("空语料")
	}
	for _, c := range cases {
		perr, ok := pyJSONScan([]byte(c.Input))
		if ok {
			t.Errorf("input=%q: 扫描判定合法，应为 %q@%d", c.Input, c.Msg, c.Pos)
			continue
		}
		if perr.Msg != c.Msg || perr.Pos != c.Pos {
			t.Errorf("input=%q: got %q@%d, want %q@%d", c.Input, perr.Msg, perr.Pos, c.Msg, c.Pos)
		}
	}
}

// TestPyParseJSONLenient：CPython 接受、encoding/json 拒绝的文档经
// pyParseJSON 取值后进入字段校验（而非 json_invalid 422 / 空指针）。
func TestPyParseJSONLenient(t *testing.T) {
	// 422 的 string_type 分支依赖 input 回显 NaN 字面量。
	py, ok := pyParseJSON([]byte(`{"model": NaN}`)).(map[string]any)["model"].(PyFloat)
	if !ok || !math.IsNaN(py.Value) {
		t.Fatalf("model 应为 PyFloat(NaN)：%T %v", py, py)
	}

	// 1e999 → Infinity；-1e999 → -Infinity；1e-999 下溢 → 0。
	arr, ok := pyParseJSON([]byte(`[1e999, -1e999, 1e-999]`)).([]any)
	if !ok || len(arr) != 3 {
		t.Fatalf("数组解析失败：%v", arr)
	}
	if f, ok := arr[0].(PyFloat); !ok || !math.IsInf(f.Value, 1) {
		t.Fatalf("1e999 应为 PyFloat(+Inf)：%T %v", arr[0], arr[0])
	}
	if f, ok := arr[1].(PyFloat); !ok || !math.IsInf(f.Value, -1) {
		t.Fatalf("-1e999 应为 PyFloat(-Inf)：%T %v", arr[1], arr[1])
	}
	if f, ok := arr[2].(float64); !ok || f != 0 {
		t.Fatalf("1e-999 应为 0：%T %v", arr[2], arr[2])
	}

	// 超出 float64 的整数字面量保留原文。
	big := "1"
	for i := 0; i < 400; i++ {
		big += "0"
	}
	pi, ok := pyParseJSON([]byte(`{"a": ` + big + `}`)).(map[string]any)["a"].(PyInt)
	if !ok || pi.Raw != big {
		t.Fatalf("大整数应为 PyInt 保留原文：%T %v", pi, pi)
	}

	// 普通数字仍为 float64（与 encoding/json 一致）。
	if f, ok := pyParseJSON([]byte(`{"a": 5}`)).(map[string]any)["a"].(float64); !ok || f != 5 {
		t.Fatalf("整数应为 float64：%T %v", f, f)
	}

	// 字符串：转义、代理项对。
	if s, ok := pyParseJSON([]byte(`"a\u0041\uD83D\uDE00\n\\"`)).(string); !ok || s != "aA😀\n\\" {
		t.Fatalf("字符串解码错误：%q", s)
	}

	// 深层嵌套容器里的常量。
	deep, ok := pyParseJSON([]byte(`{"x": [[{"y": Infinity}]]}`)).(map[string]any)
	if !ok {
		t.Fatalf("容器解析失败：%v", deep)
	}
	inner := deep["x"].([]any)[0].([]any)[0].(map[string]any)
	if f, ok := inner["y"].(PyFloat); !ok || !math.IsInf(f.Value, 1) {
		t.Fatalf("嵌套 Infinity 解析错误：%T %v", inner["y"], inner["y"])
	}
}
