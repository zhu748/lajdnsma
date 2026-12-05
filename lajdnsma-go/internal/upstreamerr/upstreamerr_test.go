package upstreamerr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func jsonBody(t *testing.T, s string) []byte {
	t.Helper()
	if !json.Valid([]byte(s)) {
		t.Fatalf("测试用 JSON 无效：%s", s)
	}
	return []byte(s)
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"429 quota", New(429, nil), "quota"},
		{"401 dead", New(401, nil), "dead"},
		{"403 dead", New(403, nil), "dead"},
		{"400 transient", New(400, nil), "transient"},
		{"500 transient", New(500, nil), "transient"},
		{"503 transient", New(503, nil), "transient"},
		{"non upstream error", errors.New("boom"), "transient"},
		{"wrapped 429", Wrap(New(429, nil)), "quota"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Classify(tc.err); got != tc.want {
				t.Fatalf("Classify() = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestWrapKinds(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Kind
	}{
		{"deadline exceeded", context.DeadlineExceeded, KindTimeout},
		{"timeout interface", &fakeTimeout{}, KindTimeout},
		{"connection refused", errors.New("dial tcp 1.2.3.4:443: connect: connection refused"), KindConnect},
		{"no such host", errors.New("lookup example.com: no such host"), KindConnect},
		{"connection reset", errors.New("read tcp: connection reset by peer"), KindConnect},
		{"tls handshake", errors.New("tls handshake failure"), KindConnect},
		{"unknown", errors.New("some weird failure"), KindOther},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ue := Wrap(tc.err)
			if ue.Kind != tc.want {
				t.Fatalf("Kind = %q，期望 %q", ue.Kind, tc.want)
			}
			if !errors.Is(ue, tc.err) {
				t.Fatal("Wrap 应保留原始错误")
			}
		})
	}
}

type fakeTimeout struct{}

func (e *fakeTimeout) Error() string { return "i/o timeout" }
func (e *fakeTimeout) Timeout() bool { return true }

func TestUpstreamErrorStringAndParsedBody(t *testing.T) {
	ue := New(500, []byte(`{"error":{"message":"boom"}}`))
	if got, want := ue.Error(), `HTTP 500: {"error":{"message":"boom"}}`; got != want {
		t.Fatalf("Error() = %q，期望 %q", got, want)
	}
	if body := ue.ParsedBody(); body == nil {
		t.Fatal("ParsedBody 应返回解析结果")
	}
	if body := New(500, []byte("not json")).ParsedBody(); body != nil {
		t.Fatalf("非法 JSON 的 ParsedBody 应为 nil，实际 %v", body)
	}
	if body := New(500, nil).ParsedBody(); body != nil {
		t.Fatalf("空 body 的 ParsedBody 应为 nil，实际 %v", body)
	}
	wrapped := &UpstreamError{StatusCode: 502, Body: []byte("bad"), Kind: KindHTTP, Err: errors.New("inner")}
	if got, want := wrapped.Error(), "HTTP 502: bad: inner"; got != want {
		t.Fatalf("Error() = %q，期望 %q", got, want)
	}
}

func TestExtractRetryDelay(t *testing.T) {
	bodyWith := func(details ...any) map[string]any {
		return map[string]any{"error": map[string]any{"details": details}}
	}
	detail := func(v any) map[string]any { return map[string]any{"retryDelay": v} }

	cases := []struct {
		name string
		body map[string]any
		want *float64
	}{
		{"26s", bodyWith(detail("26s")), ptr(26)},
		{"1500ms clamped to 5", bodyWith(detail("1500ms")), ptr(5)},
		{"2m", bodyWith(detail("2m")), ptr(120)},
		{"1h", bodyWith(detail("1h")), ptr(3600)},
		{"1s clamped to 5", bodyWith(detail("1s")), ptr(5)},
		{"9999s clamped to 3600", bodyWith(detail("9999s")), ptr(3600)},
		{"uppercase unit", bodyWith(detail("26S")), ptr(26)},
		{"surrounding spaces", bodyWith(detail(" 26s ")), ptr(26)},
		{"bare number means seconds", bodyWith(detail("30")), ptr(30)},
		{"zero is invalid", bodyWith(detail("0s")), nil},
		{"negative is invalid", bodyWith(detail("-5s")), nil},
		{"garbage", bodyWith(detail("soon")), nil},
		{"empty string", bodyWith(detail("")), nil},
		{"missing key", bodyWith(map[string]any{"@type": "x"}), nil},
		{"non string", bodyWith(detail(26)), nil},
		{"skips invalid detail", bodyWith(detail("soon"), detail("45s")), ptr(45)},
		{"skips NaN detail", bodyWith(detail("NaNs"), detail("45s")), ptr(45)},
		{"no details", map[string]any{"error": map[string]any{}}, nil},
		{"no error object", map[string]any{"message": "x"}, nil},
		{"nil body", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExtractRetryDelay(tc.body)
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("期望 nil，实际 %v", *got)
			case tc.want != nil && got == nil:
				t.Fatalf("期望 %v，实际 nil", *tc.want)
			case tc.want != nil && *got != *tc.want:
				t.Fatalf("期望 %v，实际 %v", *tc.want, *got)
			}
		})
	}
}

