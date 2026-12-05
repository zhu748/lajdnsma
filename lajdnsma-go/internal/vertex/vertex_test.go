// 本文件覆盖 internal/vertex 的纯逻辑部分：JWT 断言构造、模型名解析、
// 请求体转换、原生工具映射与伪流式分块拼装。全部离线，不访问网络。

package vertex

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

// generateTestKey 生成 2048 位测试密钥并返回 PEM 文本。
func generateTestKey(t *testing.T) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	block := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	return key, string(pem.EncodeToMemory(block))
}

func TestSignJWTClaimsAndSignature(t *testing.T) {
	key, pemText := generateTestKey(t)
	credential := &Credential{
		ProjectID:     "test-project",
		ClientEmail:   "svc@test-project.iam.gserviceaccount.com",
		PrivateKeyPEM: pemText,
		TokenURI:      "https://oauth2.googleapis.com/token",
	}
	now := time.Unix(1700000000, 0)
	assertion, err := credential.signJWT(now)
	if err != nil {
		t.Fatalf("signJWT: %v", err)
	}
	parts := strings.Split(assertion, ".")
	if len(parts) != 3 {
		t.Fatalf("assertion must have 3 segments, got %d", len(parts))
	}

	decode := func(segment string) map[string]any {
		raw, decodeErr := base64.RawURLEncoding.DecodeString(segment)
		if decodeErr != nil {
			t.Fatalf("decode segment: %v", decodeErr)
		}
		payload := map[string]any{}
		if unmarshalErr := json.Unmarshal(raw, &payload); unmarshalErr != nil {
			t.Fatalf("unmarshal segment: %v", unmarshalErr)
		}
		return payload
	}

	header := decode(parts[0])
	if header["alg"] != "RS256" || header["typ"] != "JWT" {
		t.Fatalf("unexpected header: %v", header)
	}

	claims := decode(parts[1])
	expectations := map[string]any{
		"iss":   "svc@test-project.iam.gserviceaccount.com",
		"scope": "https://www.googleapis.com/auth/cloud-platform",
		"aud":   "https://oauth2.googleapis.com/token",
		"iat":   float64(1700000000),
		"exp":   float64(1700000000 + 3600),
	}
	for name, want := range expectations {
		if got := claims[name]; got != want {
			t.Errorf("claim %s = %v, want %v", name, got, want)
		}
	}

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("decode signature: %v", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
		t.Fatalf("signature must verify: %v", err)
	}
}

func TestParseModelRequest(t *testing.T) {
	tests := []struct {
		model    string
		want     ModelRequestFlags
		baseName string
	}{
		{model: "gemini-2.5-pro", baseName: "gemini-2.5-pro"},
		{model: "gemini-2.5-pro-auto", baseName: "gemini-2.5-pro", want: ModelRequestFlags{IsAutoModel: true}},
		{model: "gemini-2.5-pro-search", baseName: "gemini-2.5-pro", want: ModelRequestFlags{IsGroundedSearch: true}},
		{model: "gemini-2.5-pro-encrypt", baseName: "gemini-2.5-pro", want: ModelRequestFlags{IsEncryptedModel: true}},
		{model: "gemini-2.5-pro-encrypt-full", baseName: "gemini-2.5-pro", want: ModelRequestFlags{IsEncryptedFullModel: true}},
		{
			model:    "gemini-2.5-flash-preview-04-17-nothinking",
			baseName: "gemini-2.5-flash-preview-04-17",
			want:     ModelRequestFlags{IsNothinkingModel: true},
		},
		{
			model:    "gemini-2.5-pro-preview-06-05-max",
			baseName: "gemini-2.5-pro-preview-06-05",
			want:     ModelRequestFlags{IsMaxThinkingModel: true},
		},
		{
			model:    "[EXPRESS] gemini-2.5-pro",
			baseName: "gemini-2.5-pro",
			want:     ModelRequestFlags{IsExpressModelRequest: true},
		},
		{
			model:    "[PAY]gemini-2.5-pro",
			baseName: "gemini-2.5-pro",
			want:     ModelRequestFlags{},
		},
		{
			model:    "[PAY]gemini-2.5-pro-openai",
			baseName: "gemini-2.5-pro",
			want:     ModelRequestFlags{IsOpenAIDirectModel: true},
		},
		{
			model:    "gemini-2.5-pro-exp-03-25-openai",
			baseName: "gemini-2.5-pro-exp-03-25",
			want:     ModelRequestFlags{IsOpenAIDirectModel: true},
		},
		{
			// 没有 [PAY] / -exp- 标记时 Python 不认为是 OpenAI 直连模型，后缀原样保留。
			model:    "gemini-2.5-pro-openai",
			baseName: "gemini-2.5-pro-openai",
			want:     ModelRequestFlags{},
		},
	}
	for _, testCase := range tests {
		flags := ParseModelRequest(testCase.model)
		if flags.BaseModelName != testCase.baseName {
			t.Errorf("ParseModelRequest(%q).BaseModelName = %q, want %q",
				testCase.model, flags.BaseModelName, testCase.baseName)
		}
		if flags.IsOpenAIDirectModel != testCase.want.IsOpenAIDirectModel ||
			flags.IsAutoModel != testCase.want.IsAutoModel ||
			flags.IsGroundedSearch != testCase.want.IsGroundedSearch ||
			flags.IsEncryptedModel != testCase.want.IsEncryptedModel ||
			flags.IsEncryptedFullModel != testCase.want.IsEncryptedFullModel ||
			flags.IsNothinkingModel != testCase.want.IsNothinkingModel ||
			flags.IsMaxThinkingModel != testCase.want.IsMaxThinkingModel ||
			flags.IsExpressModelRequest != testCase.want.IsExpressModelRequest {
			t.Errorf("ParseModelRequest(%q) flags = %+v, want %+v", testCase.model, flags, testCase.want)
		}
	}
}

