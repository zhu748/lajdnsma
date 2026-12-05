// 对应 app/vertex/api_helpers.py：Vertex 执行层——generation config 构建、
// 真假流式引擎、prefill 修复与 execute_gemini_call 汇聚点。

package vertex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/requestparams"
	"lajdnsma-go/internal/stealth"
)

// 提示词构造器种类，对应 Python 里 `prompt_func is create_gemini_prompt` 的判定。
const (
	promptKindGemini        = "gemini"
	promptKindEncrypted     = "encrypted"
	promptKindEncryptedFull = "encrypted_full"
)

// promptFunc 对应 execute_gemini_call 的 prompt_func 回调。
type promptFunc struct {
	Kind string
	Fn   func(ctx context.Context, chatMessages []map[string]any) (promptResult, error)
}

// promptGemini 对应 create_gemini_prompt。
var promptGemini = promptFunc{
	Kind: promptKindGemini,
	Fn: func(_ context.Context, chatMessages []map[string]any) (promptResult, error) {
		return createGeminiPrompt(chatMessages)
	},
}

// promptEncrypted 对应 create_encrypted_gemini_prompt。
var promptEncrypted = promptFunc{
	Kind: promptKindEncrypted,
	Fn:   createEncryptedGeminiPrompt,
}

// promptEncryptedFull 对应 create_encrypted_full_gemini_prompt。
var promptEncryptedFull = promptFunc{
	Kind: promptKindEncryptedFull,
	Fn:   createEncryptedFullGeminiPrompt,
}

// createOpenAIErrorResponse 对应 create_openai_error_response。
func createOpenAIErrorResponse(statusCode int, message, errorType string) map[string]any {
	return map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errorType,
			"code":    statusCode,
			"param":   nil,
		},
	}
}

// createGenerationConfig 对应 create_generation_config。
func createGenerationConfig(ctx context.Context, request *core.ChatCompletionRequest) (map[string]any, error) {
	generationConfig := map[string]any{}
	if request.Temperature != nil {
		generationConfig["temperature"] = *request.Temperature
	}
	if request.MaxTokens != nil {
		generationConfig["max_output_tokens"] = *request.MaxTokens
	}
	if request.TopP != nil {
		generationConfig["top_p"] = *request.TopP
	}
	if request.TopK != nil {
		generationConfig["top_k"] = *request.TopK
	}
	if request.Stop != nil {
		// 字符串 stop 归一为列表（主应用链路在 buildVertexRequest 已归一；
		// 此处兜底 standalone 形态，避免把非法标量类型发给上游）。
		if stop, isStr := request.Stop.(string); isStr {
			generationConfig["stop_sequences"] = []string{stop}
		} else {
			generationConfig["stop_sequences"] = request.Stop
		}
	}
	if request.Seed != nil {
		generationConfig["seed"] = *request.Seed
	}
	if request.PresencePenalty != nil {
		generationConfig["presence_penalty"] = *request.PresencePenalty
	}
	if request.FrequencyPenalty != nil {
		generationConfig["frequency_penalty"] = *request.FrequencyPenalty
	}
	if request.N != nil {
		generationConfig["candidate_count"] = *request.N
	}

	_, safetyList := config.SafetySettingsForMode(config.CurrentGenerationSettings(ctx).SafetyMode)
	if len(safetyList) > 0 {
		settings := make([]any, 0, len(safetyList))
		for _, entry := range safetyList {
			category := entry.Category
			threshold := entry.Threshold
			if threshold == "" {
				threshold = "BLOCK_NONE"
			}
			settings = append(settings, map[string]any{"category": category, "threshold": threshold})
		}
		generationConfig["safety_settings"] = settings
	}

	nativeOptions, err := nativeRequestOptions(request)
	if err != nil {
		return nil, err
	}
	for key, value := range nativeOptions {
		generationConfig[key] = value
	}
	return generationConfig, nil
}

