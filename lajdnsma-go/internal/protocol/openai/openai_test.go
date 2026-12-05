package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
)

// ---------------------------------------------------------------------------
// 参考数据：testdata/python_reference.json 由真实的 Python 实现生成
// （app/utils/response.py、protocol_common.py、protocol_nonstream.py、protocol_validation.py、
// tool_deltas.py、gemini_response_processing.py、errors.py），这里逐项与 Go 输出做结构化比较。
// ---------------------------------------------------------------------------

const refCreated = int64(1700000000)

func fixedTime(t *testing.T) {
	t.Helper()
	old := timeNow
	timeNow = func() time.Time { return time.Unix(refCreated, 0).UTC() }
	t.Cleanup(func() { timeNow = old })
}

func loadReference(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/python_reference.json")
	if err != nil {
		t.Fatalf("read reference: %v", err)
	}
	var ref map[string]any
	if err := json.Unmarshal(b, &ref); err != nil {
		t.Fatalf("decode reference: %v", err)
	}
	return ref
}

func section(t *testing.T, ref map[string]any, name string) map[string]any {
	t.Helper()
	m, ok := ref[name].(map[string]any)
	if !ok {
		t.Fatalf("reference section %q missing or not an object", name)
	}
	return m
}

// roundTrip 通过 JSON 往返，消除 int / int64 与 float64 的类型差异。
func roundTrip(t *testing.T, v any) any {
	t.Helper()
	if v == nil {
		return nil
	}
	b, err := core.MarshalJSON(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal %s: %v", b, err)
	}
	return out
}

// redecode 让参考数据里的输入与线上数据具有相同的类型（数字统一为 float64）。
func redecode(t *testing.T, v any) any {
	t.Helper()
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("re-encode: %v", err)
	}
	out, err := core.Unmarshal(b)
	if err != nil {
		t.Fatalf("re-decode: %v", err)
	}
	return out
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	if v == nil {
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %#v", v)
	}
	return m
}

var idPatterns = []struct {
	re    *regexp.Regexp
	fixed string
}{
	{regexp.MustCompile(`^chatcmpl-[A-Za-z0-9]{29}$`), "chatcmpl-FIXEDCHUNK"},
	{regexp.MustCompile(`^call_[a-z0-9]{24}$`), "call_FIXED"},
	{regexp.MustCompile(`^resp_[A-Za-z0-9]{30}$`), "resp_FIXED"},
	{regexp.MustCompile(`^msg_[A-Za-z0-9]{28}$`), "msg_FIXED"},
	{regexp.MustCompile(`^msg_01[A-Za-z0-9]{24}$`), "msg_FIXED"},
	{regexp.MustCompile(`^toolu_01[A-Za-z0-9]{24}$`), "toolu_FIXED"},
	{regexp.MustCompile(`^fc_[A-Za-z0-9]{24}$`), "fc_FIXED"},
	{regexp.MustCompile(`^rs_[A-Za-z0-9]{30}$`), "rs_FIXED"},
}

// normalizeIDs 把 Go 随机生成的标识替换成参考数据里使用的固定值。
func normalizeIDs(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			x[k] = normalizeIDs(val)
		}
		return x
	case []any:
		for i, val := range x {
			x[i] = normalizeIDs(val)
		}
		return x
	case string:
		for _, p := range idPatterns {
			if p.re.MatchString(x) {
				return p.fixed
			}
		}
	}
	return v
}

func indent(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(b)
}

func assertJSONEq(t *testing.T, name string, want, got any) {
	t.Helper()
	want, got = normalizeIDs(want), normalizeIDs(got)
	if want == nil && got == nil {
		return
	}
	if !reflect.DeepEqual(want, got) {
		t.Errorf("%s: mismatch\n--- want ---\n%s\n--- got ---\n%s", name, indent(want), indent(got))
	}
}

// ssePayload 解析 "data: {...}\n\n" 形式的文本，返回其中的 JSON。
func ssePayload(t *testing.T, name, text string) any {
	t.Helper()
	if !strings.HasPrefix(text, "data: ") || !strings.HasSuffix(text, "\n\n") {
		t.Fatalf("%s: not an SSE data frame: %q", name, text)
	}
	var v any
	if err := json.Unmarshal([]byte(strings.TrimSuffix(strings.TrimPrefix(text, "data: "), "\n\n")), &v); err != nil {
		t.Fatalf("%s: decode SSE frame: %v", name, err)
	}
	return v
}

