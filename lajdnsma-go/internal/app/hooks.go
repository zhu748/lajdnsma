package app

import (
	"context"
	"net/http"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/orchestrator"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/protocol/responses"
	"lajdnsma-go/internal/vertex"
)

// appPool 是进程级密钥池引用，供 Vertex 直连等无请求上下文的钩子取密钥。
var appPool *keypool.Pool

// wireHooks 把各包之间的“钩子变量”接上，对应 Python 侧的模块级导入关系。
//
// Python 里 gemini 客户端直接 import convert_openai_messages 等函数；Go 为了
// 避免包循环依赖，改用钩子变量注入。所有入口（cmd/hajimi 与端到端测试）都经过
// 本包的 init，因此不会出现“忘记接线导致 500”的情况。
func wireHooks() {
	// 消息转换：OpenAI/Claude/Responses 协议 → Gemini contents。
	gemini.PrepareRequestMessages = messages.PrepareRequestMessagesCtx
	gemini.ConvertMessages = messages.ConvertOpenAIMessages
	gemini.ConvertMessagesFull = func(msgs []map[string]any, useSystemPrompt bool, model string, skipRandomString bool) ([]map[string]any, map[string]any, string, error) {
		return messages.ConvertOpenAIMessagesWithOptions(
			msgs,
			messages.SettingsConvertOptions(context.Background(), useSystemPrompt, model, skipRandomString),
		)
	}

	// 用量上报：响应里的 usageMetadata 计入请求日志与统计。
	openai.RecordResponseUsage = observability.RecordResponseUsage

	// 模型列表：Responses/Claude 协议复用 Gemini 可用模型缓存。
	responses.AvailableModels = gemini.GetAvailableModels

	// Vertex 后端（ENABLE_VERTEX=true 时生效）。
	orchestrator.VertexRequestBuilder = buildVertexRequest
	orchestrator.VertexHandler = handleVertexChat
}

func init() {
	wireHooks()
}

// buildVertexRequest 对应 vertex_request_adapter.build_vertex_openai_request：
// 把 OpenAI 请求包装为 format_type="vertex" 的 core.Request。
func buildVertexRequest(req *core.ChatCompletionRequest) *core.Request {
	if req == nil {
		return nil
	}
	out := core.NewOpenAIRequest(req)
	out.FormatType = "vertex"
	return out
}

// handleVertexChat 对应 vertex chat_api.chat_completions(http_request, vertex_request, api_key)。
func handleVertexChat(ctx context.Context, httpReq *http.Request, req *core.Request) (*orchestrator.ChatResult, error) {
	if req == nil {
		return nil, nil
	}
	apiKey := ""
	if appPool != nil {
		if key, ok := appPool.GetAvailableKey(); ok {
			apiKey = key
		}
	}
	result, err := vertexManager.ChatCompletions(ctx, httpReq, req, apiKey)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return &orchestrator.ChatResult{StatusCode: http.StatusOK, ContentType: "application/json"}, nil
	}
	return &orchestrator.ChatResult{
		StatusCode:  result.StatusCode,
		ContentType: result.ContentType,
		Body:        result.Body,
		Stream:      result.Stream,
	}, nil
}

var _ = vertex.ListModels