// raiseIfBlocked 对应 _raise_if_blocked：上游返回 prompt_feedback.block_reason 时抛错。
func raiseIfBlocked(response map[string]any) error {
	feedback := core.GetMap(response, "promptFeedback")
	if feedback == nil {
		return nil
	}
	reason := core.GetString(feedback, "blockReason")
	if reason == "" {
		return nil
	}
	message := "Blocked by safety filter: " + reason
	if detail := core.GetString(feedback, "blockReasonMessage"); detail != "" {
		message += " (" + detail + ")"
	}
	return errors.New(message)
}

// isResponseValid 对应 is_response_valid。
func isResponseValid(ctx context.Context, response map[string]any) bool {
	if response == nil {
		debugLog(ctx, "上游响应为空，判定为无效响应")
		return false
	}
	candidates := core.GetSlice(response, "candidates")
	for _, rawCandidate := range candidates {
		candidate := core.AsMap(rawCandidate)
		for _, rawPart := range core.GetSlice(core.GetMap(candidate, "content"), "parts") {
			part := core.AsMap(rawPart)
			if part != nil && part["functionCall"] != nil {
				return true
			}
		}
	}
	if text, ok := response["text"].(string); ok && strings.TrimSpace(text) != "" {
		return true
	}
	for _, rawCandidate := range candidates {
		candidate := core.AsMap(rawCandidate)
		if text, ok := candidate["text"].(string); ok && strings.TrimSpace(text) != "" {
			return true
		}
		for _, rawPart := range core.GetSlice(core.GetMap(candidate, "content"), "parts") {
			part := core.AsMap(rawPart)
			if text, ok := part["text"].(string); ok && strings.TrimSpace(text) != "" {
				return true
			}
		}
	}
	debugLog(ctx, "响应无效：未检测到可用的文本内容或工具调用")
	return false
}

// countFunctionCalls 统计候选 parts 里的 functionCall 数量。
func countFunctionCalls(candidate map[string]any) int {
	count := 0
	for _, rawPart := range core.GetSlice(core.GetMap(candidate, "content"), "parts") {
		part := core.AsMap(rawPart)
		if part != nil && part["functionCall"] != nil {
			count++
		}
	}
	return count
}

// typeName 近似 Python 的 type(e).__name__，用于日志文本。
func typeName(err error) string {
	var native *NativeRequestError
	switch {
	case err == nil:
		return "None"
	case errors.As(err, &native):
		return "NativeRequestError"
	case errors.Is(err, context.DeadlineExceeded):
		return "TimeoutError"
	case errors.Is(err, context.Canceled):
		return "CancelledError"
	case errors.Is(err, io.EOF):
		return "StopAsyncIteration"
	}
	var upstream *upstreamHTTPError
	if errors.As(err, &upstream) {
		return "ClientError"
	}
	return "Exception"
}

// sseErrorFrames 把 sseErrorAndDone 的两帧结果转成切片，便于统一写出。
func sseErrorFrames(payload map[string]any) []string {
	first, second := sseErrorAndDone(payload)
	return []string{first, second}
}

// writeErrorFrames 对应 sse_error_and_done(err_resp) 的两帧输出。
func writeErrorFrames(writer io.Writer) {
	errorResponse := createOpenAIErrorResponse(500, "Upstream service error during streaming.", "server_error")
	for _, frame := range sseErrorFrames(errorResponse) {
		_, _ = io.WriteString(writer, frame)
	}
}

// baseFakeStreamOptions 对应 _base_fake_stream_engine 的关键字参数。
type baseFakeStreamOptions struct {
	ResponseID    string
	CreatedTS     int64
	Model         string
	IsAutoAttempt bool
	ReasoningText *string
	ContentText   *string
}