func TestValidateSpecialVariants(t *testing.T) {
	tests := []struct {
		model   string
		wantErr bool
	}{
		{model: "gemini-2.5-flash-preview-04-17-nothinking"},
		{model: "gemini-2.5-pro-preview-06-05-max"},
		{model: "gemini-2.5-pro-nothinking", wantErr: true},
		{model: "gemini-2.5-pro-max", wantErr: true},
	}
	for _, testCase := range tests {
		flags := ParseModelRequest(testCase.model)
		err := validateSpecialVariants(testCase.model, flags)
		if (err != nil) != testCase.wantErr {
			t.Errorf("validateSpecialVariants(%q) error = %v, wantErr %v", testCase.model, err, testCase.wantErr)
		}
	}
}

func TestObfuscateWordAndDeobfuscate(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "gemini", want: "gem♩ini"},
		{input: "a", want: "a"},
		{input: "", want: ""},
		{input: "中文", want: "中♩文"},
	}
	for _, testCase := range tests {
		if got := obfuscateWord(testCase.input); got != testCase.want {
			t.Errorf("obfuscateWord(%q) = %q, want %q", testCase.input, got, testCase.want)
		}
	}
	if got := deobfuscateText("gem♩ini 2♩.5♩-p♩ro"); got != "gemini 2.5-pro" {
		t.Errorf("deobfuscateText = %q", got)
	}
}

func TestBuildGenerateContentRequest(t *testing.T) {
	contents := []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}
	genConfig := map[string]any{
		"temperature":          0.5,
		"max_output_tokens":    256,
		"top_p":                0.9,
		"system_instruction":   "be nice",
		"thinking_config":      map[string]any{"thinking_budget": 1024},
		"tools":                []any{map[string]any{"google_search": map[string]any{}}},
		"tool_config":          map[string]any{"function_calling_config": map[string]any{"mode": "ANY"}},
		"response_mime_type":   "application/json",
		"stop_sequences":       []any{"STOP"},
		"safety_settings":      []any{},
		"candidate_count":      1,
		"presence_penalty":     0.1,
		"frequency_penalty":    0.2,
		"response_json_schema": map[string]any{"type": "object"},
		"nil_option":           nil,
	}
	body := buildGenerateContentRequest(contents, genConfig)

	if body["contents"] == nil {
		t.Fatal("contents must be present")
	}
	systemInstruction := core.AsMap(body["systemInstruction"])
	parts := core.GetSlice(systemInstruction, "parts")
	if len(parts) != 1 || core.GetString(core.AsMap(parts[0]), "text") != "be nice" {
		t.Fatalf("systemInstruction = %v", body["systemInstruction"])
	}
	tools := core.GetSlice(body, "tools")
	if len(tools) != 1 {
		t.Fatalf("tools = %v", body["tools"])
	}
	toolConfig := core.AsMap(body["toolConfig"])
	if core.GetString(core.AsMap(toolConfig["functionCallingConfig"]), "mode") != "ANY" {
		t.Fatalf("toolConfig = %v", body["toolConfig"])
	}
	generation := core.AsMap(body["generationConfig"])
	wants := map[string]any{
		"temperature":        0.5,
		"maxOutputTokens":    256,
		"topP":               0.9,
		"responseMimeType":   "application/json",
		"candidateCount":     1,
		"presencePenalty":    0.1,
		"frequencyPenalty":   0.2,
		"responseJsonSchema": map[string]any{"type": "object"},
	}
	for key, want := range wants {
		if got := generation[key]; !jsonEqual(got, want) {
			t.Errorf("generationConfig[%s] = %v, want %v", key, got, want)
		}
	}
	if _, exists := generation["nil_option"]; exists {
		t.Error("nil options must be dropped")
	}
	if _, exists := body["automatic_function_calling"]; exists {
		t.Error("SDK-only options must not leak into the REST body")
	}
}

