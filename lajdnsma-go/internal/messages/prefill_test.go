package messages

import (
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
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

func TestShouldApplyPrefill(t *testing.T) {
	tests := []struct {
		name    string
		model   string
		enabled bool
		include []string
		exclude []string
		want    bool
	}{
		{name: "enabled and supported model", model: "gemini-3.6-flash", enabled: true, want: true},
		{name: "disabled", model: "gemini-3.6-flash", enabled: false, want: false},
		{name: "empty model", model: "", enabled: true, want: false},
		{name: "unsupported model", model: "gemini-2.5-pro", enabled: true, want: false},
		{name: "include list", model: "gemini-2.5-pro", enabled: true, include: []string{"gemini-2.5-pro"}, want: true},
		{name: "exclude list", model: "gemini-3.6-flash", enabled: true, exclude: []string{"gemini-3.6-flash"}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withConfig(t, &config.Settings{
				PrefillFix:              tc.enabled,
				PrefillFixModels:        tc.include,
				PrefillFixExcludeModels: tc.exclude,
			})
			if got := ShouldApplyPrefill(tc.model); got != tc.want {
				t.Fatalf("ShouldApplyPrefill(%q) = %v, want %v", tc.model, got, tc.want)
			}
			if got := PrefillFixEnabled(); got != tc.enabled {
				t.Fatalf("PrefillFixEnabled() = %v, want %v", got, tc.enabled)
			}
		})
	}
}

func TestPrefillPrompt(t *testing.T) {
	withConfig(t, &config.Settings{})
	if got := PrefillPrompt(); got != DefaultPrefillFixPrompt {
		t.Fatalf("default prompt = %q", got)
	}
	withConfig(t, &config.Settings{PrefillFixPrompt: "KEEP GOING"})
	if got := PrefillPrompt(); got != "KEEP GOING" {
		t.Fatalf("custom prompt = %q", got)
	}
}

func TestPrefillState(t *testing.T) {
	withConfig(t, &config.Settings{
		RandomString:        false,
		PrefillFix:          true,
		PrefillFixStripEcho: true,
	})
	state := NewPrefillState("gemini-3.6-flash")
	if state.Model() != "gemini-3.6-flash" {
		t.Fatalf("model = %q", state.Model())
	}
	if state.Applied() {
		t.Fatal("fresh state must not be applied")
	}
	messages := []map[string]any{
		{"role": "user", "content": "hi"},
		{"role": "assistant", "content": "Once upon"},
	}
	if echo := state.ExpectedEcho(messages); echo != "Once upon" {
		t.Fatalf("ExpectedEcho = %q", echo)
	}
	if !state.Prepare(messages) {
		t.Fatal("Prepare must report applied")
	}
	if !state.Applied() || state.Echo() != "Once upon" {
		t.Fatalf("state = applied %v echo %q", state.Applied(), state.Echo())
	}
	filter := state.NewFilter()
	if filter.Prefill() != "Once upon" {
		t.Fatalf("filter prefill = %q", filter.Prefill())
	}

	state = NewPrefillState("gemini-2.5-pro")
	if state.Prepare(messages) {
		t.Fatal("unsupported model must not apply prefill fix")
	}
	if state.NewFilter().Prefill() != "" {
		t.Fatal("filter must be transparent without echo")
	}
}

func TestPrefillStateNewFilterHonoursStripFlag(t *testing.T) {
	withConfig(t, &config.Settings{PrefillFixStripEcho: false})
	state := NewPrefillState("gemini-3.6-flash")
	state.SetEcho("Once upon")
	if state.NewFilter().Prefill() != "" {
		t.Fatal("PREFILL_FIX_STRIP_ECHO=false must disable echo filtering")
	}
}

func TestCurrentPrefillEcho(t *testing.T) {
	SetCurrentPrefillEcho("abc")
	t.Cleanup(func() { SetCurrentPrefillEcho("") })
	if got := CurrentPrefillEcho(); got != "abc" {
		t.Fatalf("CurrentPrefillEcho = %q", got)
	}
	if got := GetCurrentPrefillEcho(); got != "abc" {
		t.Fatalf("GetCurrentPrefillEcho = %q", got)
	}
}

func TestBuildPrefillFallbackInstruction(t *testing.T) {
	got := BuildPrefillFallbackInstruction("Once upon")
	if !strings.HasPrefix(got, PrefillFallbackInstructionPrefix) {
		t.Fatalf("instruction %q does not start with prefix", got)
	}
	if !strings.HasSuffix(got, `"Once upon"`) {
		t.Fatalf("instruction %q does not end with JSON string", got)
	}
}

func TestExtractTrailingModelPrefill(t *testing.T) {
	tests := []struct {
		name     string
		contents []map[string]any
		wantText string
		wantRole string
		wantIdx  int
		wantOK   bool
	}{
		{
			name: "trailing model text",
			contents: []map[string]any{
				textTurn("user", "hi"),
				textTurn("model", "Once upon"),
			},
			wantText: "Once upon", wantRole: "user", wantIdx: 1, wantOK: true,
		},
		{
			name: "thought parts are ignored",
			contents: []map[string]any{
				textTurn("user", "hi"),
				{"role": "model", "parts": []any{map[string]any{"text": "x", "thought": true}}},
			},
			wantOK: false,
		},
		{
			name: "function call part is not a prefill",
			contents: []map[string]any{
				textTurn("user", "hi"),
				{"role": "model", "parts": []any{map[string]any{"functionCall": map[string]any{"name": "f"}}}},
			},
			wantOK: false,
		},
		{
			name:     "empty contents",
			contents: nil,
			wantOK:   false,
		},
		{
			name: "last turn is user",
			contents: []map[string]any{
				textTurn("model", "a"),
				textTurn("user", "hi"),
			},
			wantOK: false,
		},
		{
			name: "concatenates model text parts",
			contents: []map[string]any{
				textTurn("user", "hi"),
				{"role": "model", "parts": []any{map[string]any{"text": "Once"}, map[string]any{"text": " upon"}}},
			},
			wantText: "Once upon", wantRole: "user", wantIdx: 1, wantOK: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text, role, idx, ok := ExtractTrailingModelPrefill(tc.contents)
			if ok != tc.wantOK || text != tc.wantText || role != tc.wantRole || idx != tc.wantIdx {
				t.Fatalf("got (%q, %q, %d, %v), want (%q, %q, %d, %v)",
					text, role, idx, ok, tc.wantText, tc.wantRole, tc.wantIdx, tc.wantOK)
			}
		})
	}
}
