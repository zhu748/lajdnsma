package gemini

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/messages"
)

// testdata/gemini_request_want.json 由 testdata/gen_reference.py 调用真实 Python
// 实现（GeminiClient._convert_request_data）生成，用于逐字段比对请求体。
type referenceFile map[string]struct {
	Input struct {
		FormatType string         `json:"format_type"`
		APIVersion string         `json:"api_version"`
		Payload    map[string]any `json:"payload"`
	} `json:"input"`
	Want struct {
		APIVersion string         `json:"api_version"`
		Model      string         `json:"model"`
		Body       map[string]any `json:"body"`
	} `json:"want"`
}

func loadReference(t *testing.T) referenceFile {
	t.Helper()
	path := filepath.Join("testdata", "gemini_request_want.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取基准文件失败: %v", err)
	}
	var ref referenceFile
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatalf("解析基准文件失败: %v", err)
	}
	return ref
}

// setupReferenceEnv 固定所有会影响请求体的配置（与 gen_reference.py 保持一致）。
func setupReferenceEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"PASSWORD":              "test-password",
		"RANDOM_STRING":         "false",
		"ENABLE_THINKING":       "true",
		"MAX_THINKING":          "true",
		"PREFILL_FIX":           "false",
		"SAFETY_MODE":           "default",
		"SEARCH_MODE":           "false",
		"ENABLE_VERTEX":         "false",
		"ENABLE_VERTEX_EXPRESS": "false",
	} {
		t.Setenv(k, v)
	}
	config.Set(config.Load())
	PrepareRequestMessages = messages.PrepareRequestMessagesCtx
	ConvertMessagesFull = func(msgs []map[string]any, useSystemPrompt bool, model string, skipRandomString bool) ([]map[string]any, map[string]any, string, error) {
		return messages.ConvertOpenAIMessagesWithOptions(msgs, messages.SettingsConvertOptions(context.Background(), useSystemPrompt, model, skipRandomString))
	}
	ConvertMessages = messages.ConvertOpenAIMessages
}

// buildGoRequest 把基准里的输入转成 Go 侧请求对象。
func buildGoRequest(t *testing.T, input struct {
	FormatType string         `json:"format_type"`
	APIVersion string         `json:"api_version"`
	Payload    map[string]any `json:"payload"`
}) *core.Request {
	t.Helper()
	if input.FormatType == "gemini" {
		model, _ := input.Payload["model"].(string)
		if model == "" {
			model = "gemini-2.5-flash"
		}
		payload := make(map[string]any, len(input.Payload))
		for k, v := range input.Payload {
			payload[k] = v
		}
		delete(payload, "model")
		return core.NewGeminiRequest(payload, model, false, input.APIVersion)
	}
	raw, err := json.Marshal(input.Payload)
	if err != nil {
		t.Fatalf("序列化输入失败: %v", err)
	}
	var chat core.ChatCompletionRequest
	if err := json.Unmarshal(raw, &chat); err != nil {
		t.Fatalf("解析 ChatCompletionRequest 失败: %v", err)
	}
	return core.NewOpenAIRequest(&chat)
}

func TestBuildRequestMatchesPython(t *testing.T) {
	setupReferenceEnv(t)
	ref := loadReference(t)
	if len(ref) == 0 {
		t.Fatal("基准文件为空")
	}
	client := NewClientForKey("AIzaSyTESTKEYTESTKEYTESTKEYTESTKEYTES")
	for name, tc := range ref {
		t.Run(name, func(t *testing.T) {
			req := buildGoRequest(t, tc.Input)
			built, err := client.Build(context.Background(), req, "AIzaSyTESTKEYTESTKEYTESTKEYTESTKEYTES")
			if err != nil {
				t.Fatalf("Build 失败: %v", err)
			}
			if built.APIVersion != tc.Want.APIVersion {
				t.Errorf("api_version 不一致: got %q want %q", built.APIVersion, tc.Want.APIVersion)
			}
			if built.Model != tc.Want.Model {
				t.Errorf("model 不一致: got %q want %q", built.Model, tc.Want.Model)
			}
			got := normalizeJSON(t, built.Body)
			want := normalizeJSON(t, tc.Want.Body)
			if !reflect.DeepEqual(got, want) {
				gotJSON, _ := json.MarshalIndent(got, "", "  ")
				wantJSON, _ := json.MarshalIndent(want, "", "  ")
				t.Fatalf("请求体不一致\n--- got ---\n%s\n--- want ---\n%s", gotJSON, wantJSON)
			}
		})
	}
}

// normalizeJSON 往返一次 generic JSON，抹平 int/float64 与类型差异。
func normalizeJSON(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	return out
}