func TestNativeRequestOptions(t *testing.T) {
	request := &core.ChatCompletionRequest{
		Model: "gemini-2.5-pro",
		Tools: []map[string]any{{
			"type": "function",
			"function": map[string]any{
				"name":        "get_weather",
				"description": "weather lookup",
				"parameters":  map[string]any{"type": "object"},
			},
		}},
		ToolChoice:      "required",
		ResponseFormat:  map[string]any{"type": "json_object"},
		ReasoningEffort: "medium",
		ExposeReasoning: true,
	}
	options, err := nativeRequestOptions(request)
	if err != nil {
		t.Fatalf("nativeRequestOptions: %v", err)
	}

	tools := core.GetSlice(options, "tools")
	if len(tools) != 1 {
		t.Fatalf("tools = %v", options["tools"])
	}
	declarations := core.GetSlice(core.AsMap(tools[0]), "functionDeclarations")
	if len(declarations) != 1 {
		t.Fatalf("functionDeclarations = %v", tools[0])
	}
	declaration := core.AsMap(declarations[0])
	if core.GetString(declaration, "name") != "get_weather" {
		t.Errorf("declaration name = %v", declaration["name"])
	}
	if _, exists := declaration["parametersJsonSchema"]; !exists {
		t.Error("parametersJsonSchema must be present")
	}
	if core.AsMap(options["automatic_function_calling"])["disable"] != true {
		t.Error("automatic_function_calling must be disabled")
	}

	toolConfig := core.AsMap(options["tool_config"])
	mode := core.GetString(core.AsMap(toolConfig["function_calling_config"]), "mode")
	if mode != "ANY" {
		t.Errorf("tool mode = %q, want ANY", mode)
	}
	if options["response_mime_type"] != "application/json" {
		t.Errorf("response_mime_type = %v", options["response_mime_type"])
	}
	thinking := core.AsMap(options["thinking_config"])
	if thinking["thinking_budget"] != 8192 || thinking["include_thoughts"] != true {
		t.Errorf("thinking_config = %v", thinking)
	}
}

func TestNativeRequestOptionsRejectsUnknownTool(t *testing.T) {
	request := &core.ChatCompletionRequest{
		Model: "gemini-2.5-pro",
		Tools: []map[string]any{{"type": "google_search"}},
	}
	if _, err := nativeRequestOptions(request); err == nil {
		t.Fatal("expected error for non-function tool")
	}
	if _, err := nativeRequestOptions(&core.ChatCompletionRequest{
		Model:      "gemini-2.5-pro",
		ToolChoice: "required",
	}); err == nil {
		t.Fatal("expected error for tool_choice without tools")
	}
}

func TestCandidateToolCalls(t *testing.T) {
	candidate := map[string]any{
		"content": map[string]any{"parts": []any{
			map[string]any{"text": "hello"},
			map[string]any{"functionCall": map[string]any{"name": "lookup", "args": map[string]any{"q": "x"}}},
			map[string]any{"functionCall": map[string]any{"name": "noop", "args": map[string]any{}}},
		}},
	}
	offset := 0
	calls := candidateToolCalls(candidate, &offset)
	if len(calls) != 2 {
		t.Fatalf("tool calls = %v", calls)
	}
	if !strings.HasPrefix(core.GetString(calls[0], "id"), "call_") || core.GetString(calls[0], "type") != "function" {
		t.Errorf("first call = %v", calls[0])
	}
	firstIndex, _ := core.AsInt(calls[0]["index"])
	secondIndex, _ := core.AsInt(calls[1]["index"])
	if firstIndex != 0 || secondIndex != 1 {
		t.Errorf("tool call indexes = %v / %v", firstIndex, secondIndex)
	}
	function := core.GetMap(calls[0], "function")
	if core.GetString(function, "name") != "lookup" {
		t.Errorf("function name = %v", function["name"])
	}
	if core.GetString(function, "arguments") != `{"q":"x"}` {
		t.Errorf("arguments = %v", function["arguments"])
	}
}

