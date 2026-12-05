package config

// 环境变量解析助手，逐条对应 app/config/schema.py 的 env_* 函数。

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

func envBool(name string, def bool) bool {
	raw, ok := os.LookupEnv(name)
	if !ok {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes":
		return true
	}
	return false
}

func envStr(name, def string, stripQuotes, stripSpace bool) string {
	raw := def
	if v, ok := os.LookupEnv(name); ok {
		raw = v
	}
	if stripSpace {
		raw = strings.TrimSpace(raw)
	}
	if stripQuotes {
		raw = strings.Trim(raw, "\"")
	}
	return raw
}

func envInt(name string, def int, min, max *int) int {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return def
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return def
	}
	if min != nil && v < *min {
		v = *min
	}
	if max != nil && v > *max {
		v = *max
	}
	return v
}

func envFloat(name string, def float64, min, max *float64) float64 {
	raw, ok := os.LookupEnv(name)
	if !ok || strings.TrimSpace(raw) == "" {
		return def
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return def
	}
	if min != nil && v < *min {
		v = *min
	}
	if max != nil && v > *max {
		v = *max
	}
	return v
}

func envCSVList(name string) []string {
	raw := os.Getenv(name)
	out := []string{}
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func envCSVSet(name string, lower bool) []string {
	items := envCSVList(name)
	if lower {
		for i := range items {
			items[i] = strings.ToLower(items[i])
		}
	}
	return items
}

// DecodeOrderedDict 把 JSON 对象解析为 map 加键的声明顺序。
//
// Python 的 dict 保持插入顺序，而 model_aliases 这类配置的顺序是有语义的
// （select_alias_model 取「第一个」匹配的通配模式）。Go 的 map 无序，因此
// 解析时额外记录一份键序。返回值语义与 envJSONDict 一致：解析失败时返回
// 空 map 与空序，不报错。
func DecodeOrderedDict(raw []byte) (map[string]any, []string) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return map[string]any{}, nil
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return map[string]any{}, nil
	}
	out := map[string]any{}
	order := make([]string, 0, 8)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return map[string]any{}, nil
		}
		key, ok := keyTok.(string)
		if !ok {
			return map[string]any{}, nil
		}
		var value any
		if err := dec.Decode(&value); err != nil {
			return map[string]any{}, nil
		}
		// 与 Python json.loads 一致：重复键保留首次出现的位置、取最后一次的值。
		if _, dup := out[key]; !dup {
			order = append(order, key)
		}
		out[key] = value
	}
	if _, err := dec.Token(); err != nil { // 收尾的 '}'
		return map[string]any{}, nil
	}
	// 与 envJSONDict 的 json.Unmarshal 语义保持一致：拒绝尾随内容。
	if _, err := dec.Token(); err != io.EOF {
		return map[string]any{}, nil
	}
	return out, order
}

// envJSONDictOrdered 读取 JSON 对象型环境变量，同时返回键的声明顺序。
func envJSONDictOrdered(name string, stripKeys bool) (map[string]any, []string) {
	raw := os.Getenv(name)
	if raw == "" {
		raw = "{}"
	}
	values, order := DecodeOrderedDict([]byte(raw))
	if !stripKeys {
		return values, order
	}
	out := make(map[string]any, len(values))
	trimmed := make([]string, 0, len(order))
	for _, k := range order {
		key := strings.TrimSpace(k)
		if key == "" {
			continue
		}
		out[key] = values[k]
		trimmed = append(trimmed, key)
	}
	return out, trimmed
}

func envJSONDict(name string, stripKeys bool) map[string]any {
	raw := os.Getenv(name)
	if raw == "" {
		raw = "{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return map[string]any{}
	}
	m, ok := parsed.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	if stripKeys {
		out := make(map[string]any, len(m))
		for k, v := range m {
			if k = strings.TrimSpace(k); k != "" {
				out[k] = v
			}
		}
		return out
	}
	return m
}

func intPtr(v int) *int           { return &v }
func floatPtr(v float64) *float64 { return &v }
