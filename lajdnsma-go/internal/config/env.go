package config

// 环境变量解析助手，逐条对应 app/config/schema.py 的 env_* 函数。

import (
	"encoding/json"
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