func TestReplayAsSSE(t *testing.T) {
	originalSleep := replaySleep
	replaySleep = func(context.Context, time.Duration) error { return nil }
	defer func() { replaySleep = originalSleep }()

	var builder strings.Builder
	finish := "stop"
	err := replayAsSSE(context.Background(), &builder, replayOptions{
		ResponseID:    "chatcmpl-test",
		CreatedTS:     1700000000,
		Model:         "gemini-2.5-pro",
		ReasoningText: "思考",
		ContentText:   "hello world, this is a longer answer for chunking.",
		FinishReason:  finish,
		Usage:         map[string]any{"prompt_tokens": 3, "completion_tokens": 5, "total_tokens": 8},
		EmitRoleChunk: true,
	})
	if err != nil {
		t.Fatalf("replayAsSSE: %v", err)
	}

	frames := splitSSEFrames(builder.String())
	if len(frames) < 3 {
		t.Fatalf("expected several frames, got %d: %q", len(frames), builder.String())
	}
	if !strings.HasSuffix(strings.TrimSpace(frames[len(frames)-1]), "[DONE]") {
		t.Errorf("last frame must be [DONE], got %q", frames[len(frames)-1])
	}
	if got := joinDeltas(frames); got != "hello world, this is a longer answer for chunking." {
		t.Errorf("joined content = %q", got)
	}

	first := core.AsMap(mustParseFrame(t, frames[0]))
	firstDelta := core.GetMap(core.AsMap(core.GetSlice(first, "choices")[0]), "delta")
	if firstDelta["reasoning_content"] != "思考" {
		t.Errorf("first delta = %v", firstDelta)
	}
	hasRole := false
	for _, frame := range frames[:len(frames)-1] {
		parsed := core.AsMap(mustParseFrame(t, frame))
		for _, rawChoice := range core.GetSlice(parsed, "choices") {
			choice := core.AsMap(rawChoice)
			delta := core.GetMap(choice, "delta")
			if delta["role"] == "assistant" {
				hasRole = true
			}
			if choice["finish_reason"] == "stop" {
				if usage := core.AsMap(parsed["usage"]); usage["total_tokens"] != float64(8) {
					t.Errorf("usage = %v", parsed["usage"])
				}
			}
		}
	}
	if !hasRole {
		t.Error("expected an assistant role chunk")
	}
}

func TestSplitForTest(t *testing.T) {
	tests := []struct {
		text      string
		chunkSize int
		want      []string
	}{
		{text: "abcdef", chunkSize: 2, want: []string{"ab", "cd", "ef"}},
		{text: "abcdef", chunkSize: 4, want: []string{"abcd", "ef"}},
		{text: "中文测试", chunkSize: 2, want: []string{"中文", "测试"}},
		{text: "", chunkSize: 2, want: []string{}},
		{text: "abc", chunkSize: 0, want: []string{"abc"}},
	}
	for _, testCase := range tests {
		got := splitForTest(testCase.text, testCase.chunkSize)
		if len(got) != len(testCase.want) {
			t.Fatalf("splitForTest(%q, %d) = %v, want %v", testCase.text, testCase.chunkSize, got, testCase.want)
		}
		for index := range got {
			if got[index] != testCase.want[index] {
				t.Errorf("splitForTest(%q, %d)[%d] = %q, want %q",
					testCase.text, testCase.chunkSize, index, got[index], testCase.want[index])
			}
		}
	}
}

