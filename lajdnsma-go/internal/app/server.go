package app

import (
	"context"
	"net/http"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/dashboard"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/handlers"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/vertex"
	"lajdnsma-go/internal/web"
)

// StartStandaloneVertex loads settings and initializes the standalone service.
func StartStandaloneVertex(ctx context.Context) http.Handler {
	loadSettings()
	InitVertex(ctx)
	return vertexManager.Handler()
}

// BuildHandler 组装完整 HTTP 处理器（业务路由 + 控制台 API + 中间件）。
// main 与端到端测试共用同一套装配，避免测试路径与生产路径分叉。
func BuildHandler(application *App) http.Handler {
	dash := dashboard.New(dashboard.Deps{
		Keys:   application.Keys,
		Cache:  application.Cache,
		Active: application.Active,
		Models: gemini.GetAvailableModels,
		RefreshModels: func(ctx context.Context, keys []string) error {
			if len(keys) == 0 {
				return nil
			}
			return application.LoadModels(ctx, keys[0])
		},
		RefreshVertexModels: vertexManager.RefreshModelsConfigCache,
		PrepareCredentials: func(raw string) ([]map[string]any, error) {
			return vertexManager.PrepareCredentials(raw)
		},
		ReplaceCredentials: func(prepared []map[string]any) error {
			return vertexManager.ReplaceCredentials(prepared)
		},
		CredentialCount: func() int {
			return vertexManager.CredentialCount()
		},
	})
	dashMux := http.NewServeMux()
	dash.Register(dashMux)

	h := handlers.New(handlers.Deps{
		Config:  config.Get,
		Keys:    application.Keys,
		Runtime: NewRuntime(application),
		ListVertexModels: func(ctx context.Context) (map[string]any, error) {
			return vertex.ListModels(ctx, vertexManager)
		},
	})

	settings := config.Get()
	routes := web.Routes{
		ChatCompletions:    h.ChatCompletions,
		AIStudioChat:       h.AIStudioChat,
		VertexChat:         h.VertexChat,
		Responses:          h.Responses,
		ClaudeMessages:     h.ClaudeMessages,
		GeminiGenerate:     h.GeminiGenerate,
		Models:             h.Models,
		GeminiNativeModels: h.GeminiNativeModels,
		Embeddings:         h.Embeddings,
		VectorQuery:        h.VectorQuery,
		VectorInsert:       h.VectorInsert,
		Dashboard:          dashMux,
		ReportMiddleware:   observability.TrackHTTP,
	}
	return web.New(routes, web.Options{
		AllowedOrigins:    settings.AllowedOrigins,
		DashboardURL:      settings.DashboardURL,
		StaticDir:         web.EmbeddedFS(),
		LogRetentionHours: settings.LogRetentionHours,
	})
}