func withoutKeys(t *testing.T, v any, keys ...string) any {
	t.Helper()
	m := asMap(t, v)
	out := make(map[string]any, len(m))
	for k, val := range m {
		if !contains(keys, k) {
			out[k] = val
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func decodeFrames(t *testing.T, raw any) [][]byte {
	t.Helper()
	list, ok := raw.([]any)
	if !ok {
		t.Fatalf("frames: not an array: %#v", raw)
	}
	frames := make([][]byte, 0, len(list))
	for i, f := range list {
		b, err := base64.StdEncoding.DecodeString(f.(string))
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		frames = append(frames, b)
	}
	return frames
}

func strPtr(s string) *string { return &s }

// ---------------------------------------------------------------------------
// openAI_from_Gemini
// ---------------------------------------------------------------------------

func fixtureResponse(t *testing.T, input any) *core.GeminiResponse {
	t.Helper()
	rc := core.WrapGemini(asMap(t, redecode(t, input)))
	rc.SetModel("gemini-2.5-pro")
	return rc
}

func TestFromGemini_ReferenceFixtures(t *testing.T) {
	ref := loadReference(t)
	fixedTime(t)
	ctx := context.Background()
	created := refCreated
	base := ConvertOptions{ChunkID: "chatcmpl-FIXEDCHUNK", Created: &created}
	noReasoning := false

	for name, raw := range section(t, ref, "response_fixtures") {
		fx := asMap(t, raw)
		rc := fixtureResponse(t, fx["input"])

		ns := base
		ns.Stream = false
		got := FromGeminiWithOptions(ctx, rc, "gemini-2.5-pro", ns)
		assertJSONEq(t, name+" nonstream_raw", fx["nonstream_raw"], roundTrip(t, got))
		assertJSONEq(t, name+" nonstream_wire", fx["nonstream_wire"], roundTrip(t, ApplyChatCompletionResponseModel(got)))

		st := base
		st.Stream = true
		assertJSONEq(t, name+" stream_chunk", ssePayload(t, name, fx["stream_chunk"].(string)),
			ssePayload(t, name, ChunkToSSE(FromGeminiWithOptions(ctx, rc, "gemini-2.5-pro", st))))

		stn := base
		stn.Stream, stn.IncludeReasoning = true, &noReasoning
		assertJSONEq(t, name+" stream_chunk_no_reasoning", ssePayload(t, name, fx["stream_chunk_no_reasoning"].(string)),
			ssePayload(t, name, ChunkToSSE(FromGeminiWithOptions(ctx, rc, "gemini-2.5-pro", stn))))

		sto := base
		sto.Stream, sto.ToolIndexOffset, sto.HasToolCalls = true, 3, true
		assertJSONEq(t, name+" stream_chunk_offset", ssePayload(t, name, fx["stream_chunk_offset"].(string)),
			ssePayload(t, name, ChunkToSSE(FromGeminiWithOptions(ctx, rc, "gemini-2.5-pro", sto))))
	}
}

// 内嵌的 Python 参考输出（text_only 夹具），保证关键形状不依赖外部文件也能验证。
func TestFromGemini_TextOnlyInline(t *testing.T) {
	fixedTime(t)
	rc := core.WrapGemini(map[string]any{
		"candidates": []any{map[string]any{
			"content":      map[string]any{"parts": []any{map[string]any{"text": "Hello <b>世界</b>"}}, "role": "model"},
			"finishReason": "STOP",
		}},
		"usageMetadata": map[string]any{"promptTokenCount": 5, "candidatesTokenCount": 2, "totalTokenCount": 7},
	})
	rc.SetModel("gemini-2.5-pro")
	opts := ConvertOptions{ChunkID: "chatcmpl-FIXEDCHUNK", Created: refCreatedPtr()}
	got := FromGeminiWithOptions(context.Background(), rc, "gemini-2.5-pro", opts)

	raw, err := core.Unmarshal([]byte(`{"id":"chatcmpl-FIXEDCHUNK","created":1700000000,"model":"gemini-2.5-pro","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"Hello <b>世界</b>"}}],"object":"chat.completion","usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`))
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, "nonstream_raw", raw, roundTrip(t, got))

	wire, err := core.Unmarshal([]byte(`{"id":"chatcmpl-FIXEDCHUNK","object":"chat.completion","created":1700000000,"model":"gemini-2.5-pro","choices":[{"index":0,"message":{"role":"assistant","content":"Hello <b>世界</b>","tool_calls":null,"reasoning_content":null},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7,"completion_tokens_details":null}}`))
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEq(t, "nonstream_wire", wire, roundTrip(t, ApplyChatCompletionResponseModel(got)))
}

func refCreatedPtr() *int64 {
	v := refCreated
	return &v
}

func TestFromGemini_GeneratedIDShape(t *testing.T) {
	re := regexp.MustCompile(`^chatcmpl-[A-Za-z0-9]{29}$`)
	rc := core.WrapGemini(map[string]any{"candidates": []any{map[string]any{
		"content": map[string]any{"parts": []any{map[string]any{"functionCall": map[string]any{"name": "f", "args": map[string]any{"a": 1}}}}},
	}}})
	out := FromGemini(rc, "", false)
	if id, _ := out["id"].(string); !re.MatchString(id) {
		t.Fatalf("chunk id shape: %q", id)
	}
	// tool_call id：part 未提供 id 时生成 call_ + 24 位小写字母数字。
	choice := out["choices"].([]any)[0].(map[string]any)
	call := choice["message"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if id, _ := call["id"].(string); !regexp.MustCompile(`^call_[a-z0-9]{24}$`).MatchString(id) {
		t.Fatalf("tool call id shape: %q", id)
	}
	if call["type"] != "function" {
		t.Fatalf("tool call type: %v", call["type"])
	}
	fn := call["function"].(map[string]any)
	if fn["name"] != "f" || fn["arguments"] != `{"a": 1}` {
		t.Fatalf("function: %#v", fn)
	}
}

func TestFromGemini_RecordResponseUsageHook(t *testing.T) {
	old := RecordResponseUsage
	t.Cleanup(func() { RecordResponseUsage = old })
	var got map[string]any
	RecordResponseUsage = func(ctx context.Context, usageMetadata map[string]any) { got = usageMetadata }
	rc := core.WrapGemini(map[string]any{"candidates": []any{}, "usageMetadata": map[string]any{"totalTokenCount": 3}})
	FromGeminiContext(context.Background(), rc, "m", false)
	if n, _ := core.AsInt(got["totalTokenCount"]); got == nil || n != 3 {
		t.Fatalf("usage hook not called with usageMetadata: %#v", got)
	}
}

func TestIncludeReasoningForRequest(t *testing.T) {
	yes, no := true, false
	cases := []struct {
		expose, thinking *bool
		want             bool
	}{
		{nil, nil, true},
		{&yes, &no, true},
		{&no, nil, false}, // 显式 expose_reasoning=false 时以请求为准（Python: is not None）
		{&no, &no, false},
		{nil, &no, false},
	}
	for i, c := range cases {
		req := &core.ChatCompletionRequest{EnableThinking: c.thinking}
		if c.expose != nil {
			req.ExposeReasoning = *c.expose
			req.ExposeReasoningProvided = true
		}
		if got := IncludeReasoningForRequest(req); got != c.want {
			t.Errorf("case %d: got %v want %v", i, got, c.want)
		}
	}
}

// ---------------------------------------------------------------------------
// openAI_from_text / normalize_finish_reason / gemini_from_text
// ---------------------------------------------------------------------------

func TestFromText_Reference(t *testing.T) {
	fixedTime(t)
	stop := "stop"
	cases := map[string]TextOptions{
		"hi_stop_stream":    {Model: "gpt-x", Content: "hi", FinishReason: &stop, TotalTokenCount: 4, Stream: true},
		"empty_stream":      {Model: "gpt-x", Content: "", Stream: true},
		"empty_nonstream":   {Model: "gpt-x", Content: "", Stream: false},
		"a_stop_nonstream":  {Model: "gpt-x", Content: "a", FinishReason: &stop, TotalTokenCount: 4, Stream: false},
		"default_nonstream": {Stream: true},
		"default_stream":    {Stream: true},
		"role_user":         {Model: "m", Content: "x", Role: "user", Stream: false},
	}
	ref := loadReference(t)
	for name, want := range section(t, ref, "from_text") {
		opts := cases[name]
		got := FromTextWithOptions(opts)
		if s, ok := want.(string); ok {
			assertJSONEq(t, name, ssePayload(t, name, s), ssePayload(t, name, ChunkToSSE(got)))
			continue
		}
		assertJSONEq(t, name, want, roundTrip(t, got))
	}
}

func TestNormalizeFinishReason_Reference(t *testing.T) {
	ref := loadReference(t)
	want, _ := ref["normalize"].([]any)
	inputs := []string{"", "STOP", "stop", "Max_Tokens", "SAFETY", "other"}
	for i, in := range inputs {
		assertJSONEq(t, fmt.Sprintf("normalize %q", in), want[i], NormalizeFinishReason(in, nil))
	}
	assertJSONEq(t, "normalize default", ref["normalize_default"], NormalizeFinishReasonOrDefault("", "stop"))
}

func TestGeminiFromText_Reference(t *testing.T) {
	fixedTime(t)
	ref := loadReference(t)
	cases := map[string]struct {
		content *string
		finish  string
		total   int
		stream  bool
	}{
		"empty":          {content: strPtr(""), stream: true},
		"finish":         {content: strPtr("hi"), finish: "STOP", total: 3, stream: true},
		"none_nonstream": {stream: false},
	}
	for name, c := range cases {
		got := GeminiFromText(c.content, c.finish, c.total)
		want := section(t, ref, "gemini_from_text")[name]
		if c.stream {
			assertJSONEq(t, name, withoutKeys(t, ssePayload(t, name, want.(string)), "responseId", "createTime"),
				withoutKeys(t, roundTrip(t, got), "responseId", "createTime"))
		} else {
			assertJSONEq(t, name, withoutKeys(t, want, "responseId", "createTime"), withoutKeys(t, roundTrip(t, got), "responseId", "createTime"))
		}
		id, _ := got["responseId"].(string)
		if !regexp.MustCompile(`^[A-Za-z0-9]{24}$`).MatchString(id) {
			t.Errorf("%s: responseId shape %q", name, id)
		}
		if _, ok := got["createTime"].(string); !ok {
			t.Errorf("%s: createTime missing", name)
		}
	}
}

func TestStreamDoneAndChunkToSSE(t *testing.T) {
	if StreamDone() != "data: [DONE]\n\n" {
		t.Fatalf("StreamDone: %q", StreamDone())
	}
	if got := ChunkToSSE(map[string]any{"a": 1}); got != "data: {\"a\":1}\n\n" {
		t.Fatalf("ChunkToSSE: %q", got)
	}
}

// ---------------------------------------------------------------------------
// tool_deltas.py
// ---------------------------------------------------------------------------

func TestToolDeltaNormalizer_Reference(t *testing.T) {
	ref := loadReference(t)
	for name, raw := range section(t, ref, "tool_deltas") {
		c := asMap(t, raw)
		n := &ToolDeltaNormalizer{}
		steps := c["steps"].([]any)
		feeds, isList := c["feeds"].([]any)
		failed := false
		if !isList {
			feeds = []any{c["feeds"]}
		}
		for i, f := range feeds {
			deltas, err := n.FeedValue(redecode(t, f))
			if !checkToolStep(t, name, i, steps[i], deltas, err) {
				failed = true
				break
			}
		}
		if failed {
			continue
		}
		deltas, err := n.Finish()
		checkToolStep(t, name, len(feeds), steps[len(feeds)], deltas, err)
		if len(steps) != len(feeds)+1 && err == nil {
			t.Errorf("%s: reference has %d steps, Go consumed %d feeds", name, len(steps), len(feeds))
		}
	}
}

// checkToolStep 返回 true 表示本步没有出错、可以继续。
func checkToolStep(t *testing.T, name string, step int, want any, deltas []map[string]any, err error) bool {
	t.Helper()
	if w, ok := want.(map[string]any); ok && w["__error__"] != nil {
		if err == nil {
			t.Errorf("%s step %d: want error %q, got none", name, step, w["msg"])
		} else if err.Error() != w["msg"] {
			t.Errorf("%s step %d: want error %q, got %q", name, step, w["msg"], err.Error())
		}
		return false
	}
	if err != nil {
		t.Errorf("%s step %d: unexpected error: %v", name, step, err)
		return false
	}
	out := make([]any, 0, len(deltas))
	for _, d := range deltas {
		out = append(out, d)
	}
	assertJSONEq(t, fmt.Sprintf("%s step %d", name, step), want, roundTrip(t, out))
	return true
}

func TestToolDeltaNormalizer_IdentityChange(t *testing.T) {
	n := &ToolDeltaNormalizer{}
	if _, err := n.FeedValue([]any{map[string]any{"index": 0, "id": "a", "function": map[string]any{"name": "f"}}}); err != nil {
		t.Fatal(err)
	}
	_, err := n.FeedValue([]any{map[string]any{"index": 0, "id": "b", "function": map[string]any{"name": "g", "arguments": "{}"}}})
	if err == nil || err.Error() != "Tool identity changed" {
		t.Fatalf("want \"Tool identity changed\", got %v", err)
	}
	if !AsValidationError(err) {
		t.Fatalf("identity error should be a validation error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// protocol_common.py
// ---------------------------------------------------------------------------

func TestUsage_Reference(t *testing.T) {
	ref := loadReference(t)
	u := section(t, ref, "usage")
	extractIn := u["extract_in"].([]any)
	for i, in := range extractIn {
		assertJSONEq(t, fmt.Sprintf("extract_%d", i+1), u[fmt.Sprintf("extract_%d", i+1)], roundTrip(t, ExtractOpenAIUsage(asMap(t, in))))
	}
	mergeIn := u["merge_in"].([]any)
	for i, in := range mergeIn {
		pair := in.([]any)
		assertJSONEq(t, fmt.Sprintf("merge_%d", i+1), u[fmt.Sprintf("merge_%d", i+1)],
			roundTrip(t, MergeStreamUsage(asMap(t, pair[0]), asMap(t, pair[1]))))
	}
	stopReasons := u["stop_reasons_in"].([]any)
	wantStops := u["stop_reasons"].([]any)
	gotStops := make([]any, 0, len(stopReasons))
	for _, in := range stopReasons {
		gotStops = append(gotStops, OpenAIFinishReasonToClaudeStopReason(in))
	}
	assertJSONEq(t, "stop_reasons", wantStops, gotStops)

	statusIn := u["completion_status_in"].([]any)
	wantStatus := u["completion_status"].([]any)
	gotStatus := make([]any, 0, len(statusIn))
	for _, in := range statusIn {
		status, details := ResponsesCompletionStatus(in)
		gotStatus = append(gotStatus, []any{status, roundTrip(t, details)})
	}
	assertJSONEq(t, "completion_status", wantStatus, gotStatus)

	listIn := u["ensure_list_in"].([]any)
	wantList := u["ensure_list"].([]any)
	gotList := make([]any, 0, len(listIn))
	for _, in := range listIn {
		gotList = append(gotList, EnsureList(in))
	}
	assertJSONEq(t, "ensure_list", wantList, gotList)
}

func TestEnsureList_SharedInput(t *testing.T) {
	// _ensure_list 对 list 原样返回（共享引用）。
	in := []any{"a"}
	if got := EnsureList(in); &got[0] != &in[0] {
		t.Fatalf("EnsureList should return the same slice")
	}
}

func TestIterChatStreamEvents_Reference(t *testing.T) {
	ref := loadReference(t)
	for name, raw := range section(t, ref, "streams") {
		c := asMap(t, raw)
		var src ChunkSource
		if c["raise"] != nil {
			src = NextFunc(func() ([]byte, error) { return nil, errors.New("boom") })
		} else {
			src = SliceSource(decodeFrames(t, c["frames"])...)
		}
		it := IterChatStreamEvents(src)
		var got []any
		for {
			ev, err := it.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("%s: unexpected error %v", name, err)
			}
			got = append(got, ev)
		}
		_ = it.Close()
		if got == nil {
			got = []any{}
		}
		assertJSONEq(t, name, c["events"], roundTrip(t, got))
	}
}

func TestIterSSEJSONEvents_Reference(t *testing.T) {
	ref := loadReference(t)
	for name, raw := range section(t, ref, "sse") {
		c := asMap(t, raw)
		it := IterSSEJSONEvents(SliceSource(decodeFrames(t, c["frames"])...))
		var got []any
		var firstErr error
		for {
			ev, err := it.Next()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					firstErr = err
				}
				break
			}
			got = append(got, ev)
		}
		_ = it.Close()
		if c["__error__"] != nil {
			if firstErr == nil {
				t.Errorf("%s: want error %v, got events %s", name, c["__error__"], indent(got))
			}
			if name == "not_object" && (firstErr == nil || firstErr.Error() != "SSE data must be an object") {
				t.Errorf("%s: want \"SSE data must be an object\", got %v", name, firstErr)
			}
			continue
		}
		if firstErr != nil {
			t.Errorf("%s: unexpected error %v", name, firstErr)
			continue
		}
		if got == nil {
			got = []any{}
		}
		assertJSONEq(t, name, c["events"], roundTrip(t, got))
	}
}

func TestReaderSourceKeepsErrorReturnedWithFinalChunk(t *testing.T) {
	failure := errors.New("upstream disconnected")
	stream := io.MultiReader(strings.NewReader("data: {\"answer\":1}\n\n"), iotest.ErrReader(failure))
	it := IterSSEJSONEvents(ReaderSource(iotest.DataErrReader(stream)))
	if event, err := it.Next(); err != nil || event["answer"] != float64(1) {
		t.Fatalf("final event = %v, error = %v", event, err)
	}
	if _, err := it.Next(); !errors.Is(err, failure) {
		t.Fatalf("terminal error = %v, want %v", err, failure)
	}
}

func TestSSEEventIterator_ClosesReaderSource(t *testing.T) {
	src := &closableSource{frames: [][]byte{[]byte("data: {\"a\":1}\n\n")}, err: io.EOF}
	it := IterSSEJSONEvents(src)
	if _, err := it.Next(); err != nil {
		t.Fatalf("first event: %v", err)
	}
	if _, err := it.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
	if !src.closed {
		t.Fatalf("source must be closed at end of stream")
	}
}

type closableSource struct {
	frames [][]byte
	err    error
	closed bool
}

func (s *closableSource) Next() ([]byte, error) {
	if len(s.frames) == 0 {
		return nil, s.err
	}
	f := s.frames[0]
	s.frames = s.frames[1:]
	return f, nil
}

func (s *closableSource) Close() error {
	s.closed = true
	return nil
}

func TestChatStreamNormalizer_PushAPI(t *testing.T) {
	n := NewChatStreamNormalizer()
	events, stop, err := n.Push(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": ""}, "finish_reason": nil}},
	})
	if err != nil || stop || len(events) != 1 {
		t.Fatalf("push 1: %v %v %d", events, stop, err)
	}
	events, stop, err = n.Push(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "f", "arguments": ""}}}}, "finish_reason": nil}},
	})
	if err != nil || stop {
		t.Fatalf("push 2: %v %v", events, err)
	}
	events, stop, err = n.Push(map[string]any{
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}},
	})
	if err != nil || stop {
		t.Fatalf("push 3: %v %v", events, err)
	}
	final, err := n.End()
	if err != nil {
		t.Fatalf("end: %v", err)
	}
	if len(final) != 1 || final[0]["choices"].([]any)[0].(map[string]any)["finish_reason"] != "tool_calls" {
		t.Fatalf("final: %#v", final)
	}
}