func TestBuildOpenAIRequest(t *testing.T) {
	temperature := 0.7
	maxTokens := 128
	request := &core.ChatCompletionRequest{
		Model:       "gemini-2.5-pro-openai",
		Messages:    []map[string]any{{"role": "user", "content": "hi"}},
		Temperature: &temperature,
		MaxTokens:   &maxTokens,
		Stream:      true,
	}
	body := BuildOpenAIRequest(request)
	if body["model"] != "google/gemini-2.5-pro" {
		t.Errorf("model = %v", body["model"])
	}
	if body["temperature"] != 0.7 || body["max_tokens"] != 128 || body["stream"] != true {
		t.Errorf("body = %v", body)
	}
	if _, exists := body["top_p"]; exists {
		t.Error("unset optional fields must be omitted")
	}
}

func TestValidateModelsPayload(t *testing.T) {
	tests := []struct {
		name  string
		input any
		want  string
	}{
		{name: "ok", input: map[string]any{"vertex_models": []any{}, "vertex_express_models": []any{}}},
		{name: "not-object", input: []any{}, want: "模型配置不是有效的JSON对象: list"},
		{name: "missing", input: map[string]any{"vertex_models": []any{}}, want: "模型配置缺少'vertex_express_models'字段"},
		{
			name:  "not-list",
			input: map[string]any{"vertex_models": "x", "vertex_express_models": []any{}},
			want:  "'vertex_models'不是列表: str",
		},
	}
	for _, testCase := range tests {
		if got := validateModelsPayload(testCase.input); got != testCase.want {
			t.Errorf("%s: validateModelsPayload = %q, want %q", testCase.name, got, testCase.want)
		}
	}
}

// ---- 测试辅助 ----

func splitSSEFrames(stream string) []string {
	chunks := strings.Split(stream, "\n\n")
	frames := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		if strings.TrimSpace(chunk) == "" {
			continue
		}
		frames = append(frames, chunk)
	}
	return frames
}

func mustParseFrame(t *testing.T, frame string) any {
	t.Helper()
	payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(frame), "data:"))
	parsed, err := core.Unmarshal([]byte(payload))
	if err != nil {
		t.Fatalf("parse frame %q: %v", frame, err)
	}
	return parsed
}

func jsonEqual(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	if errLeft != nil || errRight != nil {
		return false
	}
	return string(left) == string(right)
}

func TestCreateGeminiPrompt(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": "天气怎么样"},
		{"role": "assistant", "tool_calls": []any{map[string]any{
			"id":   "call_1",
			"type": "function",
			"function": map[string]any{
				"name":      "get_weather",
				"arguments": `{"city":"北京"}`,
			},
		}}},
		{"role": "tool", "tool_call_id": "call_1", "content": `{"temp":20}`},
	}
	prompt, err := createGeminiPrompt(messages)
	if err != nil {
		t.Fatalf("createGeminiPrompt: %v", err)
	}
	if len(prompt.Items) != 3 {
		t.Fatalf("contents = %v", prompt.Items)
	}
	if core.GetString(prompt.Items[0], "role") != "user" {
		t.Errorf("first role = %v", prompt.Items[0]["role"])
	}
	modelParts := core.GetSlice(prompt.Items[1], "parts")
	if len(modelParts) != 1 {
		t.Fatalf("model parts = %v", modelParts)
	}
	functionCall := core.AsMap(core.AsMap(modelParts[0])["functionCall"])
	if core.GetString(functionCall, "name") != "get_weather" {
		t.Errorf("functionCall = %v", functionCall)
	}
	if !jsonEqual(core.AsMap(functionCall["args"]), map[string]any{"city": "北京"}) {
		t.Errorf("functionCall args = %v", functionCall["args"])
	}

	toolParts := core.GetSlice(prompt.Items[2], "parts")
	functionResponse := core.AsMap(core.AsMap(toolParts[0])["functionResponse"])
	if core.GetString(functionResponse, "name") != "get_weather" {
		t.Errorf("functionResponse = %v", functionResponse)
	}
	response := core.AsMap(functionResponse["response"])
	if !jsonEqual(response, map[string]any{"temp": float64(20)}) {
		t.Errorf("functionResponse.response = %v", functionResponse["response"])
	}

	// 连续 user 消息必须合并到同一轮次。
	merged, err := createGeminiPrompt([]map[string]any{
		{"role": "user", "content": "a"},
		{"role": "user", "content": "b"},
	})
	if err != nil {
		t.Fatalf("createGeminiPrompt merge: %v", err)
	}
	if len(merged.Items) != 1 || len(core.GetSlice(merged.Items[0], "parts")) != 2 {
		t.Errorf("merged contents = %v", merged.Items)
	}

	// 未知角色与无法解析的 tool_call_id 必须报错。
	if _, err := createGeminiPrompt([]map[string]any{{"role": "narrator", "content": "x"}}); err == nil {
		t.Error("expected error for unsupported role")
	}
	if _, err := createGeminiPrompt([]map[string]any{{"role": "tool", "tool_call_id": "missing", "content": "{}"}}); err == nil {
		t.Error("expected error for unknown tool_call_id")
	}
}

