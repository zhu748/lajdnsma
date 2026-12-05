package messages

import (
	"reflect"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

func TestEchoStreamFilterFilterText(t *testing.T) {
	type step struct {
		text  string
		final bool
		index int
		want  string
	}
	tests := []struct {
		name    string
		prefill string
		steps   []step
	}{
		{
			name:    "echo fully inside one chunk",
			prefill: "Once upon",
			steps:   []step{{text: "Once upon a time", want: " a time"}},
		},
		{
			name:    "echo split across chunks",
			prefill: "Once upon",
			steps:   []step{{text: "Once ", want: ""}, {text: "upon a time", want: " a time"}},
		},
		{
			name:    "mismatch returns held prefix",
			prefill: "Once upon",
			steps:   []step{{text: "Once ", want: ""}, {text: "Xa time", want: "Once Xa time"}},
		},
		{
			name:    "no echo passes through",
			prefill: "Once upon",
			steps:   []step{{text: "Hello", want: "Hello"}},
		},
		{
			name:    "exact echo is dropped",
			prefill: "Once upon",
			steps:   []step{{text: "Once upon", want: ""}, {text: " next", want: " next"}},
		},
		{
			name:    "final flushes held echo text",
			prefill: "Once upon",
			steps:   []step{{text: "Once ", want: ""}, {text: "", final: true, want: "Once "}},
		},
		{
			name:    "final without any input yields nothing",
			prefill: "Once upon",
			steps:   []step{{text: "", final: true, want: ""}},
		},
		{
			name:    "unicode prefill compares runes",
			prefill: "héllo",
			steps:   []step{{text: "hé", want: ""}, {text: "llo!", want: "!"}},
		},
		{
			name:    "reset after final mismatch",
			prefill: "abcdef",
			steps:   []step{{text: "abc", want: ""}, {text: "abd", want: "abcabd"}},
		},
		{
			name:    "text after final passes through",
			prefill: "abcdef",
			steps:   []step{{text: "abc", final: true, want: "abc"}, {text: "x", want: "x"}},
		},
		{
			name:    "empty prefill is transparent",
			prefill: "",
			steps:   []step{{text: "Once upon a time", want: "Once upon a time"}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := NewEchoStreamFilter(tc.prefill)
			for i, s := range tc.steps {
				if got := f.FilterText(s.text, s.final, s.index); got != s.want {
					t.Fatalf("step %d: FilterText(%q, %v) = %q, want %q", i, s.text, s.final, got, s.want)
				}
			}
		})
	}
}

func TestEchoStreamFilterIndependentCandidates(t *testing.T) {
	f := NewEchoStreamFilter("Once upon")
	if got := f.FilterText("Once ", false, 0); got != "" {
		t.Fatalf("index 0 = %q", got)
	}
	if got := f.FilterText("Once upon!", false, 1); got != "!" {
		t.Fatalf("index 1 = %q", got)
	}
	if got := f.FinalizeText(0); got != "Once " {
		t.Fatalf("finalize index 0 = %q", got)
	}
	if got := f.FinalizeText(1); got != "" {
		t.Fatalf("finalize index 1 = %q", got)
	}
}

func TestEchoStreamFilterGeminiChunk(t *testing.T) {
	f := NewEchoStreamFilter("Once upon")
	chunk := map[string]any{"candidates": []any{
		map[string]any{
			"content":      map[string]any{"parts": []any{map[string]any{"text": "Onc"}}},
			"finishReason": "STOP",
		},
	}}
	f.FilterGeminiChunk(chunk)
	want := []any{map[string]any{"text": ""}, map[string]any{"text": "Onc"}}
	got := chunk["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"]
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parts = %#v, want %#v", got, want)
	}
}

func TestEchoStreamFilterGeminiChunkUnspecifiedFinish(t *testing.T) {
	f := NewEchoStreamFilter("Once upon")
	chunk := map[string]any{"candidates": []any{
		map[string]any{
			"content":      map[string]any{"parts": []any{map[string]any{"text": "Onc"}}},
			"finishReason": "FINISH_REASON_UNSPECIFIED",
		},
	}}
	f.FilterGeminiChunk(chunk)
	parts := chunk["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"]
	if !reflect.DeepEqual(parts, []any{map[string]any{"text": ""}}) {
		t.Fatalf("parts = %#v", parts)
	}
}

