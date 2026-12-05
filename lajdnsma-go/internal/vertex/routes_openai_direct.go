// 对应 app/vertex/routes/openai_direct.py：Vertex OpenAI Direct 路径的完整链路——
// 客户端池缓存、Google REST 头、真/伪流式与非流式三种调用形态、
// extra_content.google.thought → reasoning_content 提取。

package vertex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/requestparams"
	"lajdnsma-go/internal/stealth"
)

// openaiDirectLocation 对应 OPENAI_DIRECT_LOCATION。
const openaiDirectLocation = "global"

// openaiDirectErrorBody 对应 "Upstream service error during streaming." 场景的错误体。
func openaiStreamErrorResponse() map[string]any {
	return createOpenAIErrorResponse(500, "Upstream service error during streaming.", "server_error")
}

// writeSSEFrames 把若干帧写入流。
func writeSSEFrames(writer io.Writer, frames []string) {
	for _, frame := range frames {
		if _, err := io.WriteString(writer, frame); err != nil {
			return
		}
	}
}

// stripOpenAIExtraContent 对应 _strip_openai_extra_content：
// 原位处理流式 chunk delta 中的 extra_content.google.thought 标记。
func stripOpenAIExtraContent(delta map[string]any) {
	extraContent := core.AsMap(delta["extra_content"])
	if extraContent == nil {
		return
	}
	googleContent := core.AsMap(extraContent["google"])
	if googleContent == nil {
		return
	}
	if thought, ok := googleContent["thought"].(bool); ok && thought {
		if reasoningText, exists := delta["content"]; exists && reasoningText != nil {
			delta["reasoning_content"] = reasoningText
		}
		delete(delta, "content")
	}
	delete(delta, "extra_content")
}

// extractReasoningFromMessage 对应 _extract_reasoning_from_message：
// 原位处理非流式响应 message 中的 extra_content（thought → reasoning）。
func extractReasoningFromMessage(messageDict map[string]any) {
	extraContent := core.AsMap(messageDict["extra_content"])
	if extraContent == nil {
		extraContent = map[string]any{}
	}
	googleContent := core.AsMap(extraContent["google"])
	if googleContent == nil {
		googleContent = map[string]any{}
	}
	if len(googleContent) > 0 {
		if thought, ok := googleContent["thought"].(bool); ok && thought {
			content := messageDict["content"]
			if content == nil {
				content = ""
			}
			messageDict["reasoning_content"] = content
			messageDict["content"] = ""
		}
	}
	delete(messageDict, "extra_content")
}

// serializeOpenAIToolCalls 对应 _serialize_openai_tool_calls。
func serializeOpenAIToolCalls(toolCalls []any) []map[string]any {
	if len(toolCalls) == 0 {
		return nil
	}
	calls := make([]map[string]any, 0, len(toolCalls))
	for _, raw := range toolCalls {
		call := core.AsMap(raw)
		if call == nil {
			continue
		}
		calls = append(calls, call)
	}
	for index, call := range calls {
		call["index"] = index
	}
	return calls
}

// buildOpenAIDirectHeaders 对应 _build_openai_direct_headers。
func buildOpenAIDirectHeaders(gcpToken string, isStream bool) map[string]string {
	headers := stealth.OpenAICompatHeaders(isStream)
	if gcpToken != "" {
		headers["Authorization"] = "Bearer " + gcpToken
	}
	return headers
}

// openaiDirectEndpointURL 构造 Vertex OpenAI 兼容端点。
func openaiDirectEndpointURL(projectID string) string {
	return fmt.Sprintf(
		"https://aiplatform.googleapis.com/v1beta1/projects/%s/locations/%s/endpoints/openapi",
		projectID, openaiDirectLocation,
	)
}