// baseFakeStreamEngine 对应 _base_fake_stream_engine（Gemini 伪流式引擎）。
func baseFakeStreamEngine(ctx context.Context, writer io.Writer, response map[string]any, opts baseFakeStreamOptions) error {
	if err := raiseIfBlocked(response); err != nil {
		return err
	}
	if !isResponseValid(ctx, response) {
		return fmt.Errorf(
			"Invalid/empty API response in fake stream for model %s: %s",
			opts.Model, truncateText(pyStr(response), 200),
		)
	}

	reasoningText := ""
	contentText := ""
	if opts.ReasoningText != nil {
		reasoningText = *opts.ReasoningText
	}
	if opts.ContentText != nil {
		contentText = *opts.ContentText
	}

	candidates := core.GetSlice(response, "candidates")
	var toolCalls []map[string]any
	if len(candidates) > 0 {
		offset := 0
		toolCalls = candidateToolCalls(core.AsMap(candidates[0]), &offset)
	}
	var usage map[string]any
	if metadata := core.AsMap(response["usageMetadata"]); metadata != nil {
		usage = openAIUsage(metadata)
	}
	mappedReason := openAIFinishReason("")
	if len(candidates) > 0 {
		mappedReason = openAIFinishReason(core.GetString(core.AsMap(candidates[0]), "finishReason"))
	}
	finishReason := mappedReason
	if len(toolCalls) > 0 && mappedReason == "stop" {
		finishReason = "tool_calls"
	}

	return replayAsSSE(ctx, writer, replayOptions{
		ResponseID:    opts.ResponseID,
		CreatedTS:     opts.CreatedTS,
		Model:         opts.Model,
		ReasoningText: reasoningText,
		ContentText:   contentText,
		ToolCalls:     toolCalls,
		FinishReason:  finishReason,
		Usage:         usage,
	})
}

// geminiFakeStreamGenerator 对应 gemini_fake_stream_generator：
// 后台非流式调用 + keepalive 心跳 + 分块回放。
// 引擎（_base_fake_stream_engine）在生成器内部恒以 is_auto_attempt=True 调用
// （api_helpers.py:290），因此引擎错误不写帧、由外层 except 决定：
// 直连（is_auto_attempt=False）时写 500 “Upstream service error during
// streaming.” 帧 + [DONE]；auto 尝试静默截断。
func (m *Manager) geminiFakeStreamGenerator(ctx context.Context, writer io.Writer, client *vertexClient, modelForAPICall string, body map[string]any, request *core.ChatCompletionRequest, prefillEcho string, isAutoAttempt bool) error {
	infoLog(ctx, fmt.Sprintf("准备 Gemini 伪流式请求：模型=%s，上游模型=%s", request.Model, modelForAPICall))
	responseID := stealth.GenOpenAIChunkID()
	createdTS := time.Now().Unix()
	interval := m.requestConfig(ctx).FakeStreamingInterval

	rawResponse, err := runTaskWithKeepalive(ctx, writer, keepaliveOptions{
		ResponseID:      responseID,
		CreatedTS:       createdTS,
		Model:           request.Model,
		IntervalSeconds: interval,
	}, func() (map[string]any, error) {
		return client.generateContent(ctx, modelForAPICall, body)
	})
	if err != nil {
		errorLog(ctx, fmt.Sprintf("Gemini 伪流式响应处理出错，模型=%s，错误=%s: %v", request.Model, typeName(err), err))
		if !isAutoAttempt {
			writeErrorFrames(writer)
		}
		return nil
	}

	reasoningText := ""
	contentText := ""
	candidates := core.GetSlice(rawResponse, "candidates")
	if len(candidates) > 0 {
		reasoningText, contentText = parseGeminiResponseForReasoningAndContent(core.AsMap(candidates[0]))
	} else if text, ok := rawResponse["text"]; ok && text != nil {
		contentText = pyStr(text)
	}
	if strings.HasSuffix(request.Model, "-encrypt-full") {
		reasoningText = deobfuscateText(reasoningText)
		contentText = deobfuscateText(contentText)
	}
	if prefillEcho != "" {
		contentText = messages.NewEchoStreamFilter(prefillEcho).FilterText(contentText, true, 0)
	}

	baseErr := baseFakeStreamEngine(ctx, writer, rawResponse, baseFakeStreamOptions{
		ResponseID:    responseID,
		CreatedTS:     createdTS,
		Model:         request.Model,
		IsAutoAttempt: true,
		ReasoningText: &reasoningText,
		ContentText:   &contentText,
	})
	if baseErr != nil {
		errorLog(ctx, fmt.Sprintf("Gemini 伪流式引擎出错，模型=%s，错误=%s: %v", request.Model, typeName(baseErr), baseErr))
		if !isAutoAttempt {
			// 引擎 re-raise → 外层 except（api_helpers.py:296-306）。
			errorLog(ctx, fmt.Sprintf("Gemini 伪流式响应处理出错，模型=%s，错误=%s: %v", request.Model, typeName(baseErr), baseErr))
			writeErrorFrames(writer)
		}
	}
	return nil
}