func TestIterSSEJSONEvents_SizeLimit(t *testing.T) {
	big := "data: " + strings.Repeat("a", 4<<20) + "\n\n"
	it := IterSSEJSONEvents(SliceSource([]byte(big)))
	if _, err := it.Next(); err == nil || !strings.Contains(err.Error(), "SSE event exceeds the size limit") {
		t.Fatalf("want size limit error, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// protocol_validation.py
// ---------------------------------------------------------------------------

func TestValidation_Reference(t *testing.T) {
	ref := section(t, loadReference(t), "validation")
	check := func(name string, got any, err error) {
		t.Helper()
		want := asMap(t, ref[name])
		if want["error"] != nil {
			if err == nil || err.Error() != want["error"] {
				t.Errorf("%s: want error %q, got %v", name, want["error"], err)
			}
			return
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", name, err)
			return
		}
		assertJSONEq(t, name, want["ok"], roundTrip(t, got))
	}
	obj := func(s string) map[string]any {
		v, err := core.Unmarshal([]byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return v.(map[string]any)
	}

	v, err := ObjectValue(map[string]any{"a": 1.0}, "messages")
	check("object_ok", v, err)
	_, err = ObjectValue([]any{}, "messages")
	check("object_bad", nil, err)
	_, err = ArrayValue(map[string]any{}, "tools")
	check("array_bad", nil, err)
	vs, err := ArrayValue([]any{1.0}, "tools")
	check("array_ok", vs, err)
	_, err = StringValue(5.0, "name", false)
	check("string_bad", nil, err)
	_, err = StringValue("  ", "Tool call ID", true)
	check("string_nonempty_blank", nil, err)
	s, err := StringValue(" x ", "Tool call ID", true)
	check("string_nonempty_ok", s, err)

	s, err = FunctionArguments(`{"a": 1}`)
	check("args_str", s, err)
	_, err = FunctionArguments(`{`)
	check("args_str_invalid", nil, err)
	_, err = FunctionArguments(`[1]`)
	check("args_str_not_obj", nil, err)
	_, err = FunctionArguments(`{"a": NaN}`)
	check("args_str_nan", nil, err)
	s, err = FunctionArguments(obj(`{"a": [1, 2.5], "b": "中文"}`))
	check("args_obj", s, err)

	// 嵌套对象：Python 保留键插入顺序、区分 100 / 100.0；Go 按字典序输出且数字统一为 float64，
	// 因此这里比较解析后的 JSON 而不是字符串。
	s, err = FunctionArguments(obj(`{"z": {"y": 1}, "a": true, "n": null, "f": 1e30, "g": 100.0, "h": 0.1}`))
	if err != nil {
		t.Fatalf("args_obj_nested: %v", err)
	}
	wantNested := asMap(t, ref["args_obj_nested"])["ok"].(string)
	var wantParsed, gotParsed any
	if err := json.Unmarshal([]byte(wantNested), &wantParsed); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(s), &gotParsed); err != nil {
		t.Fatalf("args_obj_nested output is not JSON: %q", s)
	}
	if !reflect.DeepEqual(wantParsed, gotParsed) {
		t.Errorf("args_obj_nested: want %s got %s", wantNested, s)
	}
	if s != `{"a": true, "f": 1e+30, "g": 100, "h": 0.1, "n": null, "z": {"y": 1}}` {
		t.Errorf("args_obj_nested exact Go form: %q", s)
	}

	_, err = FunctionArguments(map[string]any{"a": math.NaN()})
	check("args_nan", nil, err)
	_, err = FunctionArguments(5.0)
	check("args_bad", nil, err)

	m, err := ToolMetadata(obj(`{"google": {"thought_signature": "sig"}}`))
	check("meta_ok", m, err)
	m, err = ToolMetadata(obj(`{"google": {"thoughtSignature": "sig"}, "other": 1}`))
	check("meta_ok_sig2", m, err)
	_, err = ToolMetadata(obj(`{"google": {"thoughtSignature": 5}}`))
	check("meta_bad_sig", nil, err)
	_, err = ToolMetadata(obj(`{"google": []}`))
	check("meta_bad_google", nil, err)
	_, err = ToolMetadata(5.0)
	check("meta_bad_type", nil, err)

	names := map[string]string{}
	if err := RegisterCall(names, "c1", "f"); err != nil {
		t.Fatal(err)
	}
	err = RegisterCall(names, "c1", "g")
	check("register", []any{names, errString(err)}, nil)

	names2 := map[string]string{}
	_ = RegisterCall(names2, "c1", "f")
	if name, err := ToolResultName(names2, "c1"); err != nil || name != "f" {
		t.Fatalf("tool_result_name: %q %v", name, err)
	}
	_, err = ToolResultName(names2, "zz")
	check("tool_result", []any{names2, errString(err)}, nil)

	_, err = ToolResultName(map[string]string{}, "")
	check("tool_result_bad_id", nil, err)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---------------------------------------------------------------------------
// protocol_nonstream.py
// ---------------------------------------------------------------------------

func TestNonstream_Reference(t *testing.T) {
	fixedTime(t)
	ref := loadReference(t)
	inputs := section(t, ref, "nonstream")
	for name, raw := range inputs {
		args, ok := raw.([]any)
		if !ok {
			continue
		}
		want := inputs[name]
		if want == nil {
			t.Fatalf("%s: no expected output", name)
		}
		var got map[string]any
		switch {
		case strings.HasPrefix(name, "resp_"):
			var payload map[string]any
			if len(args) > 1 {
				payload = asMap(t, redecode(t, args[1]))
			}
			got = OpenAIChatToResponseAPI(asMap(t, redecode(t, args[0])), payload)
		case strings.HasPrefix(name, "claude_"):
			got = OpenAIChatToClaudeResponse(asMap(t, redecode(t, args[0])))
		default:
			continue
		}
		keys := []string{"created_at"}
		if strings.HasPrefix(name, "claude_") {
			keys = nil
		}
		assertJSONEq(t, name, withoutKeys(t, want, keys...), withoutKeys(t, roundTrip(t, got), keys...))
	}

	wantStatus := inputs["err_status"].([]any)
	statusIn := inputs["inputs"].(map[string]any)["err_status"].([]any)
	for i, in := range statusIn {
		got := ErrorStatus(asMap(t, in))
		if float64(got) != wantStatus[i] {
			t.Errorf("err_status %d: got %d want %v", i, got, wantStatus[i])
		}
	}
}

// ---------------------------------------------------------------------------
// errors.py / error_response.py
// ---------------------------------------------------------------------------

func TestErrors_Reference(t *testing.T) {
	ref := section(t, loadReference(t), "errors")
	assertJSONEq(t, "openai_default", ref["openai_default"], roundTrip(t, OpenAIErrorResponse("m", 500, "server_error", nil)))
	assertJSONEq(t, "openai_429", ref["openai_429"], roundTrip(t, OpenAIErrorResponse("m", 429, "rate_limit_error", "rate_limit")))

	_, media, body := BuildErrorResponse(false, "gemini", "busy", true)
	if media != "text/event-stream" {
		t.Fatalf("stream media type: %q", media)
	}
	assertJSONEq(t, "build_stream", ssePayload(t, "build_stream", ref["build_stream"].(string)), ssePayload(t, "build_stream", string(body)))

	_, _, body = BuildErrorResponse(true, "gemini", "busy", false)
	assertJSONEq(t, "build_gemini", ref["build_gemini"], roundTrip(t, json.RawMessage(body)))
	_, _, body = BuildErrorResponse(false, "gemini", "busy", false)
	assertJSONEq(t, "build_openai", ref["build_openai"], roundTrip(t, json.RawMessage(body)))
}

// ---------------------------------------------------------------------------
// gemini_response_processing.py
// ---------------------------------------------------------------------------

type fakeCache struct {
	stored []string
	fail   bool
}

func (c *fakeCache) Store(key string, v any) {
	if c.fail {
		panic("disk full")
	}
	c.stored = append(c.stored, key)
}

type statCall struct {
	apiKey, model string
	tokens        int64
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := logging.Default
	logging.Default = logging.NewManager(&buf)
	t.Cleanup(func() { logging.Default = old })
	return &buf
}

func logLines(buf *bytes.Buffer) []string {
	out := []string{}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func TestFinalizeGeminiResponse_Empty(t *testing.T) {
	buf := captureLogs(t)
	cache := &fakeCache{}
	var stats []statCall
	rc := core.WrapGemini(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{}, "role": "model"}}}})

	status, out := FinalizeGeminiResponse(context.Background(), rc, "k1", "chat", "m1", cache, "ck", func(apiKey, model string, tokens int64) {
		stats = append(stats, statCall{apiKey, model, tokens})
	})
	if status != "empty" || out != nil {
		t.Fatalf("want (\"empty\", nil), got (%q, %v)", status, out)
	}
	lines := logLines(buf)
	if len(lines) != 1 {
		t.Fatalf("want exactly one log line, got %q", lines)
	}
	// Python 的 key#<id> 来自进程内随机的 hash()，Go 使用稳定哈希：只断言形状与逐字的中文文案。
	if want := regexp.MustCompile(`\[警告\] \[key#[0-9]+\]-chat-\[m1\]-: key#[0-9]+ 返回空响应$`); !want.MatchString(lines[0]) {
		t.Fatalf("log line:\n got: %s", lines[0])
	}
	if len(cache.stored) != 0 || len(stats) != 0 {
		t.Fatalf("empty response must not be cached or counted: %v %v", cache.stored, stats)
	}
}

func TestFinalizeGeminiResponse_Success(t *testing.T) {
	buf := captureLogs(t)
	cache := &fakeCache{}
	var stats []statCall
	rc := core.WrapGemini(map[string]any{
		"candidates":    []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "hi"}}, "role": "model"}, "finishReason": "STOP"}},
		"usageMetadata": map[string]any{"totalTokenCount": 9},
	})
	status, out := FinalizeGeminiResponse(context.Background(), rc, "k1", "chat", "m1", cache, "ck", func(apiKey, model string, tokens int64) {
		stats = append(stats, statCall{apiKey, model, tokens})
	})
	if status != "success" || out != rc {
		t.Fatalf("want (\"success\", rc), got (%q, %v)", status, out)
	}
	if out.Model() != "m1" || out.Text() != "hi" {
		t.Fatalf("response not finalized: model %q text %q", out.Model(), out.Text())
	}
	if len(logLines(buf)) != 0 {
		t.Fatalf("unexpected logs: %q", logLines(buf))
	}
	if len(cache.stored) != 1 || cache.stored[0] != "ck" {
		t.Fatalf("cache stores: %v", cache.stored)
	}
	if len(stats) != 1 || stats[0] != (statCall{"k1", "m1", 9}) {
		t.Fatalf("stats: %v", stats)
	}
}

