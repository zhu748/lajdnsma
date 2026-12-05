package handlers

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"lajdnsma-go/internal/core"
)

func firstValidationError(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var payload struct {
		Detail []map[string]any `json:"detail"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("响应体不是 JSON: %v (%s)", err, body)
	}
	if len(payload.Detail) != 1 {
		t.Fatalf("detail 条数 = %d, want 1 (%s)", len(payload.Detail), body)
	}
	return payload.Detail[0]
}

// 鉴权后的请求统一用这个密码。
var parityAuth = map[string]string{"Authorization": "Bearer secret"}

// TestBodyShapeMatchesFastAPI：请求体不是 JSON 对象时，FastAPI 按路由声明的类型报不同错误。
func TestBodyShapeMatchesFastAPI(t *testing.T) {
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	cases := []struct {
		name   string
		handle http.HandlerFunc
		target string
		body   string
		kind   string
		msg    string
		input  string
		prep   func(*http.Request)
	}{
		{"chat 数组请求体", h.ChatCompletions, "/v1/chat/completions", "[1]",
			"model_attributes_type", "Input should be a valid dictionary or object to extract fields from", "[1]", nil},
		{"chat 字符串请求体", h.ChatCompletions, "/v1/chat/completions", `"x"`,
			"model_attributes_type", "Input should be a valid dictionary or object to extract fields from", `"x"`, nil},
		{"gemini 原生数组请求体", h.GeminiGenerate, "/v1beta/models/gemini-2.5-flash:generateContent", "[]",
			"model_attributes_type", "Input should be a valid dictionary or object to extract fields from", "[]",
			func(r *http.Request) {
				r.SetPathValue("api_version", "v1beta")
				r.SetPathValue("model_and_responseType", "gemini-2.5-flash:generateContent")
			}},
		{"claude 数组请求体", h.ClaudeMessages, "/v1/messages", "[]",
			"dict_type", "Input should be a valid dictionary", "[]", nil},
		{"responses 字符串请求体", h.Responses, "/v1/responses", `"x"`,
			"dict_type", "Input should be a valid dictionary", `"x"`, nil},
		{"chat null 请求体", h.ChatCompletions, "/v1/chat/completions", "null",
			"missing", "Field required", "null", nil},
		{"claude null 请求体", h.ClaudeMessages, "/v1/messages", "null",
			"missing", "Field required", "null", nil},
		{"chat 空请求体", h.ChatCompletions, "/v1/chat/completions", "",
			"missing", "Field required", "null", nil},
		{"embeddings null 请求体", h.Embeddings, "/v1/embeddings", "null",
			"missing", "Field required", "null", nil},
		{"embeddings 字符串请求体", h.Embeddings, "/v1/embeddings", `"x"`,
			"model_attributes_type", "Input should be a valid dictionary or object to extract fields from", `"x"`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(func(w http.ResponseWriter, r *http.Request) {
				if tc.prep != nil {
					tc.prep(r)
				}
				tc.handle(w, r)
			}, http.MethodPost, tc.target, tc.body, parityAuth)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 (%s)", rec.Code, rec.Body.String())
			}
			err := firstValidationError(t, rec.Body.Bytes())
			if err["type"] != tc.kind || err["msg"] != tc.msg {
				t.Fatalf("错误为 %v / %v, want %s / %s", err["type"], err["msg"], tc.kind, tc.msg)
			}
			input, _ := json.Marshal(err["input"])
			if string(input) != tc.input {
				t.Fatalf("input = %s, want %s", input, tc.input)
			}
			if len(err) != 4 {
				t.Fatalf("不应带 ctx 字段: %v", err)
			}
		})
	}
}

// TestJSONDecodeErrorsMatchCPython：JSON 非法时，loc 的第二项是出错的字符位置，
// ctx.error 是 CPython json 模块的文案。期望值取自 Python 服务的真实响应。
func TestJSONDecodeErrorsMatchCPython(t *testing.T) {
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	cases := []struct {
		name string
		body string
		msg  string
		pos  int
	}{
		{"对象键未加引号", `{not json`, "Expecting property name enclosed in double quotes", 1},
		{"数组元素后缺逗号", "{\n  \"model\": \"gemini-2.5-flash\",\n  \"messages\": [\"oops\"\n}", "Expecting ',' delimiter", 55},
		{"顶层多余数字内容", `1x`, "Extra data", 1},
		{"对象内数字后多余字符", `{"a": 1x}`, "Expecting ',' delimiter", 7},
		{"非法记号", `{"model": nope}`, "Expecting value", 10},
		{"键后缺冒号", `{"model" "x"}`, "Expecting ':' delimiter", 9},
		{"缺右花括号", `{"model": "x"`, "Expecting ',' delimiter", 13},
		{"截断在数组开始后", `{"model": "gemini-2.5-flash", "messages": [`, "Expecting value", 43},
		{"字符串未闭合", `{"model": "abc`, "Unterminated string starting at", 10},
		{"截断在逗号后", `{"model": "x",`, "Expecting property name enclosed in double quotes", 14},
		{"截断在冒号后", `{"model":`, "Expecting value", 9},
		{"只有左花括号", `{`, "Expecting property name enclosed in double quotes", 1},
		{"只有左方括号", `[`, "Expecting value", 1},
		{"字符串含控制字符", "{\"model\": \"a\nb\"}", "Invalid control character at", 12},
		{"非法转义", `{"model": "a\q"}`, "Invalid \\escape", 12},
		{"顶层多余内容", `{} {}`, "Extra data", 3},
		{"纯空白", `   `, "Expecting value", 3},
		{"位置按字符而不是字节计", `{"模型": nope}`, "Expecting value", 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions", tc.body, parityAuth)
			if rec.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 (%s)", rec.Code, rec.Body.String())
			}
			err := firstValidationError(t, rec.Body.Bytes())
			if err["type"] != "json_invalid" || err["msg"] != "JSON decode error" {
				t.Fatalf("错误为 %v / %v", err["type"], err["msg"])
			}
			loc, _ := err["loc"].([]any)
			if len(loc) != 2 || loc[0] != "body" || loc[1] != float64(tc.pos) {
				t.Fatalf("loc = %v, want [body %d]", err["loc"], tc.pos)
			}
			ctx, _ := err["ctx"].(map[string]any)
			if ctx["error"] != tc.msg {
				t.Fatalf("ctx.error = %v, want %q", ctx["error"], tc.msg)
			}
		})
	}
}

// TestNaNBodyDoesNotPanic：CPython 接受 NaN / Infinity 字面量，而
// encoding/json 拒绝。lenient 解析后这类请求进入字段校验，而不是崩溃。
// 字段类型错误（model: NaN → string_type）时，Python 在序列化 422 的
// input 时因 Starlette allow_nan=False 抛 ValueError，全局处理器兜底成
// 500 {"message":"Internal Server Error. Please retry later.",...}；Go 用
// 同样的 500 对齐。数字溢出的整数字面量两侧都能完整回显（422）。
func TestNaNBodyDoesNotPanic(t *testing.T) {
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	for _, tc := range []struct {
		name string
		body string
	}{
		{"model 为 NaN", `{"model": NaN, "messages": []}`},
		{"model 为 Infinity", `{"model": Infinity, "messages": []}`},
		{"model 为 -Infinity", `{"model": -Infinity, "messages": []}`},
		{"model 为溢出数字", `{"model": 1e999, "messages": []}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions", tc.body, parityAuth)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d (%s), want 500（对齐 Python 的序列化崩溃）", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "Internal Server Error. Please retry later.") {
				t.Fatalf("body = %s", rec.Body.String())
			}
		})
	}
	// 超长整数字面量：Python 422 回显原文，Go 用 PyInt 保留原文。
	big := "1"
	for i := 0; i < 400; i++ {
		big += "0"
	}
	rec := doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions",
		`{"model": `+big+`, "messages": []}`, parityAuth)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d (%s), want 422", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), big) {
		t.Fatalf("422 未回显原文：%s", rec.Body.String())
	}
	// 数字溢出出现在已接受的数值字段：Go 报 500（Python 放行、由上游拒绝），
	// 是记录在案的差异；这里只断言不 panic、有响应。
	rec = doRequest(h.ChatCompletions, http.MethodPost, "/v1/chat/completions",
		`{"model": "m", "messages": [{"role":"user","content":"hi"}], "temperature": 1e999}`, parityAuth)
	if rec.Code == 0 {
		t.Fatal("无响应（疑似 panic）")
	}
}

// TestModelListsRequirePassword：Python 的全部模型列表路由都依赖 custom_verify_password。
func TestModelListsRequirePassword(t *testing.T) {
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	for _, target := range []string{"/v1/models", "/models", "/aistudio/models", "/claude/v1/models", "/v1beta/models", "/gemini/v1beta/models"} {
		rec := doRequest(h.Models, http.MethodGet, target, "", nil)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Unauthorized: Invalid token") {
			t.Fatalf("%s 未鉴权时 status = %d (%s), want 401", target, rec.Code, rec.Body.String())
		}
	}
	rec := doRequest(h.Models, http.MethodGet, "/v1beta/models", "", parityAuth)
	// 鉴权通过但没有密钥：对应 Python 的 401 "No valid API keys available."
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "No valid API keys available.") {
		t.Fatalf("无密钥时 status = %d (%s)", rec.Code, rec.Body.String())
	}
	rec = doRequest(h.Models, http.MethodGet, "/v1/models", "", parityAuth)
	if rec.Code != http.StatusOK {
		t.Fatalf("有密码时 /v1/models status = %d (%s)", rec.Code, rec.Body.String())
	}
}

// TestEmbeddingAuthOrderMatchesPython：向量接口先校验 User-Agent，再校验密码。
func TestEmbeddingAuthOrderMatchesPython(t *testing.T) {
	body := `{"model":"text-embedding-004","input":"hi"}`
	noAuth := doRequest(newTestHandler(t, &fakeRuntime{allowUA: false}).Embeddings, http.MethodPost, "/v1/embeddings", body, nil)
	if noAuth.Code != http.StatusForbidden {
		t.Fatalf("UA 与密码都不对时 status = %d, want 403（UA 在前）(%s)", noAuth.Code, noAuth.Body.String())
	}
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	rec := doRequest(h.Embeddings, http.MethodPost, "/v1/embeddings", body, nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("UA 正确、密码缺失时 status = %d, want 401 (%s)", rec.Code, rec.Body.String())
	}
	// 请求体校验（FastAPI 在进入处理函数之前完成）先于处理函数内的“无密钥 503”。
	rec = doRequest(h.Embeddings, http.MethodPost, "/v1/embeddings", "not json", parityAuth)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("非法 JSON 且无密钥时 status = %d, want 422 (%s)", rec.Code, rec.Body.String())
	}
	rec = doRequest(h.Embeddings, http.MethodPost, "/v1/embeddings", body, parityAuth)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "Unauthorized: No available API keys") {
		t.Fatalf("无密钥时 status = %d (%s), want 401", rec.Code, rec.Body.String())
	}
}

// TestVectorBodyParsing：向量接口手工解析请求体，错误是 400 而不是 422。
func TestVectorBodyParsing(t *testing.T) {
	h := newTestHandler(t, &fakeRuntime{allowUA: true})
	for _, target := range []string{"/api/vector/query", "/api/vector/insert"} {
		handle := h.VectorQuery
		if strings.HasSuffix(target, "insert") {
			handle = h.VectorInsert
		}
		rec := doRequest(handle, http.MethodPost, target, "{not json", parityAuth)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请求正文必须是有效的 JSON 对象") {
			t.Fatalf("%s 非法 JSON: status = %d (%s)", target, rec.Code, rec.Body.String())
		}
		rec = doRequest(handle, http.MethodPost, target, "[1]", parityAuth)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请求正文必须是 JSON 对象") {
			t.Fatalf("%s 非对象: status = %d (%s)", target, rec.Code, rec.Body.String())
		}
		rec = doRequest(handle, http.MethodPost, target, "{}", parityAuth)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "缺少有效的 model 参数") {
			t.Fatalf("%s 缺少 model: status = %d (%s)", target, rec.Code, rec.Body.String())
		}
	}
}

// TestUsageAlwaysCarriesCompletionTokensDetails：Python 的 Usage 模型始终输出该字段（缺省为 null）。
func TestUsageAlwaysCarriesCompletionTokensDetails(t *testing.T) {
	body, err := core.MarshalJSON(core.Usage{PromptTokens: 1, CompletionTokens: 2, TotalTokens: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"completion_tokens_details":null`) {
		t.Fatalf("usage = %s, 应包含 completion_tokens_details: null", body)
	}
}