// vertexTrailingModelPrefill 对应 _vertex_trailing_model_prefill：
// 末尾纯文本 model turn 提取。
func vertexTrailingModelPrefill(promptList []map[string]any) (string, string, bool) {
	if len(promptList) == 0 {
		return "", "", false
	}
	last := promptList[len(promptList)-1]
	if core.GetString(last, "role") != "model" {
		return "", "", false
	}
	parts := core.GetSlice(last, "parts")
	if len(parts) == 0 {
		return "", "", false
	}
	texts := make([]string, 0, len(parts))
	for _, rawPart := range parts {
		part := core.AsMap(rawPart)
		text, ok := part["text"].(string)
		if !ok || truthy(part["thought"]) {
			return "", "", false
		}
		texts = append(texts, text)
	}
	prefillText := strings.Join(texts, "")
	if prefillText == "" {
		return "", "", false
	}
	precedingRole := ""
	for index := len(promptList) - 2; index >= 0; index-- {
		if len(core.GetSlice(promptList[index], "parts")) > 0 {
			precedingRole = core.GetString(promptList[index], "role")
			break
		}
	}
	return prefillText, precedingRole, true
}

// applyVertexPrefillFix 对应 _apply_vertex_prefill_fix：
// 应用 Vertex 路径的 prefill / model-turn 结尾兼容补丁。
func (m *Manager) applyVertexPrefillFix(ctx context.Context, prompt promptResult, modelToCall string) (promptResult, string, bool) {
	cfg := m.requestConfig(ctx)
	if !cfg.PrefillFix {
		return prompt, "", false
	}
	promptIsList := !prompt.Single
	var promptList []map[string]any
	if promptIsList {
		promptList = prompt.Items
	} else if len(prompt.Items) > 0 {
		promptList = []map[string]any{prompt.Items[0]}
	} else {
		promptList = nil
	}
	if len(promptList) == 0 || !messages.NeedsModelTurnFix(modelToCall, cfg.PrefillFixModels, cfg.PrefillFixExcludeModels) {
		return prompt, "", false
	}

	prefillText, precedingRole, ok := vertexTrailingModelPrefill(promptList)
	if !ok {
		return prompt, "", false
	}
	fixPrompt := cfg.PrefillFixPrompt
	if fixPrompt == "" {
		fixPrompt = messages.DefaultPrefillFixPrompt
	}
	if precedingRole == "user" || precedingRole == "function" {
		promptList = append(promptList, map[string]any{
			"role":  "user",
			"parts": []any{map[string]any{"text": fixPrompt}},
		})
		infoLog(ctx, fmt.Sprintf(
			"已追加 user turn 修复 prefill 兼容（Vertex %s -> 追加文本: %s）",
			modelToCall, pyRepr(fixPrompt),
		))
	} else {
		promptList = promptList[:len(promptList)-1]
		instructionPart := map[string]any{"text": messages.BuildPrefillFallbackInstruction(prefillText)}
		if len(promptList) > 0 && core.GetString(promptList[len(promptList)-1], "role") == "user" {
			previous := promptList[len(promptList)-1]
			parts := core.GetSlice(previous, "parts")
			parts = append(parts, instructionPart)
			promptList[len(promptList)-1] = map[string]any{"role": "user", "parts": parts}
		} else {
			promptList = append(promptList, map[string]any{"role": "user", "parts": []any{instructionPart}})
		}
		infoLog(ctx, fmt.Sprintf(
			"检测到畸形历史（model-only/连续 model），已按 JSON 兑底改写 Vertex prefill（%s）",
			modelToCall,
		))
	}

	echo := ""
	if cfg.PrefillFixStripEcho {
		echo = prefillText
	}
	return promptResult{Single: false, Items: promptList}, echo, true
}