func TestParseCredentialsJSON(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantLen int
		wantErr string
	}{
		{name: "空输入", input: "  ", wantErr: "凭证 JSON 不能为空"},
		{name: "非有限数字", input: `{"project_id": NaN}`, wantErr: "凭证 JSON 不允许非有限数字"},
		{name: "无穷大", input: `{"project_id": Infinity}`, wantErr: "凭证 JSON 不允许非有限数字"},
		{name: "单个对象", input: `{"project_id":"p1"}`, wantLen: 1},
		{name: "数组", input: `[{"project_id":"p1"},{"project_id":"p2"}]`, wantLen: 2},
		{name: "逗号分隔", input: `{"project_id":"p1"}, {"project_id":"p2"}`, wantLen: 2},
		{name: "字符串中的 NaN 不算", input: `{"private_key":"line NaN here"}`, wantLen: 1},
		{name: "末尾逗号", input: `{"project_id":"p1"},`, wantErr: "凭证 JSON 末尾不能有逗号"},
		{name: "非对象", input: `"just a string"`, wantErr: "凭证必须是非空 JSON 对象或对象数组"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseCredentialsJSON(test.input)
			if test.wantErr != "" {
				if err == nil || err.Error() != test.wantErr {
					t.Fatalf("err = %v, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != test.wantLen {
				t.Fatalf("len = %d, want %d", len(got), test.wantLen)
			}
		})
	}
}

func TestExpressChatUsesPooledTransportAndLiveStreamingSettings(t *testing.T) {
	old := config.Get()
	t.Cleanup(func() { config.Set(old) })
	t.Setenv("CREDENTIALS_DIR", t.TempDir())
	t.Setenv("VERTEX_EXPRESS_API_KEY", "synthetic-express-key")
	t.Setenv("FAKE_STREAMING", "false")
	config.Set(config.Load())

	manager := NewManager()
	t.Cleanup(manager.Close)
	key := newExpressClient(manager.Config(), "synthetic-express-key").key
	paths := make(chan string, 2)
	client := &http.Client{Transport: vertexTestTransport(func(r *http.Request) (*http.Response, error) {
		if got := r.Header.Get("X-Goog-Api-Key"); got != "synthetic-express-key" {
			t.Errorf("Express 鉴权头 = %q", got)
		}
		paths <- r.URL.Path
		chunk := `{"candidates":[{"content":{"role":"model","parts":[{"text":"本地 Vertex 回复"}]},"finishReason":"STOP"}]}`
		if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
			chunk = "data: " + chunk + "\n\ndata: [DONE]\n\n"
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(chunk))}, nil
	})}
	_, release := manager.clients.acquire(key, func() *http.Client { return client })
	release()

	req := core.NewOpenAIRequest(&core.ChatCompletionRequest{
		Model:    "[EXPRESS] gemini-2.5-flash",
		Messages: []map[string]any{{"role": "user", "content": "Vertex contract"}},
		Stream:   true,
	})
	for _, tc := range []struct {
		fake bool
		want string
	}{
		{false, ":streamGenerateContent"},
		{true, ":generateContent"},
	} {
		config.Update(func(s *config.Settings) { s.FakeStreaming = tc.fake })
		result, err := manager.ChatCompletions(t.Context(), nil, req, "")
		if err != nil || result.StatusCode != http.StatusOK || result.Stream == nil {
			t.Fatalf("Vertex 请求失败: %+v, %v", result, err)
		}
		body, err := io.ReadAll(result.Stream)
		result.Stream.Close()
		if err != nil || !strings.Contains(string(body), "Vertex") || !strings.Contains(string(body), "[DONE]") {
			t.Fatalf("Vertex SSE = %s, error = %v", body, err)
		}
		select {
		case path := <-paths:
			if !strings.HasSuffix(path, tc.want) {
				t.Fatalf("上游路径 = %q，期望后缀 %q", path, tc.want)
			}
		default:
			t.Fatal("Vertex 请求未使用连接池中的客户端")
		}
	}
}