func TestFinalizeGeminiResponse_CacheFailure(t *testing.T) {
	buf := captureLogs(t)
	cache := &fakeCache{fail: true}
	var stats []statCall
	rec := func(apiKey, model string, tokens int64) { stats = append(stats, statCall{apiKey, model, tokens}) }
	mk := func() *core.GeminiResponse {
		return core.WrapGemini(map[string]any{
			"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "hi"}}, "role": "model"}, "finishReason": "STOP"}},
		})
	}

	status, out := FinalizeGeminiResponseWithOptions(context.Background(), mk(), "k1", "chat", "m1", cache, "ck", rec, FinalizeOptions{SkipStats: true})
	if status != "success" || out == nil {
		t.Fatalf("cache failure must not fail the response: %q %v", status, out)
	}
	lines := logLines(buf)
	if want := "[警告] []--[m1]-: 响应缓存写入失败，继续返回已完成的响应"; len(lines) != 1 || !strings.HasSuffix(lines[0], want) {
		t.Fatalf("log lines:\n got: %q\nwant suffix: %s", lines, want)
	}
	if len(stats) != 0 {
		t.Fatalf("update_stats=false must not record stats: %v", stats)
	}

	buf.Reset()
	status, out = FinalizeGeminiResponse(context.Background(), mk(), "", "chat", "", cache, "ck", rec)
	if status != "success" || out == nil {
		t.Fatalf("cache failure with empty key: %q %v", status, out)
	}
	if lines := logLines(buf); len(lines) != 1 || !strings.Contains(lines[0], "响应缓存写入失败，继续返回已完成的响应") {
		t.Fatalf("log lines: %q", lines)
	}
	if len(stats) != 0 {
		t.Fatalf("empty key/model must not record stats: %v", stats)
	}

	// 没有 cache_manager：Python 会在 await None.store(...) 时抛 AttributeError 并同样记录警告后继续。
	buf.Reset()
	status, out = FinalizeGeminiResponseWithOptions(context.Background(), mk(), "k", "chat", "m", nil, "ck", rec, FinalizeOptions{SkipStats: true})
	if status != "success" || out == nil {
		t.Fatalf("nil cache: %q %v", status, out)
	}
	if lines := logLines(buf); len(lines) != 1 || !strings.Contains(lines[0], "响应缓存写入失败，继续返回已完成的响应") {
		t.Fatalf("log lines: %q", lines)
	}
}