// pyRepr 近似 Python 的 repr(str)，用于日志里的 {fix_prompt!r}。
func pyRepr(text string) string {
	escaped := strings.ReplaceAll(text, "\\", "\\\\")
	escaped = strings.ReplaceAll(escaped, "'", "\\'")
	escaped = strings.ReplaceAll(escaped, "\n", "\\n")
	escaped = strings.ReplaceAll(escaped, "\t", "\\t")
	return "'" + escaped + "'"
}

// copyConfig 复制 generation config（对应 dict.copy()）。
func copyConfig(source map[string]any) map[string]any {
	duplicate := make(map[string]any, len(source))
	for key, value := range source {
		duplicate[key] = value
	}
	return duplicate
}

// executeGeminiCall 对应 execute_gemini_call：Vertex 调用汇聚点。
func (m *Manager) executeGeminiCall(ctx context.Context, client *vertexClient, modelToCall string, prompt promptFunc, genConfigForCall map[string]any, request *core.ChatCompletionRequest, isAutoAttempt bool) (*Result, error) {
	chatMessages := request.Messages
	genConfig := copyConfig(genConfigForCall)
	sanitizedBudget := gemini.SanitizeThinkingGenai(ctx, modelToCall, genConfig)

	if prompt.Kind == promptKindGemini {
		instructions := make([]any, 0, 2)
		for len(chatMessages) > 0 {
			role := core.GetString(chatMessages[0], "role")
			if role != "system" && role != "developer" {
				break
			}
			instructionPrompt, err := createGeminiPrompt(chatMessages[:1])
			if err != nil {
				return nil, err
			}
			if len(instructionPrompt.Items) > 0 {
				for _, part := range core.GetSlice(instructionPrompt.Items[0], "parts") {
					instructions = append(instructions, part)
				}
			}
			chatMessages = chatMessages[1:]
		}
		if len(instructions) > 0 {
			genConfig["system_instruction"] = map[string]any{"parts": instructions}
		}
	}

	rawPrompt, err := prompt.Fn(ctx, chatMessages)
	if err != nil {
		return nil, err
	}
	actualPrompt, prefillEcho, prefillApplied := m.applyVertexPrefillFix(ctx, rawPrompt, modelToCall)

	flags := ParseModelRequest(request.Model)
	finalThinkingConfig := core.AsMap(genConfig["thinking_config"])
	thinkingSource := gemini.DetermineThinkingSource(
		ctx, modelToCall, finalThinkingConfig, sanitizedBudget,
		flags.IsNothinkingModel || flags.IsMaxThinkingModel,
	)
	observability.RecordRequestParams(ctx, map[string]any(requestparams.ExtractVertexUpstreamParams(
		genConfig,
		requestparams.UpstreamOptions{
			Model:          modelToCall,
			ThinkingSource: thinkingSource,
			PrefillFixed:   prefillApplied,
		},
	)))

	infoLog(ctx, fmt.Sprintf("开始 Gemini 请求：上游模型=%s，请求模型=%s", modelToCall, request.Model))

	fakeStreamingEnabled := m.requestConfig(ctx).FakeStreaming
	debugLog(ctx, fmt.Sprintf("模型 %s 的伪流式开关：%s", request.Model, pyBool(fakeStreamingEnabled)))

	body := buildGenerateContentRequest(actualPrompt.Value(), genConfig)

	if request.Stream {
		if fakeStreamingEnabled {
			return m.streamResult(ctx, func(streamCtx context.Context, writer io.Writer) error {
				return m.geminiFakeStreamGenerator(streamCtx, writer, client, modelToCall, body, request, prefillEcho, isAutoAttempt)
			}, nil), nil
		}
		return m.streamResult(ctx, func(streamCtx context.Context, writer io.Writer) error {
			return m.geminiRealStream(streamCtx, writer, client, modelToCall, body, request, prefillEcho)
		}, nil), nil
	}

	response, err := client.generateContent(ctx, modelToCall, body)
	if err != nil {
		return nil, err
	}
	if err := raiseIfBlocked(response); err != nil {
		return nil, err
	}
	if !isResponseValid(ctx, response) {
		return nil, fmt.Errorf(
			"Invalid non-streaming Gemini response for model string '%s'. Resp: %s",
			modelToCall, truncateText(pyStr(response), 200),
		)
	}
	return jsonResult(200, convertToOpenAIFormat(response, request.Model, prefillEcho)), nil
}

