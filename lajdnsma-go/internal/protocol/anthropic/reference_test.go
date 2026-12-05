package anthropic

import (
	"context"
	"encoding/json"
	"os"
	"testing"
)

func TestConvertRequestMatchesPythonReference(t *testing.T) {
	raw, err := os.ReadFile("testdata/claude_request.json")
	if err != nil {
		t.Fatalf("read payload: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	req, err := ConvertRequest(context.Background(), payload)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	got, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	wantRaw, err := os.ReadFile("testdata/claude_request_want.json")
	if err != nil {
		t.Fatalf("read want: %v", err)
	}
	var gotAny, wantAny any
	_ = json.Unmarshal(got, &gotAny)
	_ = json.Unmarshal(wantRaw, &wantAny)
	// Go 结构体用 omitempty 省略零值/null，Python 的 model_dump 会输出 null；
	// 比较前统一去掉 null 字段（语义等价）。
	gotAny = normalizeValue(gotAny)
	wantAny = normalizeValue(wantAny)
	gotJSON, _ := json.MarshalIndent(gotAny, "", "  ")
	wantJSON, _ := json.MarshalIndent(wantAny, "", "  ")
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("mismatch\n--- got ---\n%s\n--- want ---\n%s", gotJSON, wantJSON)
	}
}

// normalizeValue 递归删除 null 字段、把数字统一成 float64，
// 并补齐 Go 结构体因 omitempty 省略的布尔默认值（Python 的 model_dump 总会输出）。
func normalizeValue(v any) any {
	switch value := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(value))
		for k, item := range value {
			if item == nil {
				continue
			}
			out[k] = normalizeValue(item)
		}
		if _, ok := out["expose_reasoning"]; !ok {
			out["expose_reasoning"] = false
		}
		return out
	case []any:
		out := make([]any, 0, len(value))
		for _, item := range value {
			out = append(out, normalizeValue(item))
		}
		return out
	case int:
		return float64(value)
	case int64:
		return float64(value)
	}
	return v
}