type vertexTestTransport func(*http.Request) (*http.Response, error)

func (f vertexTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestVertexRealStreamPreservesPendingTextBeforeFailure(t *testing.T) {
	manager := NewManager()
	t.Cleanup(manager.Close)
	const partial = "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]}}]}\n\n"
	for _, tc := range []struct {
		name string
		body io.Reader
	}{
		{"missing finish reason", strings.NewReader(partial)},
		{"read error", io.MultiReader(strings.NewReader(partial), iotest.ErrReader(io.ErrUnexpectedEOF))},
		{"in-band error after finish marker", strings.NewReader(partial +
			"data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n" +
			"data: {\"error\":{\"code\":503,\"message\":\"unavailable\"}}\n\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newExpressClient(manager.Config(), "test-key")
			client.httpClient = &http.Client{Transport: vertexTestTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(tc.body)}, nil
			})}
			var output strings.Builder
			request := &core.ChatCompletionRequest{Model: "gemini-2.5-flash"}
			if err := manager.geminiRealStream(t.Context(), &output, client, request.Model, map[string]any{}, request, "hello world"); err != nil {
				t.Fatal(err)
			}
			text := output.String()
			content, failure := strings.Index(text, `"content":"hello"`), strings.Index(text, `"error":`)
			if content < 0 || failure <= content {
				t.Fatalf("expected pending text before stream error, got %s", text)
			}
		})
	}
}

func TestModelCatalogKeepsServingDuringRefresh(t *testing.T) {
	refreshStarted := make(chan struct{})
	unblock := make(chan struct{})
	var requests atomic.Int64
	var done sync.Once
	release := func() { done.Do(func() { close(unblock) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		model := "gemini-2.5-flash"
		if requests.Add(1) > 1 {
			close(refreshStarted)
			select {
			case <-unblock:
			case <-r.Context().Done():
				return
			}
			model = "gemini-3-pro"
		}
		_, _ = fmt.Fprintf(w, `{"vertex_models":[%q],"vertex_express_models":[]}`, model)
	}))
	t.Cleanup(upstream.Close)
	defer release()
	t.Setenv("VERTEX_MODELS_CONFIG_URL", upstream.URL)
	manager := NewManager()

	if got := manager.loadModelsConfig(t.Context(), false); got == nil || got.VertexModels[0] != "gemini-2.5-flash" {
		t.Fatalf("initial catalog = %+v", got)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	finished := make(chan bool, 1)
	go func() { finished <- manager.RefreshModelsConfigCache(ctx) }()
	select {
	case <-refreshStarted:
	case <-ctx.Done():
		t.Fatal("refresh did not start")
	}

	cached := make(chan *modelsConfig, 1)
	go func() { cached <- manager.loadModelsConfig(ctx, false) }()
	select {
	case got := <-cached:
		if got == nil || got.VertexModels[0] != "gemini-2.5-flash" {
			t.Fatalf("catalog during refresh = %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("catalog read was blocked by the refresh")
	}
	release()
	if !<-finished {
		t.Fatal("refresh failed")
	}
	if got := manager.loadModelsConfig(t.Context(), false); got == nil || got.VertexModels[0] != "gemini-3-pro" {
		t.Fatalf("refreshed catalog = %+v", got)
	}
}

func TestVertexUnauthorizedRefreshesRejectedToken(t *testing.T) {
	_, privateKey := generateTestKey(t)
	var tokenRequests atomic.Int64
	var modelRequests atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			count := tokenRequests.Add(1)
			_, _ = fmt.Fprintf(w, `{"access_token":"synthetic-%d","expires_in":3600}`, count)
			return
		}
		count := modelRequests.Add(1)
		if count == 1 || r.Header.Get("Authorization") != "Bearer synthetic-2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`)
	}))
	t.Cleanup(upstream.Close)
	cred := &Credential{
		ProjectID:     "mock-project",
		ClientEmail:   "test@example.invalid",
		PrivateKeyPEM: privateKey,
		TokenURI:      upstream.URL + "/token",
	}
	client := &vertexClient{
		httpClient: upstream.Client(),
		baseURL:    upstream.URL,
		projectID:  cred.ProjectID,
		location:   "global",
		credential: cred,
	}
	if _, err := client.generateContent(t.Context(), "gemini-3-pro", map[string]any{}); err != nil {
		t.Fatal(err)
	}
	if tokenRequests.Load() != 2 || modelRequests.Load() != 2 {
		t.Fatalf("token exchanges = %d, model calls = %d", tokenRequests.Load(), modelRequests.Load())
	}
}

