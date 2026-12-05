// 对应 app/vertex/routes/chat_api.py：Vertex 模式 /v1/chat/completions 端点（编排层）——
// 三路分派（OpenAI Direct / auto / 普通 Gemini）与 Express / SA 凭证的客户端解析。

package vertex

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/observability"
)

// encryptionInstructionsPlaceholder 对应 ENCRYPTION_INSTRUCTIONS_PLACEHOLDER。
var encryptionInstructionsPlaceholder = []any{"// Protocol Instructions Placeholder //"}

// releaseReadCloser 对应 client_pool.stream_with_release：流关闭时释放池中的客户端。
type releaseReadCloser struct {
	io.ReadCloser
	once    sync.Once
	release func()
}

// Close 关闭上游流并释放一次池引用。
func (r *releaseReadCloser) Close() error {
	err := r.ReadCloser.Close()
	r.once.Do(r.release)
	return err
}

// withRelease 给流附加释放回调（只执行一次）。
func withRelease(stream io.ReadCloser, release func()) io.ReadCloser {
	return &releaseReadCloser{ReadCloser: stream, release: release}
}

// nIsOne 对应 `request.n not in (None, 1)` 的取反。
func nIsOne(n *int) bool { return n == nil || *n == 1 }

// credentialManagerForRequest 对应 get_credential_manager：优先复用已注入的凭证管理器，
// 缺失时记录 warning 并兜底新建（Python 侧从 fastapi_request.app.state 取）。
func (m *Manager) credentialManagerForRequest(ctx context.Context) *CredentialManager {
	if existing := m.CredentialManager(); existing != nil {
		infoLog(ctx, "使用应用状态中的凭证管理器")
		return existing
	}
	warnLog(ctx, "应用状态中没有凭证管理器，正在新建")
	// 潜伏错误修复：凭证目录是 CredentialsDir（= StorageDir/credentials），不是 StorageDir。
	created := newCredentialManager(ctx, m.Config().CredentialsDir, "")
	m.setCredentialManager(created)
	return created
}

// nativeErrorResult 把错误映射成响应：NativeRequestError → 400，其他 → 500。
func (m *Manager) nativeErrorResult(ctx context.Context, err error) *Result {
	if native, ok := asNativeRequestError(err); ok {
		return jsonResult(400, createOpenAIErrorResponse(400, native.Message, "invalid_request_error"))
	}
	errorMessage := fmt.Sprintf("聊天接口发生未预期错误：%v", err)
	errorLog(ctx, fmt.Sprintf("请求处理失败：%s", errorMessage))
	return jsonResult(500, createOpenAIErrorResponse(500, "Upstream service error.", "server_error"))
}

// resolveExpressClient 对应 _resolve_express_client。
func (m *Manager) resolveExpressClient(ctx context.Context, requestModel, baseModelName string) (*vertexClient, *Result) {
	m.credentialManagerForRequest(ctx)
	expressKeys := m.Config().ExpressAPIKeys
	if len(expressKeys) == 0 {
		errorMessage := fmt.Sprintf("模型 %s 需要 Express 密钥，但当前未配置", requestModel)
		errorLog(ctx, fmt.Sprintf("请求处理失败：%s", errorMessage))
		return nil, jsonResult(401, createOpenAIErrorResponse(401, errorMessage, "authentication_error"))
	}

	infoLog(ctx, fmt.Sprintf("尝试 Vertex Express 模式：请求模型=%s，基础模型=%s", requestModel, baseModelName))
	order := make([]int, len(expressKeys))
	for index := range order {
		order[index] = index
	}
	for i := len(order) - 1; i > 0; i-- {
		j := randomInt(0, i)
		order[i], order[j] = order[j], order[i]
	}

	var client *vertexClient
	for _, originalIndex := range order {
		key := expressKeys[originalIndex]
		candidate, err := m.buildExpressClient(ctx, key)
		if err != nil {
			warnLog(ctx, fmt.Sprintf(
				"Vertex Express 客户端初始化失败，密钥序号=%d，模型=%s，错误=%v；尝试下一个密钥",
				originalIndex, requestModel, err,
			))
			continue
		}
		client = candidate
		infoLog(ctx, fmt.Sprintf(
			"模型 %s 使用 Vertex Express 模式，基础模型=%s，密钥序号=%d",
			requestModel, baseModelName, originalIndex,
		))
		break
	}
	if client == nil {
		errorMessage := fmt.Sprintf("模型 %s 的全部 Express 密钥均初始化失败", requestModel)
		errorLog(ctx, fmt.Sprintf("请求处理失败：%s", errorMessage))
		return nil, jsonResult(500, createOpenAIErrorResponse(500, "Upstream service error.", "server_error"))
	}
	return client, nil
}

