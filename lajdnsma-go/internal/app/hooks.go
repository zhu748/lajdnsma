package app

import (
	"context"
	"net/http"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/orchestrator"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/protocol/responses"
	"lajdnsma-go/internal/requestparams"
)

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

	gemini.NewPrefillEchoFilter = func(echo string) gemini.PrefillEchoFilter {
		return prefillEchoFilter{messages.NewEchoStreamFilter(echo)}
	}
	gemini.ObserveUpstream = geminiAttemptObserver{}
	gemini.RecordUpstreamRequest = observability.RecordUpstreamRequest
	gemini.RecordUpstreamResponseBody = observability.RecordUpstreamResponseBody
	gemini.RecordHTTPResponseMeta = observability.RecordHTTPResponseMeta
	gemini.RecordHTTPResponseError = observability.RecordHTTPResponseError
	gemini.RecordRequestParams = observability.RecordRequestParams
	gemini.ExtractGeminiUpstreamParams = func(data map[string]any, model, apiVersion, thinkingSource string, prefillFixed bool) map[string]any {
		return requestparams.ExtractGeminiUpstreamParams(data, requestparams.UpstreamOptions{
			Model: model, APIVersion: apiVersion, ThinkingSource: thinkingSource, PrefillFixed: prefillFixed,
		})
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
// 主应用链路显式透传 pydantic 模型默认值（schemas.py:8-21：temperature=0.7、
// presence_penalty=0.0、frequency_penalty=0.0、n=1、tool_choice="auto"）并把
// 字符串 stop 归一成列表（vertex_request_adapter.py:18-19）——这些字段在
// Go 里是指针（nil=未提供），不补默认值会让 Vertex 落到自己的默认
// （temperature=1.0、n=None），改变采样行为。
func buildVertexRequest(req *core.ChatCompletionRequest) *core.Request {
	if req == nil {
		return nil
	}
	normalized := *req
	if normalized.Temperature == nil {
		v := 0.7
		normalized.Temperature = &v
	}
	if normalized.PresencePenalty == nil {
		v := 0.0
		normalized.PresencePenalty = &v
	}
	if normalized.FrequencyPenalty == nil {
		v := 0.0
		normalized.FrequencyPenalty = &v
	}
	if normalized.N == nil {
		v := 1
		normalized.N = &v
	}
	if normalized.ToolChoice == nil {
		normalized.ToolChoice = "auto"
	}
	if stop, isStr := normalized.Stop.(string); isStr {
		normalized.Stop = []string{stop}
	}
	out := core.NewOpenAIRequest(&normalized)
	out.FormatType = "vertex"
	return out
}

// handleVertexChat 对应 vertex chat_api.chat_completions(http_request, vertex_request, api_key)。
func handleVertexChat(ctx context.Context, httpReq *http.Request, req *core.Request) (*orchestrator.ChatResult, error) {
	if req == nil {
		return nil, nil
	}
	result, err := vertexManager.ChatCompletions(ctx, httpReq, req, "")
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

type geminiAttemptObserver struct{}

func (geminiAttemptObserver) Begin(ctx context.Context, backend, model, key string, streaming bool) (context.Context, any) {
	return observability.BeginUpstream(ctx, backend, model, key, streaming)
}

func (geminiAttemptObserver) Observe(ctx context.Context, attempt any, payload map[string]any) {
	attempt.(*observability.Attempt).Observe(ctx, payload)
}

func (geminiAttemptObserver) End(ctx context.Context, attempt any, err error) {
	attempt.(*observability.Attempt).Finish(ctx, err)
}

type prefillEchoFilter struct {
	*messages.EchoStreamFilter
}

func (f prefillEchoFilter) FinalizeGemini() []gemini.PrefillTail {
	tails := f.EchoStreamFilter.FinalizeGemini()
	output := make([]gemini.PrefillTail, len(tails))
	for i, tail := range tails {
		output[i] = gemini.PrefillTail(tail)
	}
	return output
}
