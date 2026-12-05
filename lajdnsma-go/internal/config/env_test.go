package config

import (
	"math"
	"os"
	"reflect"
	"testing"
)

// unsetEnv 删除环境变量并在测试结束后恢复原值（t.Setenv 只能设置，不能删除）。
func unsetEnv(t *testing.T, key string) {
	t.Helper()
	old, ok := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("os.Unsetenv(%q): %v", key, err)
	}
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, old)
			return
		}
		_ = os.Unsetenv(key)
	})
}

func TestEnvBool(t *testing.T) {
	const key = "LAJ_TEST_ENV_BOOL"
	tests := []struct {
		name  string
		value string
		set   bool
		def   bool
		want  bool
	}{
		{name: "unset uses default true", def: true, want: true},
		{name: "unset uses default false", def: false, want: false},
		{name: "true", value: "true", set: true, want: true},
		{name: "TRUE with spaces", value: "  TRUE  ", set: true, want: true},
		{name: "1", value: "1", set: true, want: true},
		{name: "yes", value: "yes", set: true, want: true},
		{name: "false", value: "false", set: true, def: true, want: false},
		{name: "0", value: "0", set: true, def: true, want: false},
		{name: "no", value: "no", set: true, def: true, want: false},
		{name: "empty string is false", value: "", set: true, def: true, want: false},
		{name: "garbage is false", value: "on", set: true, def: true, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			} else {
				unsetEnv(t, key)
			}
			if got := envBool(key, tt.def); got != tt.want {
				t.Fatalf("envBool(%q=%q, %v) = %v, want %v", key, tt.value, tt.def, got, tt.want)
			}
		})
	}
}

func TestEnvStr(t *testing.T) {
	const key = "LAJ_TEST_ENV_STR"
	tests := []struct {
		name        string
		value       string
		set         bool
		def         string
		stripQuotes bool
		stripSpace  bool
		want        string
	}{
		{name: "unset returns default", def: "def", want: "def"},
		{name: "set empty overrides default", set: true, def: "def", want: ""},
		{name: "plain", value: "abc", set: true, want: "abc"},
		{name: "strip space only", value: "  abc  ", set: true, stripSpace: true, want: "abc"},
		{name: "strip quotes only", value: `"abc"`, set: true, stripQuotes: true, want: "abc"},
		{name: "strip space then quotes", value: `  "abc"  `, set: true, stripQuotes: true, stripSpace: true, want: "abc"},
		{name: "quotes only keep inner spaces", value: `" a b "`, set: true, stripQuotes: true, want: " a b "},
		{name: "space only keeps inner quotes", value: ` "a b" `, set: true, stripSpace: true, want: `"a b"`},
		{name: "multiple quotes trimmed", value: `""abc""`, set: true, stripQuotes: true, want: "abc"},
		{name: "unbalanced quote trimmed", value: `"abc`, set: true, stripQuotes: true, want: "abc"},
		{name: "no strip keeps everything", value: " a b ", set: true, want: " a b "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			} else {
				unsetEnv(t, key)
			}
			if got := envStr(key, tt.def, tt.stripQuotes, tt.stripSpace); got != tt.want {
				t.Fatalf("envStr(%q=%q) = %q, want %q", key, tt.value, got, tt.want)
			}
		})
	}
}

func TestEnvInt(t *testing.T) {
	const key = "LAJ_TEST_ENV_INT"
	one, ten, zero := 1, 10, 0
	tests := []struct {
		name  string
		value string
		set   bool
		def   int
		min   *int
		max   *int
		want  int
	}{
		{name: "unset returns default", def: 42, min: &one, max: &ten, want: 42},
		{name: "empty returns default", value: "", set: true, def: 42, min: &one, max: &ten, want: 42},
		{name: "blank returns default", value: "   ", set: true, def: 42, min: &one, max: &ten, want: 42},
		{name: "invalid returns default", value: "abc", set: true, def: 42, want: 42},
		{name: "float text returns default", value: "5.5", set: true, def: 42, want: 42},
		{name: "in range", value: "5", set: true, min: &one, max: &ten, want: 5},
		{name: "trimmed", value: " 7 ", set: true, want: 7},
		{name: "plus sign", value: "+8", set: true, want: 8},
		{name: "below min clamped", value: "0", set: true, min: &one, want: 1},
		{name: "negative clamped", value: "-3", set: true, min: &zero, want: 0},
		{name: "above max clamped", value: "11", set: true, max: &ten, want: 10},
		{name: "min boundary", value: "1", set: true, min: &one, want: 1},
		{name: "max boundary", value: "10", set: true, max: &ten, want: 10},
		{name: "no bounds keeps negative", value: "-9", set: true, want: -9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			} else {
				unsetEnv(t, key)
			}
			if got := envInt(key, tt.def, tt.min, tt.max); got != tt.want {
				t.Fatalf("envInt(%q=%q, def=%d) = %d, want %d", key, tt.value, tt.def, got, tt.want)
			}
		})
	}
}

