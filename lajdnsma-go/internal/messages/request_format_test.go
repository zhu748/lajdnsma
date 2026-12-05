package messages

import (
	"reflect"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

func TestPrepareRequestMessages(t *testing.T) {
	tests := []struct {
		name       string
		req        *core.Request
		settings   *config.Settings
		wantGemini bool
		want       []map[string]any
		wantSystem map[string]any
		wantEcho   string
		wantErr    string
	}{
		{
			name:       "nil request",
			req:        nil,
			settings:   &config.Settings{},
			wantErr:    "Invalid request messages: request is required",
			wantGemini: false,
		},
		{
			name:       "gemini request is returned untouched",
			req:        core.NewGeminiRequest(map[string]any{"contents": []any{}}, "gemini-2.5-flash", true, "v1beta"),
			settings:   &config.Settings{},
			wantGemini: true,
			want:       nil,
			wantSystem: nil,
		},
		{
			name: "openai request converts system instruction",
			req: core.NewOpenAIRequest(&core.ChatCompletionRequest{
				Model: "gemini-2.5-flash",
				Messages: []map[string]any{
					{"role": "system", "content": "S"},
					{"role": "user", "content": "hi"},
				},
			}),
			settings:   &config.Settings{},
			wantGemini: false,
			want:       []map[string]any{textTurn("user", "hi")},
			wantSystem: map[string]any{"parts": []any{map[string]any{"text": "S"}}},
		},
		{
			name: "openai request falls back to the inner model",
			req: &core.Request{FormatType: "openai", OpenAI: &core.ChatCompletionRequest{
				Model:    "gemini-3.6-flash",
				Messages: []map[string]any{{"role": "user", "content": "hi"}, {"role": "assistant", "content": "Once upon"}},
			}},
			settings:   &config.Settings{RandomString: false, PrefillFix: true, PrefillFixPrompt: "GO"},
			wantGemini: false,
			want: []map[string]any{
				textTurn("user", "hi"),
				textTurn("model", "Once upon"),
				textTurn("user", "GO"),
			},
			wantEcho: "Once upon",
		},
		{
			name: "claude source protocol skips fake random turns",
			req: core.NewOpenAIRequest(&core.ChatCompletionRequest{
				Model:          "gemini-2.5-flash",
				SourceProtocol: "claude",
				Messages:       []map[string]any{{"role": "user", "content": "hi"}},
			}),
			settings:   &config.Settings{RandomString: true, RandomStringLength: 5},
			wantGemini: false,
			want:       []map[string]any{textTurn("user", "hi")},
		},
		{
			name: "responses source protocol skips fake random turns",
			req: core.NewOpenAIRequest(&core.ChatCompletionRequest{
				Model:          "gemini-2.5-flash",
				SourceProtocol: "responses",
				Messages:       []map[string]any{{"role": "user", "content": "hi"}},
			}),
			settings:   &config.Settings{RandomString: true, RandomStringLength: 5},
			wantGemini: false,
			want:       []map[string]any{textTurn("user", "hi")},
		},
		{
			name: "conversion errors are prefixed",
			req: core.NewOpenAIRequest(&core.ChatCompletionRequest{
				Model:    "gemini-2.5-flash",
				Messages: []map[string]any{{"role": "wizard", "content": "hi"}},
			}),
			settings: &config.Settings{},
			wantErr:  "Invalid request messages: Invalid role: wizard",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withConfig(t, tc.settings)
			SetCurrentPrefillEcho("stale")
			gotGemini, contents, system, err := PrepareRequestMessages(tc.req)
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error %q", tc.wantErr)
				}
				if err.Error() != tc.wantErr {
					t.Fatalf("error = %q, want %q", err.Error(), tc.wantErr)
				}
				if echo := CurrentPrefillEcho(); echo != "" {
					t.Fatalf("echo must be cleared on error, got %q", echo)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotGemini != tc.wantGemini {
				t.Fatalf("isGemini = %v, want %v", gotGemini, tc.wantGemini)
			}
			if !reflect.DeepEqual(contents, tc.want) {
				t.Fatalf("contents = %#v, want %#v", contents, tc.want)
			}
			if !reflect.DeepEqual(system, tc.wantSystem) {
				t.Fatalf("systemInstruction = %#v, want %#v", system, tc.wantSystem)
			}
			if echo := CurrentPrefillEcho(); echo != tc.wantEcho {
				t.Fatalf("current echo = %q, want %q", echo, tc.wantEcho)
			}
		})
	}
}

func TestPrepareRequestMessagesCtxReturnsEcho(t *testing.T) {
	withConfig(t, &config.Settings{RandomString: false, PrefillFix: true, PrefillFixPrompt: "GO"})
	req := core.NewOpenAIRequest(&core.ChatCompletionRequest{
		Model: "gemini-3.6-flash",
		Messages: []map[string]any{
			{"role": "user", "content": "hi"},
			{"role": "assistant", "content": "Once upon"},
		},
	})
	_, contents, _, echo, err := PrepareRequestMessagesCtx(t.Context(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if echo != "Once upon" {
		t.Fatalf("echo = %q", echo)
	}
	if len(contents) != 3 || contents[2]["parts"].([]any)[0].(map[string]any)["text"] != "GO" {
		t.Fatalf("contents = %#v", contents)
	}
}

func TestPrepareRequestMessagesErrorType(t *testing.T) {
	withConfig(t, &config.Settings{})
	_, _, _, err := PrepareRequestMessages(core.NewOpenAIRequest(&core.ChatCompletionRequest{
		Messages: []map[string]any{{"role": "wizard", "content": "hi"}},
	}))
	ve, ok := err.(*ValidationError)
	if !ok {
		t.Fatalf("error type = %T", err)
	}
	if ve.Status != 400 {
		t.Fatalf("status = %d", ve.Status)
	}
}
