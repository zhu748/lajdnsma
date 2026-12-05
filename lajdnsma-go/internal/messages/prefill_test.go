package messages

import (
	"reflect"
	"testing"
)

func TestNeedsModelTurnFix(t *testing.T) {
	tests := []struct {
		name    string
		model   string
		include []string
		exclude []string
		want    bool
	}{
		{name: "gemini 2.5 pro", model: "gemini-2.5-pro", want: false},
		{name: "gemini 3.5 flash", model: "gemini-3.5-flash", want: false},
		{name: "gemini 3.5 flash lite", model: "gemini-3.5-flash-lite", want: true},
		{name: "gemini 3.6 flash", model: "gemini-3.6-flash", want: true},
		{name: "gemini 4", model: "gemini-4-argon", want: true},
		{name: "gemma 4", model: "gemma-4-x", want: true},
		{name: "gemini 4.0 pro", model: "gemini-4.0-pro", want: true},
		{name: "models prefix", model: "models/gemini-3.6-flash", want: true},
		{name: "search suffix", model: "gemini-3.6-flash-search", want: true},
		{name: "latest suffix", model: "gemini-3.6-pro-latest", want: true},
		{name: "upper case", model: "GEMINI-3.6-FLASH", want: true},
		{name: "whitespace", model: "  gemini-3.6-flash  ", want: true},
		{name: "gemini 3.5 bare", model: "gemini-3.5", want: false},
		{name: "gemini 3.5 flash preview", model: "gemini-3.5-flash-preview-09-2025", want: false},
		{name: "other vendor", model: "gpt-4o", want: false},
		{name: "empty", model: "", want: false},
		{name: "extra include", model: "gemini-2.5-pro", include: []string{"gemini-2.5-pro"}, want: true},
		{name: "extra include miss", model: "gemini-2.5-flash", include: []string{"gemini-2.5-pro"}, want: false},
		{name: "exclude wins", model: "gemini-3.6-flash", exclude: []string{"gemini-3.6"}, want: false},
		{name: "exclude does not affect others", model: "gemini-3.5-flash-lite", exclude: []string{"gemini-3.6"}, want: true},
		{name: "exclude pattern is decoration stripped", model: "gemini-3.6-flash", exclude: []string{"Gemini-3.6-Flash"}, want: false},
		{name: "exclude models prefix pattern", model: "gemini-3.6-flash", exclude: []string{"models/gemini-3.6"}, want: false},
		{name: "glob include", model: "gemini-3.6-flash-lite", include: []string{"gemini-3.*-lite"}, want: true},
		{name: "glob include miss", model: "gemini-3.6-flash", include: []string{"gemini-3.*-lite"}, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := NeedsModelTurnFix(tc.model, tc.include, tc.exclude); got != tc.want {
				t.Fatalf("NeedsModelTurnFix(%q, %#v, %#v) = %v, want %v", tc.model, tc.include, tc.exclude, got, tc.want)
			}
		})
	}
}

func TestApplyPrefillModelsAndTrailingTurns(t *testing.T) {
	turn := func(role, text string) map[string]any {
		return map[string]any{"role": role, "parts": []any{map[string]any{"text": text}}}
	}
	empty := map[string]any{"role": "model", "parts": []any{}}
	user := turn("user", "question")
	model := turn("model", "prefix")
	tests := []struct {
		name  string
		turns []map[string]any
		want  []map[string]any
		echo  string
	}{
		{"empty trailing turn", []map[string]any{user, model, empty}, []map[string]any{user, model, empty, turn("user", DefaultPrefillFixPrompt)}, "prefix"},
		{"model only", []map[string]any{turn("model", `a"b`)}, []map[string]any{turn("user", PrefillFallbackInstructionPrefix+`"a\"b"`)}, `a"b`},
		{"ends in user", []map[string]any{model, user, empty}, []map[string]any{model, user, empty}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, echo := ApplyPrefillFix(tc.turns, "gemini-3.6-flash", "", nil)
			if !reflect.DeepEqual(got, tc.want) || echo != tc.echo {
				t.Fatalf("turns=%v echo=%q, want %v and %q", got, echo, tc.want, tc.echo)
			}
		})
	}
}