func ptr(v float64) *float64 { return &v }

func TestSummarize(t *testing.T) {
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{
			name: "message and status",
			body: map[string]any{"error": map[string]any{"message": "boom", "status": "RESOURCE_EXHAUSTED"}},
			want: "boom | status=RESOURCE_EXHAUSTED",
		},
		{
			name: "quota metric from details",
			body: map[string]any{"error": map[string]any{
				"message": "quota",
				"status":  "RESOURCE_EXHAUSTED",
				"details": []any{map[string]any{"quotaMetric": "GenerateRequestsPerDayPerProjectPerModel"}},
			}},
			want: "quota | status=RESOURCE_EXHAUSTED | quota=GenerateRequestsPerDayPerProjectPerModel",
		},
		{
			name: "quota id fallback",
			body: map[string]any{"error": map[string]any{
				"message": "quota",
				"details": []any{map[string]any{"quotaId": "PerDay"}},
			}},
			want: "quota | quota=PerDay",
		},
		{
			name: "status only",
			body: map[string]any{"error": map[string]any{"status": "INTERNAL"}},
			want: "status=INTERNAL",
		},
		{
			name: "empty error object",
			body: map[string]any{"error": map[string]any{}},
			want: "",
		},
		{
			name: "no error object",
			body: map[string]any{"message": "x"},
			want: "",
		},
		{
			name: "nil body",
			body: nil,
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Summarize(429, tc.body); got != tc.want {
				t.Fatalf("Summarize() = %q，期望 %q", got, tc.want)
			}
		})
	}

	t.Run("truncated at 400 runes", func(t *testing.T) {
		long := strings.Repeat("错", 500)
		got := Summarize(500, map[string]any{"error": map[string]any{"message": long}})
		if n := len([]rune(got)); n != 400 {
			t.Fatalf("截断后长度 = %d 个字符，期望 400", n)
		}
		if !strings.HasSuffix(got, "...") {
			t.Fatalf("截断后应以 ... 结尾，实际结尾 %q", got[len(got)-10:])
		}
		if !strings.HasPrefix(got, strings.Repeat("错", 397)) {
			t.Fatal("截断应保留前 397 个字符")
		}
	})

	t.Run("exactly 400 runes kept intact", func(t *testing.T) {
		exact := strings.Repeat("a", 400)
		got := Summarize(500, map[string]any{"error": map[string]any{"message": exact}})
		if got != exact {
			t.Fatalf("400 字符不应被截断，实际长度 %d", len([]rune(got)))
		}
	})
}

type sinkCall struct {
	key      string
	status   int
	cooldown *float64
	reason   string
}

type fakeSink struct {
	kinds  map[string]string
	marked []sinkCall
}

func (f *fakeSink) RecordFailureKind(key, kind string) {
	if f.kinds == nil {
		f.kinds = map[string]string{}
	}
	f.kinds[key] = kind
}

func (f *fakeSink) MarkFailure(key string, status int, cooldown *float64, reason string) float64 {
	f.marked = append(f.marked, sinkCall{key: key, status: status, cooldown: cooldown, reason: reason})
	if cooldown != nil {
		return *cooldown
	}
	return 0
}