func TestEnvFloat(t *testing.T) {
	const key = "LAJ_TEST_ENV_FLOAT"
	lo, hi := 0.05, 5.0
	zero := 0.0
	tests := []struct {
		name  string
		value string
		set   bool
		def   float64
		min   *float64
		max   *float64
		want  float64
	}{
		{name: "unset returns default", def: 1.5, want: 1.5},
		{name: "empty returns default", value: "", set: true, def: 1.5, want: 1.5},
		{name: "blank returns default", value: "  ", set: true, def: 1.5, want: 1.5},
		{name: "invalid returns default", value: "abc", set: true, def: 1.5, want: 1.5},
		{name: "NaN returns default", value: "NaN", set: true, def: 1.5, want: 1.5},
		{name: "Inf returns default", value: "Inf", set: true, def: 1.5, want: 1.5},
		{name: "negative Inf returns default", value: "-Inf", set: true, def: 1.5, want: 1.5},
		{name: "plain", value: "2.5", set: true, want: 2.5},
		{name: "trimmed", value: " 3.25 ", set: true, want: 3.25},
		{name: "exponent", value: "2.5e2", set: true, want: 250},
		{name: "below min clamped", value: "0.001", set: true, min: &lo, want: 0.05},
		{name: "negative clamped", value: "-0.5", set: true, min: &zero, want: 0},
		{name: "above max clamped", value: "9.5", set: true, max: &hi, want: 5},
		{name: "no bounds keeps negative", value: "-4.5", set: true, want: -4.5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			} else {
				unsetEnv(t, key)
			}
			if got := envFloat(key, tt.def, tt.min, tt.max); got != tt.want {
				t.Fatalf("envFloat(%q=%q, def=%v) = %v, want %v", key, tt.value, tt.def, got, tt.want)
			}
		})
	}
}

func TestEnvCSVList(t *testing.T) {
	const key = "LAJ_TEST_ENV_CSV_LIST"
	tests := []struct {
		name  string
		value string
		set   bool
		want  []string
	}{
		{name: "unset yields empty non-nil slice", want: []string{}},
		{name: "empty yields empty", value: "", set: true, want: []string{}},
		{name: "single", value: "a", set: true, want: []string{"a"}},
		{name: "trim and drop empties", value: " a , b ,, c ", set: true, want: []string{"a", "b", "c"}},
		{name: "only separators", value: ",,,", set: true, want: []string{}},
		{name: "case preserved", value: "Firefox, CURL", set: true, want: []string{"Firefox", "CURL"}},
		{name: "duplicates preserved", value: "a,,a", set: true, want: []string{"a", "a"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			} else {
				unsetEnv(t, key)
			}
			got := envCSVList(key)
			if got == nil {
				t.Fatalf("envCSVList(%q) returned nil, want non-nil empty slice", key)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("envCSVList(%q=%q) = %#v, want %#v", key, tt.value, got, tt.want)
			}
		})
	}
}

func TestEnvCSVSet(t *testing.T) {
	const key = "LAJ_TEST_ENV_CSV_SET"
	tests := []struct {
		name  string
		value string
		set   bool
		lower bool
		want  []string
	}{
		{name: "unset yields empty", want: []string{}},
		{name: "no lower", value: "A, B", set: true, want: []string{"A", "B"}},
		{name: "lower", value: "A, B", set: true, lower: true, want: []string{"a", "b"}},
		{name: "trim then lower", value: "  Firefox  ,  CURL ", set: true, lower: true, want: []string{"firefox", "curl"}},
		{name: "empty entries dropped", value: " ,x, ", set: true, want: []string{"x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			} else {
				unsetEnv(t, key)
			}
			got := envCSVSet(key, tt.lower)
			if got == nil {
				t.Fatalf("envCSVSet(%q) returned nil, want non-nil empty slice", key)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("envCSVSet(%q=%q, lower=%v) = %#v, want %#v", key, tt.value, tt.lower, got, tt.want)
			}
		})
	}
}