// buildExpressClient 构造 Express 客户端（空密钥视为初始化失败）。
func (m *Manager) buildExpressClient(ctx context.Context, apiKey string) (*vertexClient, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("empty express api key")
	}
	cfg := m.Config()
	client := newExpressClient(cfg, apiKey)
	client.httpClient = m.clients.get(client.key, newUpstreamHTTPClient, nil)
	return client, nil
}

// resolveSAClient 对应 _resolve_sa_client。
func (m *Manager) resolveSAClient(ctx context.Context, requestModel string) (*vertexClient, *Result) {
	m.credentialManagerForRequest(ctx)
	infoLog(ctx, fmt.Sprintf("模型 %s 使用服务账号凭证，正在尝试认证", requestModel))
	manager := m.CredentialManager()
	credential, projectID := manager.GetRandomCredentials(ctx)
	if credential != nil && projectID != "" {
		client := m.getClientFromPool(projectID, credential, vertexDefaultLocation)
		if client == nil {
			errorMessage := fmt.Sprintf("Gemini 模型 %s 的服务账号客户端初始化失败", requestModel)
			errorLog(ctx, fmt.Sprintf("请求处理失败：%s", errorMessage))
			return nil, jsonResult(500, createOpenAIErrorResponse(500, "Upstream service error.", "server_error"))
		}
		infoLog(ctx, fmt.Sprintf("Gemini 模型 %s 使用服务账号凭证，项目=%s", requestModel, projectID))
		return client, nil
	}
	errorMessage := fmt.Sprintf("Gemini 模型 %s 需要服务账号凭证，但当前没有已加载的可用凭证", requestModel)
	errorLog(ctx, fmt.Sprintf("请求处理失败：%s", errorMessage))
	return nil, jsonResult(401, createOpenAIErrorResponse(401, errorMessage, "authentication_error"))
}