// buildOpenAIDirectParams 对应 openai_params 的构造（剔除 None 值）。
func buildOpenAIDirectParams(request *core.ChatCompletionRequest, underlyingModelID string) map[string]any {
	params := map[string]any{
		"model":    underlyingModelID,
		"messages": request.Messages,
		"stream":   request.Stream,
	}
	if request.Temperature != nil {
		params["temperature"] = *request.Temperature
	}
	if request.MaxTokens != nil {
		params["max_tokens"] = *request.MaxTokens
	}
	if request.TopP != nil {
		params["top_p"] = *request.TopP
	}
	if request.Stop != nil {
		params["stop"] = request.Stop
	}
	if request.Seed != nil {
		params["seed"] = *request.Seed
	}
	if request.N != nil {
		params["n"] = *request.N
	}
	if len(request.Tools) > 0 {
		params["tools"] = request.Tools
	}
	if request.ToolChoice != nil {
		params["tool_choice"] = request.ToolChoice
	}
	if request.ParallelToolCalls != nil {
		params["parallel_tool_calls"] = *request.ParallelToolCalls
	}
	if request.ResponseFormat != nil {
		params["response_format"] = request.ResponseFormat
	}
	if request.ReasoningEffort != "" {
		params["reasoning_effort"] = request.ReasoningEffort
	}
	return params
}

// BuildOpenAIRequest 对应 openai_direct 的请求体构造（build_vertex_openai_request）：
// 把 OpenAI 兼容请求转成 Vertex openai 端点接受的 JSON，模型名加 "google/" 前缀。
func BuildOpenAIRequest(req *core.ChatCompletionRequest) map[string]any {
	baseModelName := parseModelRequest(req.Model).BaseModelName
	// 直接以 -openai 结尾但缺少 [PAY] / -exp- 标记时，parse_model_request 不会剥离后缀，
	// 这里仍按 OpenAI 直连语义去掉，保证上游模型 id 是纯基础名。
	if strings.HasSuffix(baseModelName, openAIDirectSuffix) {
		baseModelName = baseModelName[:len(baseModelName)-len(openAIDirectSuffix)]
	}
	return buildOpenAIDirectParams(req, "google/"+baseModelName)
}

// mergeOpenAIBody 把 extra_body 顶层键并入请求体（对应 SDK 的 extra_body 合并）。
func mergeOpenAIBody(params map[string]any, extraBody map[string]any) map[string]any {
	body := make(map[string]any, len(params)+len(extraBody))
	for key, value := range params {
		body[key] = value
	}
	for key, value := range extraBody {
		body[key] = value
	}
	return body
}

// sortedHeaderKey 对应 `tuple(sorted(stealth_headers.items()))`。
func sortedHeaderKey(headers map[string]string) string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var builder strings.Builder
	for _, name := range names {
		builder.WriteString(name)
		builder.WriteString("=")
		builder.WriteString(headers[name])
		builder.WriteString(";")
	}
	return builder.String()
}

// getCachedOpenAIClient 对应 _get_cached_openai_client：按 endpoint/token/headers 复用。
func (m *Manager) getCachedOpenAIClient(baseURL, gcpToken string, stealthHeaders map[string]string) *http.Client {
	key := poolKey{
		Kind:     "openai",
		Endpoint: baseURL,
		Token:    gcpToken,
		Extra:    sortedHeaderKey(stealthHeaders),
	}
	return m.clients.get(key, newUpstreamHTTPClient, nil)
}

// openaiChatCompletionsURL 对应 SDK 的 base_url + "/chat/completions"。
func openaiChatCompletionsURL(baseURL string) string {
	return strings.TrimRight(baseURL, "/") + "/chat/completions"
}