func TestEnvJSONDict(t *testing.T) {
	const key = "LAJ_TEST_ENV_JSON_DICT"
	tests := []struct {
		name      string
		value     string
		set       bool
		stripKeys bool
		want      map[string]any
	}{
		{name: "unset yields empty map", want: map[string]any{}},
		{name: "empty yields empty map", value: "", set: true, want: map[string]any{}},
		{name: "invalid json yields empty map", value: "{not json", set: true, want: map[string]any{}},
		{name: "array yields empty map", value: "[1,2]", set: true, want: map[string]any{}},
		{name: "json null yields empty map", value: "null", set: true, want: map[string]any{}},
		{name: "scalar yields empty map", value: `"text"`, set: true, want: map[string]any{}},
		{
			name:  "object values preserved",
			value: `{"a":1,"b":"x","c":true,"d":{"e":2}}`,
			set:   true,
			want: map[string]any{
				"a": float64(1),
				"b": "x",
				"c": true,
				"d": map[string]any{"e": float64(2)},
			},
		},
		{
			name:      "strip keys trims and drops empty",
			value:     `{" a ":1,"":2," b":3}`,
			set:       true,
			stripKeys: true,
			want:      map[string]any{"a": float64(1), "b": float64(3)},
		},
		{
			name:  "no strip keeps raw keys",
			value: `{" a ":1,"":2}`,
			set:   true,
			want:  map[string]any{" a ": float64(1), "": float64(2)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set {
				t.Setenv(key, tt.value)
			} else {
				unsetEnv(t, key)
			}
			got := envJSONDict(key, tt.stripKeys)
			if got == nil {
				t.Fatalf("envJSONDict(%q) returned nil, want non-nil empty map", key)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("envJSONDict(%q=%q, strip=%v) = %#v, want %#v", key, tt.value, tt.stripKeys, got, tt.want)
			}
		})
	}
}

// TestEnvFloatSpecialValues 确保非有限浮点永远不会被接受为配置值。
func TestEnvFloatSpecialValues(t *testing.T) {
	const key = "LAJ_TEST_ENV_FLOAT_SPECIAL"
	for _, raw := range []string{"NaN", "nan", "Inf", "+Inf", "-Inf", "Infinity"} {
		t.Run(raw, func(t *testing.T) {
			t.Setenv(key, raw)
			got := envFloat(key, 7.5, nil, nil)
			if math.IsInf(got, 0) || math.IsNaN(got) {
				t.Fatalf("envFloat(%q=%q) = %v, want fallback default 7.5", key, raw, got)
			}
			if got != 7.5 {
				t.Fatalf("envFloat(%q=%q) = %v, want 7.5", key, raw, got)
			}
		})
	}
}

func TestDecodeOrderedDict(t *testing.T) {
	values, order := DecodeOrderedDict([]byte(`{"zzz":"1","aaa":"2","mmm":{"k":true}}`))
	assertSliceEqual(t, "order", order, []string{"zzz", "aaa", "mmm"})
	if values["zzz"] != "1" || values["aaa"] != "2" {
		t.Fatalf("values = %v", values)
	}
	inner, _ := values["mmm"].(map[string]any)
	if inner["k"] != true {
		t.Fatalf("nested value = %v", values["mmm"])
	}

	// 与 Python json.loads 一致：重复键保留首次位置、取最后一次的值。
	dupValues, dupOrder := DecodeOrderedDict([]byte(`{"a":1,"b":2,"a":3}`))
	assertSliceEqual(t, "duplicate order", dupOrder, []string{"a", "b"})
	if dupValues["a"] != float64(3) {
		t.Fatalf("duplicate value = %v", dupValues["a"])
	}

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"空输入", ``},
		{"数组", `[1,2]`},
		{"标量", `"x"`},
		{"尾随内容", `{"a":1}{"b":2}`},
		{"语法错误", `{"a":}`},
	} {
		if _, got := DecodeOrderedDict([]byte(tc.raw)); len(got) != 0 {
			t.Errorf("%s: order = %v, want 空", tc.name, got)
		}
	}
}
