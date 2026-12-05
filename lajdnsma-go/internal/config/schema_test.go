package config

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
)

func mustSpec(t *testing.T, name string) Spec {
	t.Helper()
	sp, ok := SpecByName[name]
	if !ok {
		t.Fatalf("SpecByName[%q] 不存在", name)
	}
	return sp
}

func TestSpecValidateLoaded(t *testing.T) {
	boolSpec := mustSpec(t, "FAKE_STREAMING")
	intSpec := mustSpec(t, "CONCURRENT_REQUESTS")     // min=1
	intMaxSpec := mustSpec(t, "DEBUG_MAX_RECORDS")    // min=1 max=10000
	intRangeSpec := mustSpec(t, "DEBUG_MAX_TOTAL_MB") // min=10 max=10240
	floatSpec := mustSpec(t, "FAKE_STREAMING_INTERVAL")
	strSpec := mustSpec(t, "PREFILL_FIX_PROMPT")
	listSpec := mustSpec(t, "PREFILL_FIX_MODELS")
	dictSpec := mustSpec(t, "MAX_THINKING_MODEL_LEVELS")
	objectSpec := mustSpec(t, "BASE_DIR")

	tests := []struct {
		name string
		spec Spec
		in   any
		want any
		ok   bool
	}{
		// ---- bool ----
		{name: "bool true", spec: boolSpec, in: true, want: true, ok: true},
		{name: "bool false", spec: boolSpec, in: false, want: false, ok: true},
		{name: "bool rejects string", spec: boolSpec, in: "true"},
		{name: "bool rejects int", spec: boolSpec, in: 1},
		{name: "bool rejects number", spec: boolSpec, in: float64(1)},
		{name: "bool rejects nil", spec: boolSpec, in: nil},

		// ---- int ----
		{name: "int from float64", spec: intSpec, in: float64(5), want: 5, ok: true},
		{name: "int min boundary", spec: intSpec, in: float64(1), want: 1, ok: true},
		{name: "int below min", spec: intSpec, in: float64(0)},
		{name: "int negative", spec: intSpec, in: float64(-1)},
		{name: "int rejects fraction", spec: intSpec, in: float64(1.5)},
		{name: "int rejects bool", spec: intSpec, in: true},
		{name: "int rejects string", spec: intSpec, in: "5"},
		{name: "int rejects nil", spec: intSpec, in: nil},
		{name: "int from json.Number", spec: intSpec, in: json.Number("42"), want: 42, ok: true},
		{name: "int json.Number fraction rejected", spec: intSpec, in: json.Number("42.0")},
		{name: "int json.Number exponent rejected", spec: intSpec, in: json.Number("1e3")},
		{name: "int json.Number garbage rejected", spec: intSpec, in: json.Number("abc")},
		{name: "int rejects float64 above 2^53", spec: intSpec, in: float64(1e20)},
		{name: "int json.Number below min rejected", spec: intSpec, in: json.Number("-1")},
		{name: "int max boundary", spec: intMaxSpec, in: float64(10000), want: 10000, ok: true},
		{name: "int above max", spec: intMaxSpec, in: float64(10001)},
		{name: "int min of range spec", spec: intRangeSpec, in: json.Number("10"), want: 10, ok: true},
		{name: "int below range min", spec: intRangeSpec, in: json.Number("9")},
		{name: "int above range max", spec: intRangeSpec, in: json.Number("10241")},

		// ---- float ----
		{name: "float from float64", spec: floatSpec, in: 0.5, want: 0.5, ok: true},
		{name: "float min boundary", spec: floatSpec, in: 0.0001, want: 0.0001, ok: true},
		{name: "float below min", spec: floatSpec, in: 0.00005},
		{name: "float from json.Number", spec: floatSpec, in: json.Number("2.5"), want: 2.5, ok: true},
		{name: "float rejects NaN", spec: floatSpec, in: math.NaN()},
		{name: "float rejects +Inf", spec: floatSpec, in: math.Inf(1)},
		{name: "float rejects -Inf", spec: floatSpec, in: math.Inf(-1)},
		{name: "float rejects string", spec: floatSpec, in: "1.5"},
		{name: "float rejects bool", spec: floatSpec, in: true},
		{name: "float rejects nil", spec: floatSpec, in: nil},

		// ---- str ----
		{name: "str value", spec: strSpec, in: "continue", want: "continue", ok: true},
		{name: "str empty", spec: strSpec, in: "", want: "", ok: true},
		{name: "str rejects number", spec: strSpec, in: float64(1)},
		{name: "str rejects bool", spec: strSpec, in: false},
		{name: "str rejects nil", spec: strSpec, in: nil},

		// ---- list ----
		{name: "list of strings", spec: listSpec, in: []any{"a", "b"}, want: []string{"a", "b"}, ok: true},
		{name: "list empty", spec: listSpec, in: []any{}, want: []string{}, ok: true},
		{name: "list rejects non-string item", spec: listSpec, in: []any{"a", float64(1)}},
		{name: "list rejects string", spec: listSpec, in: "a,b"},
		{name: "list rejects nil", spec: listSpec, in: nil},

		// ---- dict ----
		{
			name: "dict object", spec: dictSpec,
			in:   map[string]any{"gemini-2.5-pro": float64(2)},
			want: map[string]any{"gemini-2.5-pro": float64(2)}, ok: true,
		},
		{name: "dict empty", spec: dictSpec, in: map[string]any{}, want: map[string]any{}, ok: true},
		{name: "dict rejects array", spec: dictSpec, in: []any{"a"}},
		{name: "dict rejects typed map", spec: dictSpec, in: map[string]string{"a": "b"}},
		{name: "dict rejects nil", spec: dictSpec, in: nil},

		// ---- object（不可持久化，任何值都不接受） ----
		{name: "object rejects string", spec: objectSpec, in: "/tmp"},
		{name: "object rejects map", spec: objectSpec, in: map[string]any{"a": 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tt.spec.ValidateLoaded(tt.in)
			if ok != tt.ok {
				t.Fatalf("%s.ValidateLoaded(%#v) ok = %v, want %v (got %#v)", tt.spec.Name, tt.in, ok, tt.ok, got)
			}
			if !tt.ok {
				// 拒绝时返回值是零值（bool false / "" / nil map 等），以 ok 为准。
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("%s.ValidateLoaded(%#v) = %#v, want %#v", tt.spec.Name, tt.in, got, tt.want)
			}
		})
	}
}

