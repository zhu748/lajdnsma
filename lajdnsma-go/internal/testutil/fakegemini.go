// Package testutil 提供测试用的假上游（Gemini / Vertex），
// 供各包与端到端测试复用，不参与生产构建路径。
package testutil

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// RecordedRequest 是一次被假上游接收到的请求快照。
type RecordedRequest struct {
	Method  string
	Path    string
	Query   string
	Headers http.Header
	Body    map[string]any
	RawBody string
}

// Gemini 是假 Gemini 上游：实现模型列表、generateContent、streamGenerateContent、
// batchEmbedContents，并允许按密钥注入失败（用于验证轮换与重试）。
type Gemini struct {
	Server *httptest.Server

	mu       sync.Mutex
	requests []RecordedRequest
	// FailFor 按 api key 指定要返回的 HTTP 状态码（0 表示成功）。
	FailFor map[string]int
	// BodyFor 按 api key 指定成功响应体（默认回显文本）。
	BodyFor map[string]string
	// StreamChunks 是流式响应返回的 JSON 块（默认两块 + 结束）。
	StreamChunks []string
	// Models 是 GET /v1beta/models 返回的模型名（带 "models/" 前缀）。
	Models []string
	// Embeddings 是 batchEmbedContents 返回的向量个数（默认与输入条数一致）。
	EmbeddingDim int
}

// NewGemini 启动假上游并在测试结束时自动关闭。
func NewGemini(t interface{ Cleanup(func()) }) *Gemini {
	g := &Gemini{
		FailFor:      map[string]int{},
		BodyFor:      map[string]string{},
		Models:       []string{"models/gemini-2.0-flash", "models/gemini-2.5-pro", "models/text-embedding-004"},
		EmbeddingDim: 3,
	}
	g.StreamChunks = []string{
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"你好"}]},"index":0}]}`,
		`{"candidates":[{"content":{"role":"model","parts":[{"text":"，世界"}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":4,"totalTokenCount":9}}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", g.handle)
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Server.Close)
	return g
}

// URL 返回假上游根地址（赋给 gemini.BaseURL / vertex.BaseURL）。
func (g *Gemini) URL() string { return g.Server.URL }

// Requests 返回已接收请求的副本。
func (g *Gemini) Requests() []RecordedRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]RecordedRequest, len(g.requests))
	copy(out, g.requests)
	return out
}

// Reset 清空记录与失败注入。
func (g *Gemini) Reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requests = nil
	g.FailFor = map[string]int{}
	g.BodyFor = map[string]string{}
}

// SetFail 指定某个密钥的下一次响应状态码。
func (g *Gemini) SetFail(apiKey string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.FailFor[apiKey] = status
}

// SetBody 指定某个密钥的成功响应体。
func (g *Gemini) SetBody(apiKey, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.BodyFor[apiKey] = body
}

func (g *Gemini) handle(w http.ResponseWriter, r *http.Request) {
	body := map[string]any{}
	raw := readAll(r)
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &body)
	}
	key := r.Header.Get("x-goog-api-key")
	if key == "" {
		key = r.URL.Query().Get("key")
	}

	g.mu.Lock()
	g.requests = append(g.requests, RecordedRequest{
		Method:  r.Method,
		Path:    r.URL.Path,
		Query:   r.URL.RawQuery,
		Headers: r.Header.Clone(),
		Body:    body,
		RawBody: raw,
	})
	failStatus := g.FailFor[key]
	customBody := g.BodyFor[key]
	models := append([]string(nil), g.Models...)
	chunks := append([]string(nil), g.StreamChunks...)
	dim := g.EmbeddingDim
	g.mu.Unlock()

	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/models"):
		items := make([]map[string]any, 0, len(models))
		for _, name := range models {
			items = append(items, map[string]any{
				"name":                       name,
				"displayName":                strings.TrimPrefix(name, "models/"),
				"supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"},
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": items})
		return
	case strings.HasSuffix(path, ":generateContent"):
		if failStatus != 0 {
			writeError(w, failStatus, "injected failure")
			return
		}
		if customBody != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(customBody))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"candidates": []any{map[string]any{
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "你好，世界"}}},
				"finishReason": "STOP",
				"index":        0,
			}},
			"usageMetadata": map[string]any{
				"promptTokenCount":     5,
				"candidatesTokenCount": 4,
				"totalTokenCount":      9,
			},
		})
		return
	case strings.HasSuffix(path, ":streamGenerateContent"):
		if failStatus != 0 {
			writeError(w, failStatus, "injected failure")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		for _, chunk := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
		return
	case strings.HasSuffix(path, ":batchEmbedContents"):
		if failStatus != 0 {
			writeError(w, failStatus, "injected failure")
			return
		}
		rawRequests, _ := body["requests"].([]any)
		count := len(rawRequests)
		if count == 0 {
			count = 1
		}
		embeddings := make([]any, 0, count)
		for i := 0; i < count; i++ {
			values := make([]any, 0, dim)
			for j := 0; j < dim; j++ {
				values = append(values, float64(i+1)/float64(j+1))
			}
			embeddings = append(embeddings, map[string]any{"values": values})
		}
		writeJSON(w, http.StatusOK, map[string]any{"embeddings": embeddings})
		return
	}
	writeError(w, http.StatusNotFound, "not found: "+path)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body, _ := json.Marshal(payload)
	_, _ = w.Write(body)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"code": status, "message": msg, "status": "INVALID_ARGUMENT"},
	})
}

func readAll(r *http.Request) string {
	if r.Body == nil {
		return ""
	}
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := r.Body.Read(tmp)
		buf = append(buf, tmp[:n]...)
		if err != nil {
			break
		}
	}
	return string(buf)
}