func TestHandle(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		want     string
		wantKind string // 为空表示不应记录类别
		wantMark bool
	}{
		{
			name:     "400 empty body",
			err:      New(400, nil),
			want:     "400 请求参数错误：上游未返回有效 JSON",
			wantKind: "transient",
		},
		{
			name:     "400 invalid json",
			err:      New(400, []byte("not json")),
			want:     "400 请求参数错误：上游未返回有效 JSON",
			wantKind: "transient",
		},
		{
			name:     "400 non object body",
			err:      New(400, jsonBody(t, `{"message":"x"}`)),
			want:     "400 请求参数错误：上游响应结构异常",
			wantKind: "transient",
		},
		{
			name:     "400 json array body",
			err:      New(400, []byte(`["x"]`)),
			want:     "400 请求参数错误：上游未返回有效 JSON",
			wantKind: "transient",
		},
		{
			name:     "400 invalid_argument code",
			err:      New(400, jsonBody(t, `{"error":{"code":"invalid_argument","message":"bad field"}}`)),
			want:     "请求参数无效",
			wantKind: "transient",
		},
		{
			name:     "400 with message",
			err:      New(400, jsonBody(t, `{"error":{"message":"bad field"}}`)),
			want:     "400 请求参数错误：bad field",
			wantKind: "transient",
		},
		{
			name:     "400 without message falls back",
			err:      New(400, jsonBody(t, `{"error":{}}`)),
			want:     "400 请求参数错误：Bad Request",
			wantKind: "transient",
		},
		{
			name:     "403",
			err:      New(403, jsonBody(t, `{"error":{"message":"forbidden","status":"PERMISSION_DENIED"}}`)),
			want:     "访问被拒绝，请检查密钥权限和服务开通状态",
			wantKind: "dead",
			wantMark: true,
		},
		{
			name:     "429 with retry delay",
			err:      New(429, jsonBody(t, `{"error":{"details":[{"retryDelay":"26s"}]}}`)),
			want:     "请求受限或配额已耗尽，建议等待 26 秒后重试",
			wantKind: "quota",
			wantMark: true,
		},
		{
			name:     "429 without retry delay",
			err:      New(429, jsonBody(t, `{"error":{"message":"quota"}}`)),
			want:     "请求受限或配额已耗尽",
			wantKind: "quota",
			wantMark: true,
		},
		{
			name:     "500",
			err:      New(500, jsonBody(t, `{"error":{"message":"boom"}}`)),
			want:     "上游服务内部错误",
			wantKind: "transient",
		},
		{
			name:     "503",
			err:      New(503, nil),
			want:     "上游服务暂时不可用",
			wantKind: "transient",
		},
		{
			name:     "418 unknown status",
			err:      New(418, nil),
			want:     "上游 HTTP 请求失败：状态码 418",
			wantKind: "transient",
		},
		{
			name:     "timeout",
			err:      Wrap(context.DeadlineExceeded),
			want:     "上游请求超时",
			wantKind: "transient",
		},
		{
			name:     "connect failure",
			err:      Wrap(errors.New("dial tcp 10.0.0.1:443: connect: connection refused")),
			want:     "连接上游服务失败",
			wantKind: "transient",
		},
		{
			name:     "unknown error",
			err:      errors.New("weird failure"),
			want:     "未预期错误：weird failure",
			wantKind: "transient",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &fakeSink{}
			got := Handle(context.Background(), tc.err, "test-key", sink)
			if got != tc.want {
				t.Fatalf("Handle() = %q，期望 %q", got, tc.want)
			}
			if tc.wantKind == "" {
				if len(sink.kinds) != 0 {
					t.Fatalf("不应记录失败类别，实际 %v", sink.kinds)
				}
			} else if sink.kinds["test-key"] != tc.wantKind {
				t.Fatalf("失败类别 = %q，期望 %q", sink.kinds["test-key"], tc.wantKind)
			}
			if tc.wantMark != (len(sink.marked) > 0) {
				t.Fatalf("MarkFailure 调用次数 = %d，期望 wantMark=%v", len(sink.marked), tc.wantMark)
			}
			if tc.wantMark {
				call := sink.marked[0]
				if call.key != "test-key" || call.status == 0 {
					t.Fatalf("MarkFailure 参数异常：%+v", call)
				}
			}
		})
	}
}

func TestHandleSinkOptional(t *testing.T) {
	// key 为空或 sink 为 nil 时不应 panic，也不记录。
	if got := Handle(context.Background(), New(429, nil), "", nil); got != "请求受限或配额已耗尽" {
		t.Fatalf("Handle() = %q", got)
	}
	if got := Handle(context.Background(), New(500, nil), "k", nil); got != "上游服务内部错误" {
		t.Fatalf("Handle() = %q", got)
	}
}