func TestSpecNormalize(t *testing.T) {
	boolSpec := mustSpec(t, "FAKE_STREAMING")
	intSpec := mustSpec(t, "CONCURRENT_REQUESTS")
	floatSpec := mustSpec(t, "FAKE_STREAMING_INTERVAL")
	strSpec := mustSpec(t, "PREFILL_FIX_PROMPT")
	listSpec := mustSpec(t, "PREFILL_FIX_MODELS")
	dictSpec := mustSpec(t, "MAX_THINKING_MODEL_LEVELS")

	tests := []struct {
		name string
		spec Spec
		in   any
		want any
		ok   bool
	}{
		{name: "bool accepts bool", spec: boolSpec, in: true, want: true, ok: true},
		{name: "bool rejects string", spec: boolSpec, in: "true"},
		{name: "int accepts go int", spec: intSpec, in: 3, want: 3, ok: true},
		{name: "int accepts numeric string", spec: intSpec, in: "4", want: 4, ok: true},
		{name: "int accepts integral float", spec: intSpec, in: float64(5), want: 5, ok: true},
		{name: "int rejects fractional float", spec: intSpec, in: float64(1.5)},
		{name: "int rejects fractional string", spec: intSpec, in: "1.5"},
		{name: "int rejects bool", spec: intSpec, in: true},
		{name: "int rejects out of range", spec: intSpec, in: 0},
		{name: "int accepts int64", spec: intSpec, in: int64(6), want: 6, ok: true},
		{name: "int accepts json.Number", spec: intSpec, in: json.Number("7"), want: 7, ok: true},
		{name: "int accepts padded numeric string", spec: intSpec, in: " 6 ", want: 6, ok: true},
		{name: "int rejects json.Number fraction", spec: intSpec, in: json.Number("1.5")},
		{name: "float accepts numeric string", spec: floatSpec, in: "1.5", want: 1.5, ok: true},
		{name: "float accepts int", spec: floatSpec, in: 2, want: 2.0, ok: true},
		{name: "float rejects NaN", spec: floatSpec, in: math.NaN()},
		{name: "float rejects out of range", spec: floatSpec, in: 0.00001},
		{name: "float accepts json.Number", spec: floatSpec, in: json.Number("3.25"), want: 3.25, ok: true},
		{name: "float rejects non numeric string", spec: floatSpec, in: "abc"},
		{name: "float rejects bool", spec: floatSpec, in: true},
		{name: "str accepts string", spec: strSpec, in: "x", want: "x", ok: true},
		{name: "str rejects number", spec: strSpec, in: 1},
		{name: "list accepts []string", spec: listSpec, in: []string{"a"}, want: []string{"a"}, ok: true},
		{name: "list accepts []any", spec: listSpec, in: []any{"a", "b"}, want: []string{"a", "b"}, ok: true},
		{name: "list rejects mixed", spec: listSpec, in: []any{"a", 1}},
		{name: "list rejects []int", spec: listSpec, in: []int{1}},
		{name: "dict accepts map", spec: dictSpec, in: map[string]any{"a": 1}, want: map[string]any{"a": 1}, ok: true},
		{name: "dict rejects struct", spec: dictSpec, in: SearchConfig{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tt.spec.Normalize(tt.in)
			if ok != tt.ok {
				t.Fatalf("%s.Normalize(%#v) ok = %v, want %v (got %#v)", tt.spec.Name, tt.in, ok, tt.ok, got)
			}
			if !tt.ok {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("%s.Normalize(%#v) = %#v, want %#v", tt.spec.Name, tt.in, got, tt.want)
			}
		})
	}
}