// callOpenAIChatCompletion 执行一次非流式 OpenAI 兼容调用。
func (m *Manager) callOpenAIChatCompletion(ctx context.Context, httpClient *http.Client, url string, headers map[string]string, body map[string]any) (_ map[string]any, err error) {
	ctx, attempt := observability.BeginUpstream(ctx, "Vertex AI", core.GetString(body, "model"), "", false)
	defer func() { attempt.Finish(ctx, err) }()
	observability.RecordUpstreamRequest(ctx, "POST", url, headers, body)

	request, err := httpx.NewJSONRequest(ctx, "POST", url, body, headers)
	if err != nil {
		return nil, err
	}
	response, err := httpx.DoWithClient(ctx, httpClient, request, 0)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	observability.RecordHTTPResponseMeta(ctx, response)
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxUpstreamBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxUpstreamBodyBytes {
		return nil, errors.New("upstream response exceeds size limit")
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		observability.RecordHTTPResponseError(ctx, response, raw)
		return nil, &upstreamHTTPError{StatusCode: response.StatusCode, Body: string(raw)}
	}
	parsed := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &parsed); err != nil {
			return nil, err
		}
	}
	observability.RecordUpstreamResponseBody(ctx, parsed, false)
	attempt.Observe(ctx, parsed)
	return parsed, nil
}

// openAIFullText 对应 _extract_openai_full_text。
func openAIFullText(response map[string]any) string {
	choices := core.GetSlice(response, "choices")
	if len(choices) == 0 {
		return ""
	}
	message := core.GetMap(core.AsMap(choices[0]), "message")
	if message == nil {
		return ""
	}
	if message["content"] == nil {
		return ""
	}
	return core.GetString(message, "content")
}

// isOpenAIResponseValid 对应 _is_openai_response_valid。
func isOpenAIResponseValid(response map[string]any) bool {
	choices := core.GetSlice(response, "choices")
	if len(choices) == 0 {
		return false
	}
	return core.GetMap(core.AsMap(choices[0]), "message") != nil
}

// openaiTrueStreamGenerator 对应 openai_true_stream_generator：
// OpenAI Direct 真流式——透传上游 SSE chunk 并剥离 extra_content。
// safeExtractReasoning 对应 Python 的 try/except：思考内容解析失败时返回错误，
// 由调用方记录 warning 并继续返回上游响应。
func safeExtractReasoning(messageDict map[string]any) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("%v", recovered)
		}
	}()
	extractReasoningFromMessage(messageDict)
	return nil
}

// handleTrueStreamChunk 处理单个真流式 chunk：剥离 extra_content、记录 finish_reason，
// 再原样写出 SSE 帧。
func handleTrueStreamChunk(writer io.Writer, payload map[string]any, finished map[int]struct{}) error {
	for _, rawChoice := range core.GetSlice(payload, "choices") {
		choice := core.AsMap(rawChoice)
		if choice == nil {
			continue
		}
		if truthy(choice["finish_reason"]) {
			index, _ := core.AsFloat(choice["index"])
			finished[int(index)] = struct{}{}
		}
		if delta := core.AsMap(choice["delta"]); delta != nil {
			stripOpenAIExtraContent(delta)
		}
	}
	_, err := io.WriteString(writer, core.SSEData(payload))
	return err
}

