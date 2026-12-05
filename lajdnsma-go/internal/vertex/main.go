package vertex

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"lajdnsma-go/internal/auth"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/handlers"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/web"
)

// Handler assembles the routes of the independent Vertex deployment.
func (m *Manager) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/chat/completions", m.handleChatCompletions)
	mux.HandleFunc("GET /v1/models", m.handleListModels)
	mux.HandleFunc("GET /vertex/health", m.handleHealth)
	mux.HandleFunc("GET /vertex/status", func(w http.ResponseWriter, r *http.Request) {
		infoLog(r.Context(), "收到服务状态检查请求")
		handlers.WriteJSON(w, http.StatusOK, "", []byte(`{"status":"online"}`))
	})
	mux.HandleFunc("GET /{$}", web.Health)
	mux.HandleFunc("GET /health", web.Health)
	web.RegisterVertexDocs(mux)
	return web.WithMiddleware(web.JSONMux(mux), config.Get().AllowedOrigins, observability.TrackHTTP)
}

// ServeHTTP allows embedding the standalone service as a handler.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.Handler().ServeHTTP(w, r)
}

// Startup initializes the standalone service and logs the credential check.
func (m *Manager) Startup(ctx context.Context) {
	if err := m.Init(ctx); err != nil {
		warnLog(ctx, fmt.Sprintf("初始化 Vertex 凭证失败: %v", err))
		return
	}
	infoLog(ctx, "Vertex 凭证初始化检查成功")
}

func (m *Manager) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	token := auth.ExtractBearerToken(r.Header.Get("Authorization"))
	if !validateAPIKey(token) {
		handlers.WriteDetail(w, http.StatusUnauthorized, "Unauthorized: Invalid token")
		return
	}
	request, ok := handlers.ReadStandaloneVertexChat(w, r)
	if !ok {
		return
	}
	result, err := m.ChatCompletions(r.Context(), r, request, token)
	if err != nil {
		errorLog(r.Context(), fmt.Sprintf("请求处理失败：%s", err))
		response := jsonResult(500, createOpenAIErrorResponse(500, "Internal server error", "server_error"))
		handlers.WriteResult(w, (*handlers.Result)(response))
		return
	}
	handlers.WriteResult(w, (*handlers.Result)(result))
}

func (m *Manager) handleListModels(w http.ResponseWriter, r *http.Request) {
	if !validateAPIKey(auth.ExtractBearerToken(r.Header.Get("Authorization"))) {
		handlers.WriteDetail(w, http.StatusUnauthorized, "Unauthorized: Invalid token")
		return
	}
	payload, err := ListModels(r.Context(), m)
	if err != nil {
		handlers.WriteInternalError(w, err.Error())
		return
	}
	body, err := core.MarshalJSON(payload)
	if err != nil {
		handlers.WriteInternalError(w, err.Error())
		return
	}
	handlers.WriteJSON(w, http.StatusOK, "", body)
}

func (m *Manager) handleHealth(w http.ResponseWriter, r *http.Request) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || token == "" {
		handlers.WriteDetail(w, http.StatusForbidden, "Not authenticated")
		return
	}
	if !validateAPIKey(token) {
		handlers.WriteDetail(w, http.StatusUnauthorized, "Invalid API key")
		return
	}
	web.Health(w, r)
}