func TestExpressStartupDoesNotWaitForModelCatalog(t *testing.T) {
	t.Setenv("CREDENTIALS_DIR", t.TempDir())
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
	t.Setenv("GOOGLE_CREDENTIALS_JSON", "")
	t.Setenv("VERTEX_EXPRESS_API_KEY", "synthetic-express-key")
	t.Setenv("ENABLE_VERTEX_EXPRESS", "true")
	previous := config.Get()
	config.Set(config.Load())
	t.Cleanup(func() { config.Set(previous) })

	started := make(chan struct{})
	unblock := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(unblock) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-unblock:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"vertex_models":[],"vertex_express_models":["gemini-2.5-flash"]}`)
	}))
	t.Cleanup(upstream.Close)
	defer release()
	t.Setenv("VERTEX_MODELS_CONFIG_URL", upstream.URL)
	m := NewManager()
	t.Cleanup(m.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	initialized := make(chan error, 1)
	go func() { initialized <- m.Init(ctx) }()
	select {
	case err := <-initialized:
		if err != nil {
			t.Fatalf("Express-only init failed: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("startup waited for the external model catalog")
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("background catalog warmup did not start")
	}
	release()
	if catalog := m.loadModelsConfig(ctx, false); catalog == nil || len(catalog.VertexExpressModels) != 1 {
		t.Fatalf("warmed catalog = %+v", catalog)
	}
}

func TestModelCatalogRecoversAfterBackoff(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) <= 3 {
			http.Error(w, "temporary", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"vertex_models":["gemini-3-pro"],"vertex_express_models":[]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("VERTEX_MODELS_CONFIG_URL", server.URL)
	oldSleep := replaySleep
	replaySleep = func(context.Context, time.Duration) error { return nil }
	t.Cleanup(func() { replaySleep = oldSleep })
	manager := NewManager()
	if got := manager.loadModelsConfig(t.Context(), false); got != nil {
		t.Fatalf("unexpected result on failure = %+v", got)
	}
	if got := manager.loadModelsConfig(t.Context(), false); got != nil || requests.Load() != 3 {
		t.Fatalf("request should use backoff: catalog=%+v requests=%d", got, requests.Load())
	}
	manager.models.retryAfter = time.Now().Add(-time.Second)
	got := manager.loadModelsConfig(t.Context(), false)
	if got == nil || len(got.VertexModels) != 1 || got.VertexModels[0] != "gemini-3-pro" {
		t.Fatalf("catalog after backoff = %+v", got)
	}
}

type catalogWaitContext struct {
	context.Context
	joined chan struct{}
	once   sync.Once
}

func (ctx *catalogWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.joined) })
	return ctx.Context.Done()
}

func TestModelCatalogWaiterRetriesWhenLoaderIsCancelled(t *testing.T) {
	var requests atomic.Int64
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			close(started)
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, `{"vertex_models":["gemini-3-pro"],"vertex_express_models":[]}`)
	}))
	t.Cleanup(server.Close)
	t.Setenv("VERTEX_MODELS_CONFIG_URL", server.URL)
	manager := NewManager()
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	leader, cancel := context.WithCancel(ctx)
	defer cancel()
	first := make(chan *modelsConfig, 1)
	go func() { first <- manager.loadModelsConfig(leader, false) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first catalog fetch did not start")
	}

	follower := &catalogWaitContext{Context: ctx, joined: make(chan struct{})}
	second := make(chan *modelsConfig, 1)
	go func() { second <- manager.loadModelsConfig(follower, false) }()
	select {
	case <-follower.joined:
	case <-ctx.Done():
		t.Fatal("catalog waiter did not join")
	}
	cancel()
	select {
	case got := <-second:
		if got == nil || len(got.VertexModels) != 1 || got.VertexModels[0] != "gemini-3-pro" {
			t.Fatalf("waiting caller did not recover: %+v", got)
		}
	case <-ctx.Done():
		t.Fatal("waiting caller did not finish")
	}
	if got := <-first; got != nil || requests.Load() != 2 {
		t.Fatalf("first caller=%+v requests=%d", got, requests.Load())
	}
}