func (m *Manager) openaiTrueStreamGenerator(ctx context.Context, writer io.Writer, httpClient *http.Client, url string, headers map[string]string, params, extraBody map[string]any, modelName string) error {
	paramsForTrueStream := make(map[string]any, len(params)+2)
	for key, value := range params {
		paramsForTrueStream[key] = value
	}
	paramsForTrueStream["stream"] = true
	streamOptions := map[string]any{}
	if existing := core.AsMap(params["stream_options"]); existing != nil {
		for key, value := range existing {
			streamOptions[key] = value
		}
	}
	streamOptions["include_usage"] = true
	paramsForTrueStream["stream_options"] = streamOptions

	requestHeaders := make(map[string]string, len(headers)+1)
	for key, value := range headers {
		requestHeaders[key] = value
	}
	requestHeaders["Accept"] = "text/event-stream"

	body := mergeOpenAIBody(paramsForTrueStream, extraBody)
	ctx, attempt := observability.BeginUpstream(ctx, "Vertex AI", modelName, "", true)
	defer func() { attempt.Finish(ctx, ctx.Err()) }()
	observability.RecordUpstreamRequest(ctx, "POST", url, requestHeaders, body)

	request, err := httpx.NewJSONRequest(ctx, "POST", url, body, requestHeaders)
	if err != nil {
		attempt.Finish(ctx, err)
		errorLog(ctx, fmt.Sprintf("模型 %s 的 OpenAI 流式调用失败：%s", modelName, truncateText(err.Error(), 1024)))
		writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
		return nil
	}
	response, err := httpx.DoWithClient(ctx, httpClient, request, 0)
	if err != nil {
		attempt.Finish(ctx, err)
		errorLog(ctx, fmt.Sprintf("模型 %s 的 OpenAI 流式调用失败：%s", modelName, truncateText(err.Error(), 1024)))
		writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
		return nil
	}
	defer response.Body.Close()
	observability.RecordHTTPResponseMeta(ctx, response)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(response.Body, maxUpstreamBodyBytes))
		observability.RecordHTTPResponseError(ctx, response, raw)
		attempt.Finish(ctx, &upstreamHTTPError{StatusCode: response.StatusCode, Body: truncateText(string(raw), 1024)})
		errorLog(ctx, fmt.Sprintf("模型 %s 的 OpenAI 流式调用失败：%s", modelName, truncateText(string(raw), 1024)))
		writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
		return nil
	}

	reader := httpx.NewSSEReader(response.Body)
	finished := map[int]struct{}{}
	for {
		payload, readErr := reader.Next()
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			attempt.Finish(ctx, readErr)
			errorLog(ctx, fmt.Sprintf("模型 %s 的 OpenAI 流式调用失败：%s", modelName, truncateText(readErr.Error(), 1024)))
			writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
			return nil
		}
		if payload == nil {
			continue
		}
		observability.RecordUpstreamResponseBody(ctx, payload, true)
		attempt.Observe(ctx, payload)
		// 对应 Python 的逐 chunk try/except：处理失败只终止本流并回错误帧。
		if chunkErr := handleTrueStreamChunk(writer, payload, finished); chunkErr != nil {
			attempt.Finish(ctx, chunkErr)
			errorLog(ctx, fmt.Sprintf("处理模型 %s 的流式响应失败：%s", modelName, truncateText(chunkErr.Error(), 1024)))
			writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
			return nil
		}
	}

	expected := 1
	if value, ok := params["n"]; ok && value != nil {
		if number, isNumber := core.AsFloat(value); isNumber {
			expected = int(number)
		}
	}
	if len(finished) < expected {
		err := errors.New("Upstream stream ended without all finish reasons")
		attempt.Finish(ctx, err)
		errorLog(ctx, fmt.Sprintf("模型 %s 的 OpenAI 流式调用失败：%s", modelName, err))
		writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
		return nil
	}
	_, err = io.WriteString(writer, core.SSEDone())
	return err
}