// handleAutoModel 对应 _handle_auto_model：base → encrypt → old_format 三连尝试。
func (m *Manager) handleAutoModel(ctx context.Context, client *vertexClient, baseModelName string, generationConfig map[string]any, request *core.ChatCompletionRequest) (*Result, error) {
	infoLog(ctx, fmt.Sprintf("正在处理自动路由模型：%s", request.Model))

	type autoAttempt struct {
		name     string
		model    string
		prompt   promptFunc
		modifier func(map[string]any) map[string]any
	}
	attempts := []autoAttempt{
		{name: "base", model: baseModelName, prompt: promptGemini, modifier: func(c map[string]any) map[string]any { return c }},
		{name: "encrypt", model: baseModelName, prompt: promptEncrypted, modifier: func(c map[string]any) map[string]any {
			c["system_instruction"] = encryptionInstructionsPlaceholder
			return c
		}},
		{name: "old_format", model: baseModelName, prompt: promptEncryptedFull, modifier: func(c map[string]any) map[string]any { return c }},
	}

	var lastErr error
	for attemptIndex, attempt := range attempts {
		infoLog(ctx, fmt.Sprintf("自动路由尝试：%s，模型=%s", attempt.name, attempt.model))
		currentGenConfig := attempt.modifier(copyConfig(generationConfig))
		result, err := m.executeGeminiCall(ctx, client, attempt.model, attempt.prompt, currentGenConfig, request, true)
		if err == nil {
			return result, nil
		}
		lastErr = err
		infoLog(ctx, fmt.Sprintf("自动路由尝试 %s 失败，模型=%s，错误=%v", attempt.name, attempt.model, err))
		if attemptIndex+1 < len(attempts) {
			delay := randomUniform(0.5, 2.0)
			observability.Infof(ctx, "自动路由回退",
				"event", "model_fallback",
				"previous_model", attempt.model,
				"next_model", attempts[attemptIndex+1].model,
				"reason", "当前路由失败，尝试下一种请求格式："+attempts[attemptIndex+1].name,
			)
			observability.Infof(ctx, fmt.Sprintf("重试退避 %.3f 秒", delay), "event", "retry_wait", "retry_delay", delay)
			if err := replaySleep(ctx, secondsDuration(delay)); err != nil {
				return nil, err
			}
		}
	}

	infoLog(ctx, "自动路由的所有尝试均失败")
	errorMessage := "Upstream service error. All auto-mode attempts failed."
	if lastErr != nil {
		warnLog(ctx, fmt.Sprintf("自动路由最后一次尝试失败：%s: %v", typeName(lastErr), lastErr))
	}
	if !request.Stream && lastErr != nil {
		return jsonResult(500, createOpenAIErrorResponse(500, errorMessage, "server_error")), nil
	}
	if request.Stream {
		errorContent := createOpenAIErrorResponse(500, errorMessage, "server_error")
		return m.streamResult(ctx, func(streamCtx context.Context, writer io.Writer) error {
			debugLog(streamCtx, "自动路由全部失败，正在返回最终错误响应")
			for _, frame := range sseErrorFrames(errorContent) {
				if _, err := io.WriteString(writer, frame); err != nil {
					return err
				}
			}
			return nil
		}, nil), nil
	}
	return jsonResult(500, createOpenAIErrorResponse(500, "All auto-mode attempts failed without specific error.", "server_error")), nil
}

// applyThinkingAndToolsOverrides 对应 _apply_thinking_and_tools_overrides。
func (m *Manager) applyThinkingAndToolsOverrides(ctx context.Context, flags ModelRequestFlags, baseModelName string, generationConfig map[string]any) promptFunc {
	currentPrompt := promptGemini
	switch {
	case flags.IsGroundedSearch:
		tools := core.GetSlice(generationConfig, "tools")
		tools = append(tools, map[string]any{"google_search": map[string]any{}})
		generationConfig["tools"] = tools
	case flags.IsEncryptedModel:
		generationConfig["system_instruction"] = encryptionInstructionsPlaceholder
		currentPrompt = promptEncrypted
	case flags.IsEncryptedFullModel:
		generationConfig["system_instruction"] = encryptionInstructionsPlaceholder
		currentPrompt = promptEncryptedFull
	case flags.IsNothinkingModel:
		if baseModelName == "gemini-2.5-pro-preview-06-05" {
			generationConfig["thinking_config"] = map[string]any{"thinking_budget": 128}
		} else {
			generationConfig["thinking_config"] = map[string]any{"thinking_budget": 0}
		}
	case flags.IsMaxThinkingModel:
		if baseModelName == "gemini-2.5-pro-preview-06-05" {
			generationConfig["thinking_config"] = map[string]any{"thinking_budget": 32768}
		} else {
			generationConfig["thinking_config"] = map[string]any{"thinking_budget": 24576}
		}
	}
	if !(flags.IsNothinkingModel || flags.IsMaxThinkingModel) {
		gemini.ApplyThinkingOverrideGenai(ctx, baseModelName, generationConfig)
	}
	return currentPrompt
}

// messageHasToolHistory 对应 `getattr(message,"tool_calls",None) or message.role == "tool"`。
func messageHasToolHistory(message map[string]any) bool {
	return len(core.GetSlice(message, "tool_calls")) > 0 || core.GetString(message, "role") == "tool"
}

