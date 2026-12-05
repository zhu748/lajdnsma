package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestGatewayOpenAPIAndDocumentationRoutes(t *testing.T) {
	h := New(Routes{}, Options{DashboardURL: "/panel/", StaticDir: testFS()})

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	var spec struct {
		OpenAPI    string `json:"openapi"`
		Paths      map[string]map[string]json.RawMessage
		Components struct {
			Schemas map[string]json.RawMessage
		}
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &spec) != nil || spec.OpenAPI != "3.1.0" {
		t.Fatalf("OpenAPI response: %d %q", rec.Code, rec.Body.String())
	}
	for path, method := range map[string]string{
		"/panel": "head", "/v1/chat/completions": "post", "/v1/responses": "post",
		"/v1/messages": "post", "/gemini/{api_version}/models/{model_and_responseType}": "post",
		"/v1/embeddings": "post", "/api/dashboard-data": "get",
	} {
		if len(spec.Paths[path][method]) == 0 {
			t.Errorf("missing OpenAPI operation %s %s", method, path)
		}
	}
	if _, found := spec.Paths["/"]; found {
		t.Error("OpenAPI advertises the dashboard on the wrong path")
	}
	var aistudio struct {
		Responses map[string]struct {
			Content map[string]struct {
				Schema struct {
					AnyOf []struct {
						Ref string `json:"$ref"`
					}
				}
			}
		}
	}
	if err := json.Unmarshal(spec.Paths["/aistudio/chat/completions"]["post"], &aistudio); err != nil {
		t.Fatalf("AI Studio operation: %v", err)
	}
	content := aistudio.Responses["200"].Content
	var refs []string
	for _, schema := range content["application/json"].Schema.AnyOf {
		refs = append(refs, schema.Ref)
	}
	for _, name := range []string{"ChatCompletionResponse", "GeminiGenerateContentResponse"} {
		if !slices.Contains(refs, "#/components/schemas/"+name) || len(spec.Components.Schemas[name]) == 0 {
			t.Errorf("AI Studio response missing schema %s", name)
		}
	}
	if _, ok := content["text/event-stream"]; !ok {
		t.Error("AI Studio response missing SSE media type")
	}
	for path, marker := range map[string]string{
		"/docs": "SwaggerUIBundle", "/redoc": "Redoc.init", "/docs/oauth2-redirect": "swaggerUIRedirectOauth2",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), marker) ||
			!strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s returned %d and %s", path, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
}