func TestHandle429PassesCooldown(t *testing.T) {
	sink := &fakeSink{}
	Handle(context.Background(), New(429, jsonBody(t, `{"error":{"details":[{"retryDelay":"2m"}]}}`)), "k1", sink)
	if len(sink.marked) != 1 {
		t.Fatalf("MarkFailure 次数 = %d", len(sink.marked))
	}
	call := sink.marked[0]
	if call.cooldown == nil || *call.cooldown != 120 {
		t.Fatalf("cooldown = %v，期望 120", call.cooldown)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 5, 15, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		header string
		want   *float64
	}{
		{" 83 ", ptr(83)},
		{"0", ptr(5)},
		{"9999", ptr(3600)},
		{now.Add(90 * time.Second).Format(http.TimeFormat), ptr(90)},
		{now.Add(-time.Hour).Format(http.TimeFormat), nil},
		{"-10", nil},
		{"2.5", nil},
		{"tomorrow", nil},
	} {
		if got := parseRetryAfter(tc.header, now); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", tc.header, got, tc.want)
		}
	}
}

func TestHandleUsesLongerRetryHint(t *testing.T) {
	for _, tc := range []struct {
		status int
		header string
		want   float64
	}{
		{429, "10", 120},
		{429, "240", 240},
		{503, "240", 240},
	} {
		sink := &fakeSink{}
		resp := &http.Response{StatusCode: tc.status, Header: http.Header{"Retry-After": {tc.header}}}
		body := jsonBody(t, `{"error":{"details":[{"retryDelay":"2m"}]}}`)
		Handle(t.Context(), FromResponse(resp, body, nil), "test-key", sink)
		if len(sink.marked) != 1 || sink.marked[0].status != tc.status ||
			sink.marked[0].cooldown == nil || *sink.marked[0].cooldown != tc.want {
			t.Errorf("HTTP %d Retry-After %q: cooldown calls = %+v, want %.0fs", tc.status, tc.header, sink.marked, tc.want)
		}
	}
}

func TestHandle403ReasonIsSummary(t *testing.T) {
	sink := &fakeSink{}
	Handle(context.Background(), New(403, jsonBody(t, `{"error":{"message":"forbidden","status":"PERMISSION_DENIED"}}`)), "k1", sink)
	if len(sink.marked) != 1 {
		t.Fatalf("MarkFailure 次数 = %d", len(sink.marked))
	}
	if want := "forbidden | status=PERMISSION_DENIED"; sink.marked[0].reason != want {
		t.Fatalf("reason = %q，期望 %q", sink.marked[0].reason, want)
	}
	if sink.marked[0].cooldown != nil {
		t.Fatalf("403 不应带 cooldown，实际 %v", *sink.marked[0].cooldown)
	}
}

func TestTranslate(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Quota exceeded for quota metric", "请求受限或配额已耗尽"},
		{"RESOURCE_EXHAUSTED", "请求受限或配额已耗尽"},
		{"Invalid Argument: bad", "请求参数无效"},
		{"invalid_argument", "请求参数无效"},
		{"Internal Server Error", "上游服务内部错误"},
		{"Service Unavailable", "上游服务暂时不可用"},
		{"unavailable", "上游服务暂时不可用"},
		{"something else", "something else"},
	}
	for _, tc := range cases {
		if got := Translate(tc.in); got != tc.want {
			t.Errorf("Translate(%q) = %q，期望 %q", tc.in, got, tc.want)
		}
	}
}