// openaiFakeStreamGenerator 对应 openai_fake_stream_generator：
// 后台非流式调用 + keepalive 心跳 + 分块回放。
func (m *Manager) openaiFakeStreamGenerator(ctx context.Context, writer io.Writer, httpClient *http.Client, url string, headers map[string]string, params, extraBody map[string]any, request *core.ChatCompletionRequest, isAutoAttempt bool) error {
	apiModelName := "unknown-openai-model"
	if value, ok := params["model"].(string); ok {
		apiModelName = value
	}
	infoLog(ctx, fmt.Sprintf("准备 OpenAI 伪流式请求：请求模型=%s，上游模型=%s", request.Model, apiModelName))
	responseID := stealth.GenOpenAIChunkID()
	createdTS := time.Now().Unix()

	type openaiCallResult struct {
		response  map[string]any
		reasoning string
		content   string
	}

	callResult, err := runTaskWithKeepalive(ctx, writer, keepaliveOptions{
		ResponseID:      responseID,
		CreatedTS:       createdTS,
		Model:           request.Model,
		IntervalSeconds: m.Config().FakeStreamingInterval,
	}, func() (openaiCallResult, error) {
		callCtx := ctx
		paramsForNonStream := make(map[string]any, len(params)+1)
		for key, value := range params {
			paramsForNonStream[key] = value
		}
		paramsForNonStream["stream"] = false
		rawResponse, callErr := m.callOpenAIChatCompletion(callCtx, httpClient, url, headers, mergeOpenAIBody(paramsForNonStream, extraBody))
		if callErr != nil {
			return openaiCallResult{}, callErr
		}
		fullContent := ""
		reasoningText := ""
		choices := core.GetSlice(rawResponse, "choices")
		if len(choices) > 0 {
			message := core.GetMap(core.AsMap(choices[0]), "message")
			if message != nil {
				extra := core.AsMap(message["extra_content"])
				googleContent := map[string]any{}
				if extra != nil {
					if google := core.AsMap(extra["google"]); google != nil {
						googleContent = google
					}
				}
				if thought, ok := googleContent["thought"].(bool); ok && thought {
					reasoningText = core.GetString(message, "content")
				} else {
					fullContent = core.GetString(message, "content")
				}
			}
		}
		return openaiCallResult{response: rawResponse, reasoning: reasoningText, content: fullContent}, nil
	})
	if err != nil {
		errorLog(ctx, fmt.Sprintf("OpenAI 伪流式响应处理失败：%s: %v", typeName(err), err))
		if !isAutoAttempt {
			writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
		}
		return nil
	}

	if !isOpenAIResponseValid(callResult.response) {
		errorLog(ctx, fmt.Sprintf("模型 %s 的上游响应结构无效", request.Model))
		writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
		return nil
	}

	choices := core.GetSlice(callResult.response, "choices")
	finishReason := "stop"
	var toolCalls []map[string]any
	if len(choices) > 0 {
		choice := core.AsMap(choices[0])
		if reason := core.GetString(choice, "finish_reason"); reason != "" {
			finishReason = reason
		}
		if message := core.GetMap(choice, "message"); message != nil {
			toolCalls = serializeOpenAIToolCalls(core.GetSlice(message, "tool_calls"))
		}
	}

	fullText := callResult.content
	if callResult.reasoning == "" && callResult.content == "" {
		fullText = openAIFullText(callResult.response)
	}
	usage := core.AsMap(callResult.response["usage"])

	err = replayAsSSE(ctx, writer, replayOptions{
		ResponseID:          responseID,
		CreatedTS:           createdTS,
		Model:               request.Model,
		ReasoningText:       callResult.reasoning,
		ContentText:         fullText,
		ToolCalls:           toolCalls,
		FinishReason:        finishReason,
		Usage:               usage,
		EmitRoleChunk:       fullText != "",
		ToolCallsBeforeText: true,
	})
	if err != nil {
		errorLog(ctx, fmt.Sprintf("OpenAI 伪流式引擎出错，模型=%s，错误=%s: %v", request.Model, typeName(err), err))
		if !isAutoAttempt {
			writeSSEFrames(writer, sseErrorFrames(openaiStreamErrorResponse()))
		}
	}
	return nil
}