func TestEchoStreamFilterThoughtPartsUntouched(t *testing.T) {
	f := NewEchoStreamFilter("Once upon")
	chunk := map[string]any{"candidates": []any{
		map[string]any{"content": map[string]any{"parts": []any{
			map[string]any{"text": "Once", "thought": true},
			map[string]any{"text": "Once upon!"},
		}}},
	}}
	f.FilterGeminiChunk(chunk)
	parts := chunk["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if parts[0].(map[string]any)["text"] != "Once" {
		t.Fatalf("thought part changed: %#v", parts[0])
	}
	if parts[1].(map[string]any)["text"] != "!" {
		t.Fatalf("ordinary part = %#v", parts[1])
	}
}

func TestEchoStreamFilterCandidateIndex(t *testing.T) {
	f := NewEchoStreamFilter("Once upon")
	chunk := map[string]any{"candidates": []any{
		map[string]any{
			"index":   float64(1),
			"content": map[string]any{"parts": []any{map[string]any{"text": "Once upon!"}}},
		},
	}}
	f.FilterGeminiChunk(chunk)
	parts := chunk["candidates"].([]any)[0].(map[string]any)["content"].(map[string]any)["parts"].([]any)
	if parts[0].(map[string]any)["text"] != "!" {
		t.Fatalf("indexed part = %#v", parts[0])
	}
}

func TestEchoStreamFilterFinalizeAndTailChunk(t *testing.T) {
	f := NewEchoStreamFilter("Once upon")
	chunk := map[string]any{"candidates": []any{
		map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "Onc"}}}},
	}}
	f.FilterGeminiChunk(chunk)
	tails := f.FinalizeGemini()
	wantTails := []PrefillTail{{Index: 0, Text: "Onc"}}
	if !reflect.DeepEqual(tails, wantTails) {
		t.Fatalf("tails = %#v, want %#v", tails, wantTails)
	}
	wantChunk := map[string]any{"candidates": []any{
		map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Onc"}}},
			"index":   0,
		},
	}}
	if got := BuildTailChunk(tails); !reflect.DeepEqual(got, wantChunk) {
		t.Fatalf("tail chunk = %#v, want %#v", got, wantChunk)
	}
	if got := BuildTailChunk(nil); got != nil {
		t.Fatalf("empty tails must build nil, got %#v", got)
	}
}

func TestEchoStreamFilterFilterAndTail(t *testing.T) {
	f := NewEchoStreamFilter("Once upon")
	resp := core.WrapGemini(map[string]any{"candidates": []any{
		map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "Onc"}}}},
	}})
	resp.SetModel("gemini-3.6-flash")
	out := f.Filter(resp)
	if out != resp {
		t.Fatal("Filter must return the same wrapper")
	}
	if out.Text() != "" {
		t.Fatalf("text = %q, want empty", out.Text())
	}
	tail := f.Tail()
	if tail == nil {
		t.Fatal("Tail must return a chunk while text is held")
	}
	if tail.Text() != "Onc" {
		t.Fatalf("tail text = %q", tail.Text())
	}
	if tail.Model() != "gemini-3.6-flash" {
		t.Fatalf("tail model = %q", tail.Model())
	}
	if f.Tail() != nil {
		t.Fatal("second Tail must be nil after finalize")
	}
	if f.Filter(nil) != nil {
		t.Fatal("Filter(nil) must be nil")
	}
}

func TestStripEchoFromResponse(t *testing.T) {
	withConfig(t, &config.Settings{PrefillFixStripEcho: true})
	data := map[string]any{"candidates": []any{
		map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "Once upon a time"}}}},
	}}
	resp := core.WrapGemini(data)
	resp.SetModel("gemini-3.6-flash")
	out := StripEchoFromResponse(resp, "Once upon")
	if out.Text() != " a time" {
		t.Fatalf("text = %q, want %q", out.Text(), " a time")
	}
	if out.Model() != "gemini-3.6-flash" {
		t.Fatalf("model = %q", out.Model())
	}

	withConfig(t, &config.Settings{PrefillFixStripEcho: false})
	resp = core.WrapGemini(map[string]any{"candidates": []any{
		map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": "Once upon a time"}}}},
	}})
	if got := StripEchoFromResponse(resp, "Once upon"); got.Text() != "Once upon a time" {
		t.Fatalf("strip disabled but text = %q", got.Text())
	}
	if StripEchoFromResponse(nil, "x") != nil {
		t.Fatal("nil response must stay nil")
	}
}
