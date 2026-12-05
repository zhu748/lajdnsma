package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/protocol/openai"
)

// VertexRequestBuilder 对应 vertex_request_adapter.build_vertex_openai_request。
// Go 侧没有 internal/vertex（Python 的 app/vertex 是 google-genai SDK 子系统），因此由 main 注入。
var VertexRequestBuilder func(req *core.ChatCompletionRequest) *core.Request

// VertexHandler 是 Vertex 聊天后端；未注入时 HandleVertexChat 返回 500。
var VertexHandler func(ctx context.Context, httpReq *http.Request, req *core.Request) (*ChatResult, error)

// HandleAistudioChat 对应 chat_routes.aistudio_chat_completions：
// 先做入参归一化（normalize_chat_messages / n=1），再走 chat_orchestrator。
func (rt *Runtime) HandleAistudioChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*ChatResult, error) {
	if req == nil {
		return detailResult(http.StatusBadRequest, "Request body is required"), nil
	}
	observability.RouteRequest(ctx, "AI Studio", req)
	if invalid := normalizeChatInput(req); invalid != nil {
		return invalid, nil
	}
	result, err := rt.aistudioChat(ctx, req, httpReq)
	result, err = finalizeChatResult(result, err)
	// 对应 `if isinstance(response, dict) and response.get("error"): JSONResponse(response, 503)`
	if err == nil && result != nil && result.Stream == nil && bodyHasError(result.Body) {
		result.StatusCode = http.StatusServiceUnavailable
	}
	return result, err
}

// HandleVertexChat 对应 chat_routes.vertex_chat_completions。
func (rt *Runtime) HandleVertexChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*ChatResult, error) {
	if req == nil {
		return detailResult(http.StatusBadRequest, "Request body is required"), nil
	}
	observability.RouteRequest(ctx, "Vertex AI", req)
	if invalid := normalizeChatInput(req); invalid != nil {
		return invalid, nil
	}
	vertexReq := req
	if VertexRequestBuilder != nil && req.OpenAI != nil {
		vertexReq = VertexRequestBuilder(req.OpenAI)
	}
	if VertexHandler == nil {
		logging.Errorf(ctx, "Vertex AI 后端未配置")
		return detailResult(http.StatusInternalServerError, "Vertex AI backend is not configured"), nil
	}
	return VertexHandler(ctx, httpReq, vertexReq)
}

// normalizeChatInput 对应 chat_routes._normalize_chat_input（仅 OpenAI 格式请求需要）。
func normalizeChatInput(req *core.Request) *ChatResult {
	if req.OpenAI == nil {
		return nil
	}
	if err := messages.NormalizeChatMessages(req.OpenAI.Messages); err != nil {
		return detailResult(http.StatusBadRequest, err.Error())
	}
	if req.OpenAI.NOrDefault() != 1 {
		return detailResult(http.StatusBadRequest, "AI Studio conversion currently supports n=1 only")
	}
	return nil
}

// aistudioChat 对应 chat_orchestrator.handle_aistudio_chat_completion。
func (rt *Runtime) aistudioChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*ChatResult, error) {
	isGemini := req.IsGemini()
	if isGemini && req.Payload == nil {
		return detailResult(http.StatusBadRequest, "Gemini-format request requires a `payload` field"), nil
	}
	if limited := rt.protectFromAbuse(httpReq); limited != nil {
		return limited, nil
	}
	cacheKey := buildRequestCacheKey(req, isGemini)
	observability.RecordRequestParams(ctx, map[string]any{"cache_key_prefix": cacheKeyPrefix(cacheKey)})
	if invalid := rt.ensureModelAvailable(ctx, req.Model); invalid != nil {
		return invalid, nil
	}
	// Python 此处固定写 "non-stream"（即便请求是流式），保持一致。
	logging.Infof(ctx, fmt.Sprintf("请求缓存键: %s...", cacheKeyPrefix(cacheKey)),
		"request_type", "non-stream", "model", req.Model)

	includeReasoning := openai.IncludeReasoningForRequest(req.OpenAI)
	if cached, ok := rt.getCache(ctx, cacheKey, req.Stream, isGemini, includeReasoning); ok {
		return cached, nil
	}
	settings := config.Get()
	canCoalesce := !(settings.PublicMode || req.Stream || settings.NonstreamKeepaliveEnabled)
	poolKey := ""
	if canCoalesce {
		poolKey = cacheKey
	}
	if poolKey != "" {
		if rt.Active == nil {
			return nil, errors.New("route_runtime not initialized: init_router() 未被调用")
		}
		if reused, ok := rt.reuseOrWaitActive(ctx, poolKey, req); ok {
			return reused, nil
		}
	}
	task := rt.createProcessingTask(ctx, req, isGemini, cacheKey)
	rt.registerActive(poolKey, task)
	return rt.awaitTask(ctx, task, poolKey, cacheKey, req, isGemini)
}

// dispatchChat 按 ENABLE_VERTEX 选择后端（协议入口复用同一条 chat 链路）。
func (rt *Runtime) dispatchChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*ChatResult, error) {
	if config.Get().EnableVertex {
		return rt.HandleVertexChat(ctx, req, httpReq)
	}
	return rt.HandleAistudioChat(ctx, req, httpReq)
}

// ensureModelAvailable 对应 request_helpers.ensure_model_available。
func (rt *Runtime) ensureModelAvailable(ctx context.Context, model string) *ChatResult {
	for _, available := range rt.models() {
		if available == model {
			return nil
		}
	}
	logging.Errorf(ctx, "无效的模型", "model", model, "status_code", http.StatusBadRequest)
	return detailResult(http.StatusBadRequest, "无效的模型")
}

// finalizeChatResult 把 HTTPError 转成 {"detail": ...} 响应。
func finalizeChatResult(result *ChatResult, err error) (*ChatResult, error) {
	if err == nil {
		return result, nil
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return detailResult(httpErr.StatusCode, httpErr.Detail), nil
	}
	return nil, err
}