func TestValidatePersisted(t *testing.T) {
	rejected := []string{
		"PASSWORD", "WEB_PASSWORD", "GEMINI_API_KEYS", "INVALID_API_KEYS",
		"GOOGLE_CREDENTIALS_JSON", "VERTEX_EXPRESS_API_KEY", "GITHUB_TOKEN",
		"STORAGE_DIR", "ENABLE_STORAGE", "BASE_DIR", "CREDENTIALS_DIR",
		"WHITELIST_MODELS", "BLOCKED_MODELS", "WHITELIST_USER_AGENT",
		"PUBLIC_MODE", "DASHBOARD_URL", "DEBUG_CAPTURE_DIR",
		"DASHBOARD_SESSION_TTL_DAYS", "ALLOWED_ORIGINS", "ALLOWED_ORIGINS_STR",
	}
	for _, name := range rejected {
		if ValidatePersisted(name) {
			t.Errorf("ValidatePersisted(%q) = true, want false（该项不可持久化）", name)
		}
	}

	accepted := []string{
		"KEY_ROTATION_STRATEGY", "FAKE_STREAMING", "FAKE_STREAMING_INTERVAL",
		"CONCURRENT_REQUESTS", "DEBUG_MAX_RECORDS", "PREFILL_FIX_MODELS",
		"search", "MAX_THINKING_MODEL_LEVELS", "DISABLED_API_KEYS", "PVP_KEY",
	}
	for _, name := range accepted {
		if !ValidatePersisted(name) {
			t.Errorf("ValidatePersisted(%q) = false, want true（该项可持久化）", name)
		}
	}

	// 未知名称放行，由调用方忽略（与 Python validate_persisted_value 一致）。
	for _, name := range []string{"NOT_A_SETTING", "legacy_option"} {
		if !ValidatePersisted(name) {
			t.Errorf("ValidatePersisted(%q) = false, want true（未知项应放行）", name)
		}
	}
}