func decode(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func TestOpenAIErrorResponse(t *testing.T) {
	got := decode(t, OpenAIErrorResponse("boom", 400, "", nil))
	want := map[string]any{"error": map[string]any{
		"message": "boom", "type": "server_error", "param": nil, "code": "400",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}

	got = decode(t, OpenAIErrorResponse("boom", 429, "rate_limit_exceeded", "custom_code"))
	errObj := got["error"].(map[string]any)
	if errObj["type"] != "rate_limit_exceeded" || errObj["code"] != "custom_code" {
		t.Fatalf("自定义 type/code 未生效：%#v", errObj)
	}
}

func TestGeminiErrorResponse(t *testing.T) {
	got := decode(t, GeminiErrorResponse("boom", 400, ""))
	want := map[string]any{"error": map[string]any{
		"code": float64(400), "message": "boom", "status": "INVALID_ARGUMENT",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v\nwant %#v", got, want)
	}
	got = decode(t, GeminiErrorResponse("boom", 503, "UNAVAILABLE"))
	if got["error"].(map[string]any)["status"] != "UNAVAILABLE" {
		t.Fatalf("自定义 status 未生效：%#v", got)
	}
}

func TestAnthropicErrorResponse(t *testing.T) {
	cases := []struct {
		status int
		typ    string
	}{
		{401, "authentication_error"},
		{403, "permission_error"},
		{404, "not_found_error"},
		{429, "rate_limit_error"},
		{500, "api_error"},
		{503, "api_error"},
		{400, "invalid_request_error"},
		{422, "invalid_request_error"},
	}
	for _, tc := range cases {
		got := decode(t, AnthropicErrorResponse("boom", "", tc.status))
		if got["type"] != "error" {
			t.Fatalf("status %d: type = %v", tc.status, got["type"])
		}
		errObj := got["error"].(map[string]any)
		if errObj["type"] != tc.typ || errObj["message"] != "boom" {
			t.Fatalf("status %d: error = %#v，期望 type=%q", tc.status, errObj, tc.typ)
		}
	}
	got := decode(t, AnthropicErrorResponse("boom", "custom_type", 429))
	if got["error"].(map[string]any)["type"] != "custom_type" {
		t.Fatalf("显式 type 应保留：%#v", got)
	}
}

func TestResponsesErrorResponse(t *testing.T) {
	cases := []struct {
		status   int
		wantType string
		wantCode any
	}{
		{429, "rate_limit_exceeded", "429"},
		{400, "invalid_request_error", "400"},
		{404, "invalid_request_error", "404"},
		{500, "server_error", "500"},
		{503, "server_error", "503"},
	}
	for _, tc := range cases {
		got := decode(t, ResponsesErrorResponse("boom", tc.status, nil))
		if got["object"] != "response" || got["status"] != "failed" {
			t.Fatalf("status %d: object/status = %v/%v", tc.status, got["object"], got["status"])
		}
		if id, _ := got["id"].(string); id == "" {
			t.Fatalf("status %d: id 不应为空", tc.status)
		}
		errObj := got["error"].(map[string]any)
		if errObj["type"] != tc.wantType || errObj["code"] != tc.wantCode || errObj["message"] != "boom" {
			t.Fatalf("status %d: error = %#v", tc.status, errObj)
		}
		// Python 的 responses_error_response 只输出 message/type/code，没有 param。
		if _, ok := errObj["param"]; ok {
			t.Fatalf("error.param 不应存在（Python 版不输出）：%#v", errObj)
		}
		if out, ok := got["output"].([]any); !ok || len(out) != 0 {
			t.Fatalf("output 应为空数组：%#v", got["output"])
		}
		if _, ok := got["incomplete_details"]; !ok {
			t.Fatal("incomplete_details 字段应存在")
		}
	}
}

func TestBuildErrorResponse(t *testing.T) {
	cases := []struct {
		name       string
		isGemini   bool
		stream     bool
		wantCT     string
		wantPrefix string
	}{
		{"openai json", false, false, "application/json", ""},
		{"openai stream", false, true, "text/event-stream", "data: "},
		{"gemini json", true, false, "application/json", ""},
		{"gemini stream", true, true, "text/event-stream", "data: "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, ct, body := BuildErrorResponse(tc.isGemini, "gemini-2.5-pro", "overloaded", tc.stream)
			if status != 503 {
				t.Fatalf("status = %d，期望 503", status)
			}
			if ct != tc.wantCT {
				t.Fatalf("Content-Type = %q，期望 %q", ct, tc.wantCT)
			}
			payload := string(body)
			if tc.stream {
				if !strings.HasPrefix(payload, "data: ") || !strings.HasSuffix(payload, "\n\n") {
					t.Fatalf("SSE 形态异常：%q", payload)
				}
				payload = strings.TrimSuffix(strings.TrimPrefix(payload, "data: "), "\n\n")
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
				t.Fatalf("响应体不是合法 JSON：%v（%q）", err, payload)
			}
			errObj := decoded["error"].(map[string]any)
			if errObj["message"] != "overloaded" {
				t.Fatalf("message = %v", errObj["message"])
			}
			if tc.isGemini {
				if errObj["status"] != "UNAVAILABLE" {
					t.Fatalf("gemini status = %v", errObj["status"])
				}
			} else if errObj["type"] != "server_error" || errObj["code"] != "503" {
				t.Fatalf("openai error = %#v", errObj)
			}
		})
	}
}

func TestBuildErrorResponseIsReadable(t *testing.T) {
	// 调用方把 body 直接写回客户端，必须可被 io.Reader 读取且非空。
	_, _, body := BuildErrorResponse(false, "", "x", false)
	if len(body) == 0 {
		t.Fatal("body 不应为空")
	}
	raw, err := io.ReadAll(strings.NewReader(string(body)))
	if err != nil || len(raw) == 0 {
		t.Fatalf("读取失败：%v", err)
	}
}
