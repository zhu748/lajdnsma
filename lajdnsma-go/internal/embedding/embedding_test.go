package embedding

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"lajdnsma-go/internal/keypool"
)

func TestParseEmbeddingRequest(t *testing.T) {
	request, err := ParseEmbeddingRequest(map[string]any{"input": "hello", "model": "models/text-embedding-004"})
	if err != nil {
		t.Fatal(err)
	}
	if request.Model != "models/text-embedding-004" || request.EncodingFormat != "float" {
		t.Fatalf("request = %+v", request)
	}
	if inputs := request.Inputs(); len(inputs) != 1 || inputs[0] != "hello" {
		t.Fatalf("inputs = %v", inputs)
	}

	request, err = ParseEmbeddingRequest(map[string]any{"input": []any{"a", "b"}, "model": "m", "encoding_format": "base64"})
	if err != nil {
		t.Fatal(err)
	}
	if request.EncodingFormat != "base64" || len(request.Inputs()) != 2 {
		t.Fatalf("request = %+v", request)
	}

	// 缺少 model → 422（FastAPI 形状）。
	_, err = ParseEmbeddingRequest(map[string]any{"input": "hi"})
	var validation *ValidationError
	if !errors.As(err, &validation) || len(validation.Detail) != 1 {
		t.Fatalf("err = %v", err)
	}
	if validation.Detail[0]["type"] != "missing" || validation.Detail[0]["msg"] != "Field required" {
		t.Fatalf("detail = %v", validation.Detail)
	}

	// 空列表 → too_short。
	_, err = ParseEmbeddingRequest(map[string]any{"input": []any{}, "model": "m"})
	if !errors.As(err, &validation) || validation.Detail[0]["type"] != "too_short" {
		t.Fatalf("err = %v", err)
	}

	// 非法 encoding_format → literal_error。
	_, err = ParseEmbeddingRequest(map[string]any{"input": "hi", "model": "m", "encoding_format": "hex"})
	if !errors.As(err, &validation) || validation.Detail[0]["type"] != "literal_error" {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateEmbeddingsAgainstStub(t *testing.T) {
	original := BaseURL
	defer func() { BaseURL = original }()

	var seen map[string]any
	var seenPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&seen)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"embeddings":[{"values":[1.5,-2.25]},{"values":[0.5]}]}`))
	}))
	defer server.Close()
	BaseURL = server.URL

	response, err := NewClient("AIzaSyTEST").CreateEmbeddings(context.Background(), &EmbeddingRequest{
		Input: []string{"a", "b"}, Model: "models/gemini-embedding-001",
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenPath != "/v1beta/models/gemini-embedding-001:batchEmbedContents" {
		t.Fatalf("path = %s", seenPath)
	}
	requests, _ := seen["requests"].([]any)
	if len(requests) != 2 {
		t.Fatalf("requests = %v", seen["requests"])
	}
	first, _ := requests[0].(map[string]any)
	if first["model"] != "models/gemini-embedding-001" {
		t.Fatalf("first = %v", first)
	}
	if response.Object != "list" || response.Model != "gemini-embedding-001" || len(response.Data) != 2 {
		t.Fatalf("response = %+v", response)
	}
	if response.Data[0].Index != 0 || response.Data[1].Index != 1 || response.Data[0].Object != "embedding" {
		t.Fatalf("data = %+v", response.Data)
	}
	if response.Usage.TotalTokens != 0 || response.Usage.PromptTokens != 0 {
		t.Fatalf("usage = %+v", response.Usage)
	}
}

func TestCreateEmbeddingsBase64(t *testing.T) {
	original := BaseURL
	defer func() { BaseURL = original }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"embeddings":[{"values":[1.0,2.0]}]}`))
	}))
	defer server.Close()
	BaseURL = server.URL

	response, err := NewClient("k").CreateEmbeddings(context.Background(), &EmbeddingRequest{
		Input: "x", Model: "m", EncodingFormat: "base64",
	})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := response.Data[0].Embedding.(string)
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) != 8 {
		t.Fatalf("encoded = %q err = %v", encoded, err)
	}
	if bits := math.Float32frombits(uint32(raw[0]) | uint32(raw[1])<<8 | uint32(raw[2])<<16 | uint32(raw[3])<<24); bits != 1.0 {
		t.Fatalf("first float = %v", bits)
	}
}

func TestCreateEmbeddingsCountMismatch(t *testing.T) {
	original := BaseURL
	defer func() { BaseURL = original }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"embeddings":[]}`))
	}))
	defer server.Close()
	BaseURL = server.URL

	_, err := NewClient("k").CreateEmbeddings(context.Background(), &EmbeddingRequest{Input: "x", Model: "m"})
	if err == nil || !strings.Contains(err.Error(), "unexpected number of embeddings") {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateEmbeddingsRejectsInvalidVectors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		input  any
		format string
	}{
		{"missing values", `{"embeddings":[{}]}`, "text", "float"},
		{"non-numeric component", `{"embeddings":[{"values":[null]}]}`, "text", "float"},
		{"float32 overflow", `{"embeddings":[{"values":[1e100]}]}`, "text", "base64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(upstream.Close)
			old := BaseURL
			BaseURL = upstream.URL
			t.Cleanup(func() { BaseURL = old })
			req := &EmbeddingRequest{Input: tc.input, Model: "test-model", EncodingFormat: tc.format}
			result, err := NewClient("test-key").CreateEmbeddings(t.Context(), req)
			if err == nil || result != nil {
				t.Fatalf("invalid vector returned %v, %v", result, err)
			}
		})
	}
}

func TestCreateEmbeddingsUpstreamError(t *testing.T) {
	original := BaseURL
	defer func() { BaseURL = original }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"quota"}}`))
	}))
	defer server.Close()
	BaseURL = server.URL

	_, err := NewClient("k").CreateEmbeddings(context.Background(), &EmbeddingRequest{Input: "x", Model: "m"})
	var status *UpstreamStatusError
	if !errors.As(err, &status) || status.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("err = %v", err)
	}
	code, body := ErrorBody(err)
	if code != http.StatusInternalServerError {
		t.Fatalf("code = %d", code)
	}
	if body["detail"] != "An unexpected error occurred. Please try again later." {
		t.Fatalf("body = %v", body)
	}
}

func TestVectorHandlersValidation(t *testing.T) {
	keys := keypool.New()

	_, err := HandleVectorQuery(context.Background(), map[string]any{"model": "m"}, keys)
	var requestErr *RequestError
	if !errors.As(err, &requestErr) || requestErr.Detail != "searchText 必须是非空字符串" {
		t.Fatalf("err = %v", err)
	}

	_, err = HandleVectorQuery(context.Background(), map[string]any{"searchText": "hi"}, keys)
	if !errors.As(err, &requestErr) || requestErr.Detail != "缺少有效的 model 参数" {
		t.Fatalf("err = %v", err)
	}

	_, err = HandleVectorInsert(context.Background(), map[string]any{"model": "m", "items": []any{}}, keys)
	if !errors.As(err, &requestErr) || !strings.Contains(requestErr.Detail, "items 必须包含 1 至 100 个对象") {
		t.Fatalf("err = %v", err)
	}

	_, err = HandleVectorInsert(context.Background(), map[string]any{"model": "m", "items": []any{map[string]any{"text": " "}}}, keys)
	if !errors.As(err, &requestErr) || requestErr.Detail != "每个写入对象都必须包含非空的 text 字符串" {
		t.Fatalf("err = %v", err)
	}
}