// geminiRealStream 对应 execute_gemini_call 内联的真流式生成器。
func (m *Manager) geminiRealStream(ctx context.Context, writer io.Writer, client *vertexClient, modelToCall string, body map[string]any, request *core.ChatCompletionRequest, prefillEcho string) error {
	responseID := stealth.GenOpenAIChunkID()
	candidateCount := request.NOrDefault()
	createdTS := time.Now().Unix()

	stream, err := client.generateContentStream(ctx, modelToCall, body)
	if err != nil {
		errorLog(ctx, fmt.Sprintf("流式上游调用失败，模型=%s，错误=%s: %v", modelToCall, typeName(err), err))
		writeErrorFrames(writer)
		return nil
	}
	defer stream.Close()

	echoFilter := messages.NewEchoStreamFilter(prefillEcho)
	finalReason := ""
	toolCount := 0
	var streamErr error
	for {
		chunk, err := stream.Next()
		if err != nil {
			streamErr = err
			break
		}
		candidates := core.GetSlice(chunk, "candidates")
		if len(candidates) > 0 {
			if reason := core.GetString(core.AsMap(candidates[0]), "finishReason"); reason != "" {
				finalReason = openAIFinishReason(reason)
			}
		}
		if _, err := io.WriteString(writer, convertChunkToOpenAI(chunk, request.Model, responseID, 0, createdTS, echoFilter, toolCount)); err != nil {
			return err
		}
		if len(candidates) > 0 {
			toolCount += countFunctionCalls(core.AsMap(candidates[0]))
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if tailText := echoFilter.FinalizeText(0); tailText != "" {
		if _, err := io.WriteString(writer, buildOpenAIChunk(responseID, createdTS, request.Model, map[string]any{"content": tailText}, nil, nil, 1)); err != nil {
			return err
		}
	}
	if !errors.Is(streamErr, io.EOF) {
		errorLog(ctx, fmt.Sprintf("流式上游调用失败，模型=%s，错误=%s: %v", modelToCall, typeName(streamErr), streamErr))
		writeErrorFrames(writer)
		return nil
	}
	if finalReason == "" {
		errorLog(ctx, fmt.Sprintf(
			"流式上游调用失败，模型=%s，错误=ValueError: Upstream stream ended without a finish reason",
			modelToCall,
		))
		writeErrorFrames(writer)
		return nil
	}
	if toolCount > 0 && finalReason == "stop" {
		finalReason = "tool_calls"
	}
	if _, err := io.WriteString(writer, createFinalChunk(request.Model, responseID, candidateCount, createdTS, nil, finalReason)); err != nil {
		return err
	}
	_, err = io.WriteString(writer, core.SSEDone())
	return err
}
