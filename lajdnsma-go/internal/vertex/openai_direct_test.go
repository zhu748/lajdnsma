package vertex

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/observability"
)

func TestOpenAIDirectRetryAfterUnauthorized(t *testing.T) {
	_, privateKey := generateTestKey(t)
	settings := config.Get()
	t.Cleanup(func() { config.Set(settings) })
	t.Setenv("CREDENTIALS_DIR", t.TempDir())
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")

	for _, tc := range []struct {
		name        string
		stream      bool
		fake        bool
		statuses    []int
		wantSuccess bool
	}{
		{"nonstream", false, false, []int{401, 200}, true},
		{"true stream", true, false, []int{401, 200}, true},
		{"fake stream", true, true, []int{401, 200}, true},
		{"second rejection", false, false, []int{401, 401}, false},
		{"server error", false, false, []int{500}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config.Update(func(s *config.Settings) { s.FakeStreaming = tc.fake })
			var exchanges atomic.Int32
			oauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"access_token":"synthetic-%d","expires_in":3600}`, exchanges.Add(1))
			}))
			t.Cleanup(oauth.Close)
			cred := &Credential{
				ProjectID: "test-project", ClientEmail: "direct@example.invalid",
				PrivateKeyPEM: privateKey, TokenURI: oauth.URL, QuotaProjectID: "test-quota-project",
			}
			manager := NewManager()
			t.Cleanup(manager.Close)
			manager.setCredentialManager(&CredentialManager{inMemory: []*credentialEntry{
				{Credential: cred, ProjectID: cred.ProjectID},
			}})
			endpoint := openaiDirectEndpointURL(cred.ProjectID)
			trueStream := tc.stream && !tc.fake
			var initialBody string
			var calls atomic.Int32
			_, release := manager.clients.acquire(poolKey{Kind: "openai", Endpoint: endpoint, Identity: cred.identity()}, func() *http.Client {
				return &http.Client{Transport: vertexTestTransport(func(r *http.Request) (*http.Response, error) {
					call := int(calls.Add(1))
					if call > len(tc.statuses) {
						return nil, fmt.Errorf("unexpected upstream call %d", call)
					}
					if got := r.Header.Get("Authorization"); got != fmt.Sprintf("Bearer synthetic-%d", call) {
						t.Errorf("call %d authorization = %q", call, got)
					}
					if r.URL.String() != openaiChatCompletionsURL(endpoint) || r.Header.Get("X-Goog-User-Project") != cred.QuotaProjectID ||
						(r.Header.Get("Accept") == "text/event-stream") != trueStream {
						t.Errorf("unexpected URL or request headers on call %d", call)
					}
					defer r.Body.Close()
					raw, err := io.ReadAll(r.Body)
					if err != nil {
						return nil, err
					}
					if call == 1 {
						initialBody = string(raw)
					} else if string(raw) != initialBody {
						t.Error("retry changed the request body")
					}
					if !strings.Contains(string(raw), fmt.Sprintf(`"stream":%t`, trueStream)) {
						t.Errorf("wrong upstream stream mode: %s", raw)
					}
					status := tc.statuses[call-1]
					body := `{"error":{"message":"mock upstream error"}}`
					if status == http.StatusOK && trueStream {
						body = "data: " + `{"choices":[{"index":0,"delta":{"content":"OK"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
					} else if status == http.StatusOK {
						body = `{"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				})}
			})
			release()

			req := core.NewOpenAIRequest(&core.ChatCompletionRequest{
				Model: "[PAY]gemini-2.5-pro-openai", Stream: tc.stream,
				Messages: []map[string]any{{"role": "user", "content": "hello"}},
			})
			report := observability.NewRequestReport("/v1/chat/completions", "openai")
			ctx := observability.WithReport(t.Context(), report)
			result, err := manager.ChatCompletions(ctx, nil, req, "")
			if err != nil {
				t.Fatal(err)
			}
			body := result.Body
			if result.Stream != nil {
				defer result.Stream.Close()
				body, err = io.ReadAll(result.Stream)
				if err != nil || !strings.Contains(string(body), "data: [DONE]") {
					t.Fatalf("stream response = %q, err = %v", body, err)
				}
			}
			if tc.wantSuccess {
				if result.StatusCode != 200 || !strings.Contains(string(body), `"content":"OK"`) {
					t.Fatalf("chat response = %d %s", result.StatusCode, body)
				}
			} else if result.StatusCode != 500 {
				t.Fatalf("chat error = %d %s", result.StatusCode, body)
			}
			want := len(tc.statuses)
			attempts := report.Snapshot()["attempts"].([]*observability.AttemptRecord)
			if int(calls.Load()) != want || int(exchanges.Load()) != want || len(attempts) != want {
				t.Fatalf("upstream calls = %d, OAuth exchanges = %d, observed attempts = %d; want %d", calls.Load(), exchanges.Load(), len(attempts), want)
			}
			if attempts[0].Outcome != "失败" {
				t.Errorf("first attempt = %q, want failure", attempts[0].Outcome)
			}
			for i, attempt := range attempts {
				if attempt.EndedMS == nil {
					t.Errorf("attempt %d was left running", i+1)
				}
				if tc.statuses[i] != http.StatusOK && (attempt.StatusCode == nil || *attempt.StatusCode != tc.statuses[i]) {
					t.Errorf("attempt %d did not record HTTP %d", i+1, tc.statuses[i])
				}
			}
		})
	}
}
