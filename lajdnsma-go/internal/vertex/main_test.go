package vertex

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

func TestStandaloneVertexHTTP(t *testing.T) {
	previous := config.Get()
	t.Cleanup(func() { config.Set(previous) })
	t.Setenv("PASSWORD", "standalone-password")
	t.Setenv("VERTEX_EXPRESS_API_KEY", "synthetic-express-key")
	t.Setenv("ALLOWED_ORIGINS", "https://client.example")
	t.Setenv("CREDENTIALS_DIR", t.TempDir())
	t.Setenv("RANDOM_STRING", "false")
	config.Set(config.Load())

	m := NewManager()
	t.Cleanup(m.Close)
	key := newExpressClient(m.Config(), "synthetic-express-key").key
	calls := 0
	_, release := m.clients.acquire(key, func() *http.Client {
		return &http.Client{Transport: vertexTestTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			generation := core.GetMap(payload, "generationConfig")
			if generation["temperature"] != float64(1) || generation["topP"] != 0.8 {
				t.Errorf("unexpected standalone generation defaults: %s", body)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
				`{"candidates":[{"content":{"role":"model","parts":[{"text":"local Vertex response"}]},"finishReason":"STOP"}]}`))}, nil
		})}
	})
	release()
	h := m.Handler()

	const chatBody = `{"model":"[EXPRESS] gemini-2.5-flash","top_p":"0.8","messages":[{"role":"user","content":"hi"}]}`
	for _, tc := range []struct {
		method, path, token, body, marker string
		status                            int
	}{
		{"GET", "/", "", "", `"ok"`, 200},
		{"GET", "/health", "", "", `"ok"`, 200},
		{"GET", "/vertex/status", "", "", `"online"`, 200},
		{"GET", "/vertex/health", "", "", "Not authenticated", 403},
		{"GET", "/vertex/health", "Bearer wrong", "", "Invalid API key", 401},
		{"GET", "/vertex/health", "Bearer standalone-password", "", `"ok"`, 200},
		{"GET", "/v1/models", "Bearer wrong", "", "Unauthorized", 401},
		{"GET", "/unmapped", "", "", "Not Found", 404},
		{"POST", "/vertex/status", "", "", "Method Not Allowed", 405},
		{"GET", "/openapi.json", "", "", `"OpenAIRequest"`, 200},
		{"POST", "/v1/chat/completions", "Bearer wrong", chatBody, "Unauthorized", 401},
		{"POST", "/v1/chat/completions", "Bearer standalone-password", `{"model":"m","messages":[{}]}`, `["body","messages",0,"role"]`, 422},
		{"POST", "/v1/chat/completions", "Bearer standalone-password", chatBody, "local Vertex response", 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", tc.token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.marker) {
			t.Errorf("%s %s = %d %s, want %d containing %s", tc.method, tc.path, rec.Code, rec.Body.String(), tc.status, tc.marker)
		}
	}
	if calls != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls)
	}

	preflight := httptest.NewRequest(http.MethodOptions, "/v1/chat/completions", nil)
	preflight.Header.Set("Origin", "https://client.example")
	preflight.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, preflight)
	if rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "https://client.example" {
		t.Errorf("CORS result: %d %v", rec.Code, rec.Header())
	}
}