// ChatCompletions 对应 routes.chat_api.chat_completions：
// Vertex 模式的 OpenAI 兼容入口（三路分派）。
func (m *Manager) ChatCompletions(ctx context.Context, httpReq *http.Request, req *core.Request, apiKey string) (*Result, error) {
	_ = httpReq // Python 用 fastapi_request 取 app.state 上的凭证管理器；Go 版挂在 Manager 上。
	_ = apiKey  // 鉴权在调用方（main.go / web 层）已完成。
	if req == nil || req.OpenAI == nil {
		return jsonResult(400, createOpenAIErrorResponse(400, "Unsupported request format", "invalid_request_error")), nil
	}
	openaiReq := req.OpenAI

	var retained *vertexClient
	transferred := false
	defer func() {
		if retained != nil && !transferred {
			m.clients.release(retained.httpClient)
		}
	}()

	normalized, err := messages.NormalizeChatMessagesCopy(openaiReq.Messages)
	if err != nil {
		return m.nativeErrorResult(ctx, &NativeRequestError{Message: err.Error()}), nil
	}
	updated := *openaiReq
	updated.Messages = normalized
	openaiReq = &updated

	// 对应 get_credential_manager(request)：应用状态中的凭证管理器（Go 版挂在 Manager 上）。
	m.credentialManagerForRequest(ctx)

	flags := parseModelRequest(openaiReq.Model)
	if flags.IsOpenAIDirectModel {
		if openaiReq.Stream && m.Config().FakeStreaming && !nIsOne(openaiReq.N) {
			return m.nativeErrorResult(ctx, nativeError("Vertex fake streaming currently supports n=1 only")), nil
		}
		return m.handleOpenAIDirectRequest(ctx, openaiReq, flags.BaseModelName)
	}

	if !nIsOne(openaiReq.N) {
		return m.nativeErrorResult(ctx, nativeError("Native Vertex currently supports n=1 only")), nil
	}
	hasTools := len(openaiReq.Tools) > 0
	if !hasTools {
		for _, message := range openaiReq.Messages {
			if messageHasToolHistory(message) {
				hasTools = true
				break
			}
		}
	}
	if hasTools && (flags.IsEncryptedModel || flags.IsEncryptedFullModel || flags.IsAutoModel) {
		return m.nativeErrorResult(ctx, nativeError("Tool calling requires a plain native Vertex model or the -openai route")), nil
	}

	if variantErr := validateSpecialVariants(openaiReq.Model, flags); variantErr != nil {
		return jsonResult(400, createOpenAIErrorResponse(400, variantErr.Error(), "invalid_request_error")), nil
	}

	generationConfig, err := createGenerationConfig(openaiReq)
	if err != nil {
		return m.nativeErrorResult(ctx, err), nil
	}

	var client *vertexClient
	var errorResult *Result
	if flags.IsExpressModelRequest {
		client, errorResult = m.resolveExpressClient(ctx, openaiReq.Model, flags.BaseModelName)
	} else {
		client, errorResult = m.resolveSAClient(ctx, openaiReq.Model)
	}
	if client == nil {
		return errorResult, nil
	}

	m.clients.retain(client.httpClient)
	retained = client

	if flags.IsAutoModel {
		result, err := m.handleAutoModel(ctx, client, flags.BaseModelName, generationConfig, openaiReq)
		if err != nil {
			return m.nativeErrorResult(ctx, err), nil
		}
		if result != nil && result.Stream != nil {
			result.Stream = withRelease(result.Stream, func() { m.clients.release(client.httpClient) })
			transferred = true
		}
		return result, nil
	}

	currentPrompt := m.applyThinkingAndToolsOverrides(ctx, flags, flags.BaseModelName, generationConfig)
	result, err := m.executeGeminiCall(ctx, client, flags.BaseModelName, currentPrompt, generationConfig, openaiReq, false)
	if err != nil {
		return m.nativeErrorResult(ctx, err), nil
	}
	if result != nil && result.Stream != nil {
		result.Stream = withRelease(result.Stream, func() { m.clients.release(client.httpClient) })
		transferred = true
	}
	return result, nil
}
