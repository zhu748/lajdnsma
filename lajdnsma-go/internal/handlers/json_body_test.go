package handlers

import (
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestJSONWireEncodingAndValidation(t *testing.T) {
	rt := &fakeRuntime{allowUA: true}
	h := newTestHandler(t, rt)
	const path = "/v1/chat/completions"
	body := fmt.Sprintf(`{"model":"m","messages":[{"role":"user","content":"中文 😀"}],"seed":%d}`, math.MaxInt)
	utf16LE := []byte{0xff, 0xfe}
	utf16BE := []byte{}
	utf32LE := []byte{}
	utf32BE := []byte{0, 0, 0xfe, 0xff}
	for _, unit := range utf16.Encode([]rune(body)) {
		utf16LE = binary.LittleEndian.AppendUint16(utf16LE, unit)
		utf16BE = binary.BigEndian.AppendUint16(utf16BE, unit)
	}
	for _, r := range body {
		utf32LE = binary.LittleEndian.AppendUint32(utf32LE, uint32(r))
		utf32BE = binary.BigEndian.AppendUint32(utf32BE, uint32(r))
	}

	for _, sample := range []struct{ name, body string }{
		{"UTF-8 BOM", "\ufeff" + body},
		{"UTF-16 LE with BOM", string(utf16LE)},
		{"UTF-16 BE without BOM", string(utf16BE)},
		{"UTF-32 LE without BOM", string(utf32LE)},
		{"UTF-32 BE with BOM", string(utf32BE)},
	} {
		t.Run(sample.name, func(t *testing.T) {
			rt.got = nil
			rec := doRequest(h.ChatCompletions, http.MethodPost, path, sample.body, parityAuth)
			if rec.Code != http.StatusOK || rt.got == nil {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			chat := rt.got.OpenAI
			if chat.Messages[0]["content"] != "中文 😀" || chat.Seed == nil || *chat.Seed != math.MaxInt {
				t.Fatalf("decoded message=%v seed=%v", chat.Messages, chat.Seed)
			}
		})
	}

	for _, tc := range []struct {
		body, contentType, marker string
		status                    int
	}{
		{"\xff\xfe{", "application/json", "There was an error parsing the body", 400},
		{"{\"model\":\"\xff\"}", "application/json", "There was an error parsing the body", 400},
		{"\ufeff{\"a\":oops}", "application/json", `"loc":["body",5]`, 422},
		{body, "text/plain", `"type":"model_attributes_type"`, 422},
		{`{"model":9007199254740993,"messages":[]}`, "application/json", `"input":9007199254740993`, 422},
		{`{"model":1234567890123456789012345678901234567890,"messages":[]}`, "application/json", `"input":1234567890123456789012345678901234567890`, 422},
		{`{"model":"m","messages":[],"temperature":"\ud800"}`, "application/json", `"type":"internal_error"`, 500},
	} {
		rt.got = nil
		headers := map[string]string{"Authorization": parityAuth["Authorization"], "Content-Type": tc.contentType}
		rec := doRequest(h.ChatCompletions, http.MethodPost, path, tc.body, headers)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.marker) || rt.got != nil {
			t.Fatalf("case %q: status=%d body=%s routed=%v", tc.marker, rec.Code, rec.Body.String(), rt.got != nil)
		}
	}
}

func TestAIStudioRequestUnion(t *testing.T) {
	req, err := ParseChatRequest(map[string]any{
		"model": "m", "stream": "yes", "payload": map[string]any{"contents": []any{}},
	})
	if err != nil || !req.IsGemini() || !req.Stream {
		t.Fatalf("Gemini wrapper: request=%+v error=%v", req, err)
	}
	req, err = ParseChatRequest(map[string]any{"model": "m", "messages": []any{}, "stream": false, "temperature": 0.7, "payload": map[string]any{"contents": []any{}}})
	if err != nil || req.IsGemini() {
		t.Fatalf("first model wins equal field counts: request=%+v error=%v", req, err)
	}
	_, err = ParseChatRequest(map[string]any{"stream": "invalid", "payload": map[string]any{"contents": "invalid"}})
	validation, ok := err.(*ValidationErrors)
	if !ok || len(validation.Detail) != 5 {
		t.Fatalf("combined errors = %#v", err)
	}
	for i, detail := range validation.Detail {
		want := "ChatCompletionRequest"
		if i >= 3 {
			want = "AIRequest"
		}
		if loc := detail["loc"].([]any); loc[0] != "body" || loc[1] != want {
			t.Errorf("error %d has location %v", i, loc)
		}
	}
}