// handleOpenAIDirectRequest 对应 handle_openai_direct_request：OpenAI Direct 路径的编排主入口。
func (m *Manager) handleOpenAIDirectRequest(ctx context.Context, request *core.ChatCompletionRequest, baseModelName string) (*Result, error) {
	infoLog(ctx, fmt.Sprintf("模型 %s 使用 OpenAI 直连路径", request.Model))
	rotatedCredentials, rotatedProjectID := m.CredentialManager().GetRandomCredentials(ctx)
	if rotatedCredentials == nil || rotatedProjectID == "" {
		errorMessage := "OpenAI 直连模式需要 GCP 凭证，但当前没有已加载的可用凭证"
		errorLog(ctx, fmt.Sprintf("请求处理失败：%s", errorMessage))
		return jsonResult(500, createOpenAIErrorResponse(500, errorMessage, "server_error")), nil
	}

	infoLog(ctx, fmt.Sprintf("OpenAI 直连使用项目 %s 的凭证", rotatedProjectID))
	gcpToken, err := m.refreshAuth(ctx, rotatedCredentials)
	if err != nil {
		gcpToken = ""
	}
	if gcpToken == "" {
		errorMessage := fmt.Sprintf("无法为 OpenAI 客户端获取有效 GCP 令牌，项目=%s", rotatedProjectID)
		errorLog(ctx, fmt.Sprintf("请求处理失败：%s", errorMessage))
		return jsonResult(500, createOpenAIErrorResponse(500, errorMessage, "server_error")), nil
	}

	endpointURL := openaiDirectEndpointURL(rotatedProjectID)
	underlyingModelID := "google/" + baseModelName

	stealthHeaders := buildOpenAIDirectHeaders(gcpToken, false)
	if rotatedCredentials.QuotaProjectID != "" {
		stealthHeaders["x-goog-user-project"] = rotatedCredentials.QuotaProjectID
	}
	httpClient := m.getCachedOpenAIClient(endpointURL, gcpToken, stealthHeaders)
	url := openaiChatCompletionsURL(endpointURL)

	safetySettings, _ := config.SafetySettings()
	var extraBody map[string]any
	if len(safetySettings) > 0 {
		extraBody = map[string]any{"google": map[string]any{"safety_settings": safetySettings}}
	}

	openaiParams := buildOpenAIDirectParams(request, underlyingModelID)
	observability.RecordRequestParams(ctx, requestparams.ExtractOpenAIDirectUpstreamParams(openaiParams))

	m.clients.retain(httpClient)
	release := func() { m.clients.release(httpClient) }

	if request.Stream {
		fakeStreamingEnabled := m.Config().FakeStreaming
		infoLog(ctx, fmt.Sprintf("OpenAI 模型 %s 的伪流式开关：%s", request.Model, pyBool(fakeStreamingEnabled)))
		if fakeStreamingEnabled {
			infoLog(ctx, fmt.Sprintf("模型 %s 已启用 OpenAI 伪流式响应", request.Model))
			return m.streamResult(ctx, func(streamCtx context.Context, writer io.Writer) error {
				return m.openaiFakeStreamGenerator(streamCtx, writer, httpClient, url, stealthHeaders, openaiParams, extraBody, request, false)
			}, release), nil
		}
		infoLog(ctx, fmt.Sprintf("模型 %s 已启用 OpenAI 真流式响应", request.Model))
		return m.streamResult(ctx, func(streamCtx context.Context, writer io.Writer) error {
			return m.openaiTrueStreamGenerator(streamCtx, writer, httpClient, url, stealthHeaders, openaiParams, extraBody, request.Model)
		}, release), nil
	}

	paramsForNonStream := make(map[string]any, len(openaiParams)+1)
	for key, value := range openaiParams {
		paramsForNonStream[key] = value
	}
	paramsForNonStream["stream"] = false
	responseDict, callErr := m.callOpenAIChatCompletion(ctx, httpClient, url, stealthHeaders, mergeOpenAIBody(paramsForNonStream, extraBody))
	if callErr != nil {
		release()
		errorLog(ctx, fmt.Sprintf("Error calling OpenAI client for %s: %v", request.Model, callErr))
		return jsonResult(500, createOpenAIErrorResponse(500, "Upstream service error.", "server_error")), nil
	}

	if choices := core.GetSlice(responseDict, "choices"); len(choices) > 0 {
		if messageDict := core.GetMap(core.AsMap(choices[0]), "message"); messageDict != nil {
			if _, exists := messageDict["extra_content"]; exists {
				if reasoningErr := safeExtractReasoning(messageDict); reasoningErr != nil {
					warnLog(ctx, fmt.Sprintf("模型 %s 的非流式思考内容处理失败：%v", request.Model, reasoningErr))
				} else {
					debugLog(ctx, "已处理响应消息中的扩展内容 extra_content")
				}
			}
		}
	}
	release()
	return jsonResult(200, responseDict), nil
}