func TestPersistable(t *testing.T) {
	got := Persistable()
	if len(got) == 0 {
		t.Fatal("Persistable() 为空")
	}
	want := make([]string, 0, len(got))
	for _, sp := range Specs {
		if sp.Persist {
			want = append(want, sp.Name)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Persistable() = %v, want %v", got, want)
	}
	seen := make(map[string]bool, len(got))
	for _, name := range got {
		if seen[name] {
			t.Errorf("Persistable() 含重复项 %q", name)
		}
		seen[name] = true
		if !ValidatePersisted(name) {
			t.Errorf("Persistable() 含不可持久化项 %q", name)
		}
		if !SpecByName[name].Persist {
			t.Errorf("Persistable() 项 %q 的 Spec.Persist 为 false", name)
		}
	}
	for _, name := range []string{"PASSWORD", "STORAGE_DIR", "ENABLE_STORAGE", "GEMINI_API_KEYS"} {
		if seen[name] {
			t.Errorf("Persistable() 不应包含 %q", name)
		}
	}
}

func TestSpecsTableConsistency(t *testing.T) {
	if len(SpecByName) != len(Specs) {
		t.Fatalf("SpecByName 有 %d 项，Specs 有 %d 项（可能存在重复 Name）", len(SpecByName), len(Specs))
	}
	settingsType := reflect.TypeOf(Settings{})
	for _, sp := range Specs {
		if sp.Name == "" {
			t.Error("存在 Name 为空的 Spec")
			continue
		}
		if _, ok := settingsType.FieldByName(sp.Field); !ok {
			t.Errorf("Spec %q 的 Field %q 在 Settings 结构体中不存在", sp.Name, sp.Field)
		}
		if sp.HasMin && sp.HasMax && sp.Min > sp.Max {
			t.Errorf("Spec %q 的 Min(%v) > Max(%v)", sp.Name, sp.Min, sp.Max)
		}
		if sp.Kind == KindInt {
			if sp.HasMin && sp.Min != math.Trunc(sp.Min) {
				t.Errorf("Spec %q 是 int 但 Min=%v 不是整数", sp.Name, sp.Min)
			}
			if sp.HasMax && sp.Max != math.Trunc(sp.Max) {
				t.Errorf("Spec %q 是 int 但 Max=%v 不是整数", sp.Name, sp.Max)
			}
		}
	}
}

func TestFieldName(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"PASSWORD", "Password"},
		{"search", "Search"},
		{"KEY_ROTATION_STRATEGY", "KeyRotationStrategy"},
		{"CONCURRENT_REQUESTS", "ConcurrentRequests"},
		{"MAX_EMPTY_RESPONSES", "MaxEmptyResponses"},
		{"FAKE_STREAMING_INTERVAL", "FakeStreamingInterval"},
		{"PREFILL_FIX_PROMPT", "PrefillFixPrompt"},
	}
	for _, tt := range tests {
		if got := FieldName(tt.in); got != tt.want {
			t.Errorf("FieldName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSpecGet(t *testing.T) {
	settings := &Settings{
		Password:         "pw",
		WhitelistModels:  []string{"m1"},
		PrefillFixModels: nil,
		Search:           SearchConfig{SearchMode: true, SearchPrompt: "sp"},
	}

	if got := mustSpec(t, "PASSWORD").Get(settings); got != "pw" {
		t.Errorf("PASSWORD.Get() = %#v, want %q", got, "pw")
	}
	if got := mustSpec(t, "WHITELIST_MODELS").Get(settings); !reflect.DeepEqual(got, []string{"m1"}) {
		t.Errorf("WHITELIST_MODELS.Get() = %#v, want [m1]", got)
	}
	if got := mustSpec(t, "PREFILL_FIX_MODELS").Get(settings); !reflect.DeepEqual(got, []string{}) {
		t.Errorf("PREFILL_FIX_MODELS.Get() 对 nil 切片应返回空切片，得到 %#v", got)
	}
	if got := mustSpec(t, "MAX_THINKING_MODEL_LEVELS").Get(settings); !reflect.DeepEqual(got, map[string]any{}) {
		t.Errorf("MAX_THINKING_MODEL_LEVELS.Get() 对 nil map 应返回空 map，得到 %#v", got)
	}
	if got := mustSpec(t, "search").Get(settings); !reflect.DeepEqual(got, SearchConfig{SearchMode: true, SearchPrompt: "sp"}) {
		t.Errorf("search.Get() = %#v, want SearchConfig{true, sp}", got)
	}
	if got := (Spec{Field: "NoSuchField"}).Get(settings); got != nil {
		t.Errorf("未知字段 Get() = %#v, want nil", got)
	}
}

func TestSpecSet(t *testing.T) {
	s := &Settings{}
	if !mustSpec(t, "CONCURRENT_REQUESTS").Set(s, 4) || s.ConcurrentRequests != 4 {
		t.Fatalf("Set(int) 失败: %#v", s.ConcurrentRequests)
	}
	if !mustSpec(t, "PREFILL_FIX_MODELS").Set(s, []string{"a"}) || !reflect.DeepEqual(s.PrefillFixModels, []string{"a"}) {
		t.Fatalf("Set(list) 失败: %#v", s.PrefillFixModels)
	}
	if mustSpec(t, "PREFILL_FIX_MODELS").Set(s, []any{"a"}) {
		t.Fatal("Set(list) 接受 []any，应当只接受 []string")
	}
	if !mustSpec(t, "MAX_THINKING_MODEL_LEVELS").Set(s, map[string]any{"a": 1}) {
		t.Fatal("Set(dict) 失败")
	}
	if !mustSpec(t, "search").Set(s, SearchConfig{SearchMode: true}) {
		t.Fatal("Set(search) 失败")
	}
	if !s.Search.SearchMode {
		t.Fatalf("Set(search) 未写入: %#v", s.Search)
	}
	if mustSpec(t, "search").Set(s, map[string]any{"search_mode": true}) {
		t.Fatal("Set(search) 接受 map，应当只接受 SearchConfig")
	}
	if !mustSpec(t, "PASSWORD").Set(s, "pw") || s.Password != "pw" {
		t.Fatal("Set(str) 失败")
	}
	if mustSpec(t, "FAKE_STREAMING").Set(s, "true") {
		t.Fatal("Set(bool) 接受 string，应当只接受已规范化的 bool")
	}
	if mustSpec(t, "CONCURRENT_REQUESTS").Set(s, nil) {
		t.Fatal("Set(int) 接受 nil")
	}
	// 注：Set 的标量分支使用 reflect 可转换性判断，Set(str, 1) 会把 1 当作 rune
	// 转成 "\x01" 并返回 true。生产路径只喂 ValidateLoaded/Normalize 的结果，
	// 因此不触发；此处不把该行为固化为契约。
}

// 保证 json.Number 的行为与 LoadPersisted 使用的解码方式一致（UseNumber）。
func TestValidateLoadedFromJSONDecoder(t *testing.T) {
	sp := mustSpec(t, "DEBUG_MAX_RECORDS")
	var parsed map[string]any
	dec := json.NewDecoder(strings.NewReader(`{"n": 321, "f": 3.5}`))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, ok := parsed["n"].(json.Number); !ok {
		t.Fatalf("UseNumber 未生效: %T", parsed["n"])
	}
	got, ok := sp.ValidateLoaded(parsed["n"])
	if !ok || got != 321 {
		t.Fatalf("ValidateLoaded(json.Number 321) = %#v, %v", got, ok)
	}
	if _, ok := sp.ValidateLoaded(parsed["f"]); ok {
		t.Fatal("ValidateLoaded 接受了小数")
	}
}