func TestSelectSafetySettings(t *testing.T) {
	standard, g2 := config.SafetySettings()
	_ = standard
	_ = g2
	// 默认模式：不注入任何安全设置（与 Python 一致，返回 None）。
	t.Setenv("SAFETY_MODE", "default")
	if got := SelectSafetySettings("gemini-2.5-pro", []config.SafetySetting{{Category: "X", Threshold: "T"}}, []config.SafetySetting{{Category: "Y", Threshold: "T"}}); got != nil {
		t.Fatalf("default mode must return nil, got %v", got)
	}
	t.Setenv("SAFETY_MODE", "permissive")
	std, g2List := config.SafetySettings()
	if got := SelectSafetySettings("gemini-2.5-pro", nil, nil); !reflect.DeepEqual(got, g2List) {
		t.Fatalf("gemini-2 model must use the g2 list: %v", got)
	}
	if got := SelectSafetySettings("gemini-1.5-pro", nil, nil); !reflect.DeepEqual(got, std) {
		t.Fatalf("gemini-1.5 model must use the standard list: %v", got)
	}
	// 调用方传入的列表永远不被采用。
	if got := SelectSafetySettings("gemini-2.5-pro", []config.SafetySetting{{Category: "X", Threshold: "T"}}, []config.SafetySetting{{Category: "Y", Threshold: "T"}}); len(got) == 1 && got[0].Category == "Y" {
		t.Fatalf("caller list must be ignored: %v", got)
	}
}

func TestIterSSEJSONEventsDrainsFrameAfterComment(t *testing.T) {
	reads := 0
	source := NextFunc(func() ([]byte, error) {
		reads++
		if reads > 1 {
			return nil, io.ErrUnexpectedEOF
		}
		return []byte(": keepalive\n\ndata: {\"id\":\"buffered\"}\n\n"), nil
	})
	iterator := IterSSEJSONEvents(source)
	defer iterator.Close()
	event, err := iterator.Next()
	if err != nil || event["id"] != "buffered" || reads != 1 {
		t.Fatalf("buffered event = %v, err = %v after %d reads", event, err, reads)
	}
}
