package gemini

// 对应 app/services/gemini.py 的请求构建部分：
//   GeminiClient._convert_request_data / _convert_openAI_request /
//   _build_function_declarations / _build_tool_config / _apply_prefill_fix，
// 以及 app/utils/gemini_response_processing.py 的 select_safety_settings
// （Python 由编排层算好 safety_settings 再传入，Go 在这里按同一规则选择）。

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

// geminiPayloadFields 对应 ChatRequestGemini 的字段及其别名，顺序即 model_dump(by_alias=True) 的键顺序。
var geminiPayloadFields = []struct{ alias, name string }{
	{"contents", "contents"},
	{"systemInstruction", "system_instruction"},
	{"safetySettings", "safetySettings"},
	{"generationConfig", "generationConfig"},
	{"tools", "tools"},
	{"toolConfig", "tool_config"},
}

// geminiPayloadDump 模拟 request.payload.model_dump(exclude_none=True, by_alias=True)：
// 只保留模型已知字段（pydantic 忽略未知字段）、populate_by_name 下别名与字段名都可作输入键、
// 输出用别名作键、丢弃值为 None 的字段，并深拷贝嵌套容器。
func geminiPayloadDump(payload map[string]any) map[string]any {
	data := make(map[string]any)
	if payload == nil {
		return data
	}
	for _, field := range geminiPayloadFields {
		v, ok := payload[field.alias]
		if !ok {
			v, ok = payload[field.name]
		}
		if !ok || v == nil {
			continue
		}
		data[field.alias] = deepCopy(v)
	}
	return data
}

// SelectSafetySettings 对应 select_safety_settings：按模型是否属于 Gemini 2.x 选择安全设置列表。
// SAFETY_MODE=default 时恒为 nil（不发送 safetySettings，即使调用方传入了旧版列表也不回退）。
func SelectSafetySettings(model string) []config.SafetySetting {
	standard, g2 := config.SafetySettings()
	if strings.Contains(model, "gemini-2") {
		return g2
	}
	return standard
}

// safetySettingsToAny 把安全设置列表转成 payload 里的 JSON 结构（[{"category": ..., "threshold": ...}]）。
func safetySettingsToAny(settings []config.SafetySetting) []any {
	out := make([]any, 0, len(settings))
	for _, s := range settings {
		out = append(out, map[string]any{"category": s.Category, "threshold": s.Threshold})
	}
	return out
}

// buildFunctionDeclarations 对应 _build_function_declarations：把 OpenAI tools 转成 Gemini function declarations。
func buildFunctionDeclarations(tools []map[string]any) []map[string]any {
	declarations := []map[string]any{}
	if len(tools) == 0 {
		return declarations
	}
	for _, tool := range tools {
		if core.GetString(tool, "type") != "function" {
			continue
		}
		funcDef := core.GetMap(tool, "function")
		if len(funcDef) == 0 {
			continue
		}
		declaration := map[string]any{}
		for _, key := range []string{"name", "description"} {
			if v, ok := funcDef[key]; ok && v != nil {
				declaration[key] = v
			}
		}
		if params, ok := funcDef["parameters"]; ok && params != nil {
			declaration["parameters"] = SanitizeGeminiSchemaValue(params)
		}
		if name, ok := declaration["name"]; ok && pyTruthy(name) {
			declarations = append(declarations, declaration)
		}
	}
	return declarations
}

// buildToolConfig 对应 _build_tool_config：把 OpenAI tool_choice 转成 Gemini tool_config；无有效模式返回 nil。
func buildToolConfig(choice any) map[string]any {
	if !pyTruthy(choice) {
		return nil
	}
	mode := ""
	var allowedFunctions []string
	switch c := choice.(type) {
	case string:
		switch c {
		case "none":
			mode = "NONE"
		case "auto":
			mode = "AUTO"
		case "required":
			mode = "ANY"
		}
	case map[string]any:
		switch core.GetString(c, "type") {
		case "function":
			if name := core.GetString(core.GetMap(c, "function"), "name"); name != "" {
				mode = "ANY"
				allowedFunctions = []string{name}
			}
		case "function_calling_config":
			if requested, ok := c["mode"].(string); ok {
				switch requested {
				case "AUTO", "ANY", "NONE":
					mode = requested
				}
			}
		}
	}
	if mode == "" {
		return nil
	}
	fnConfig := map[string]any{"mode": mode}
	if len(allowedFunctions) > 0 {
		fnConfig["allowed_function_names"] = allowedFunctions
	}
	return map[string]any{"function_calling_config": fnConfig}
}

// convertOpenAIRequest 对应 _convert_openAI_request：OpenAI 兼容请求 → Gemini payload（camelCase）。
// 返回 (api_version, data)。
func convertOpenAIRequest(req *core.Request, contents []map[string]any, safetySettings []config.SafetySetting, systemInstruction map[string]any) (string, map[string]any) {
	request := req.OpenAI
	configParams := map[string]any{
		"temperature":    request.TemperatureOrDefault(), // Python 默认 0.7，永远存在
		"candidateCount": request.NOrDefault(),           // Python 默认 1，永远存在
	}
	if request.MaxTokens != nil {
		configParams["maxOutputTokens"] = *request.MaxTokens
	}
	if request.TopP != nil {
		configParams["topP"] = *request.TopP
	}
	if request.TopK != nil {
		configParams["topK"] = *request.TopK
	}
	if request.Stop != nil {
		// stopSequences: list 原样使用，其它非 None 值包成单元素列表
		if stop, ok := request.Stop.([]any); ok {
			configParams["stopSequences"] = stop
		} else {
			configParams["stopSequences"] = []any{request.Stop}
		}
	}

	thinkingConfig := map[string]any{}
	if config.Get().EnableThinking {
		if request.ThinkingBudget == nil && request.ReasoningEffort != "" {
			if budget, ok := ThinkingBudgetForEffort(request.ReasoningEffort); ok {
				thinkingConfig["thinkingBudget"] = budget
			}
		}
		if request.ThinkingBudget != nil {
			thinkingConfig["thinkingBudget"] = ClampThinkingBudget(*request.ThinkingBudget)
		}
		if request.ExposeReasoning {
			thinkingConfig["include_thoughts"] = true
		}
	}
	if len(thinkingConfig) > 0 {
		configParams["thinkingConfig"] = thinkingConfig
	}

	generationConfig := map[string]any{}
	for k, v := range configParams {
		if v != nil {
			generationConfig[k] = v
		}
	}

	responseFormat := request.ResponseFormat
	switch core.GetString(responseFormat, "type") {
	case "json_object":
		generationConfig["responseMimeType"] = "application/json"
	case "json_schema":
		generationConfig["responseMimeType"] = "application/json"
		jsonSchema := any(map[string]any{})
		if js := core.GetMap(responseFormat, "json_schema"); js != nil {
			if schema, ok := js["schema"]; ok {
				jsonSchema = schema
			}
		}
		generationConfig["responseJsonSchema"] = jsonSchema
	}

	apiVersion := "v1beta"
	if strings.Contains(request.Model, "think") {
		apiVersion = "v1alpha"
	}

	contentsAny := make([]any, 0, len(contents))
	for _, c := range contents {
		contentsAny = append(contentsAny, c)
	}
	data := map[string]any{
		"contents":         contentsAny,
		"generationConfig": generationConfig,
	}
	if len(safetySettings) > 0 {
		data["safetySettings"] = safetySettingsToAny(safetySettings)
	}

	functionDeclarations := buildFunctionDeclarations(request.Tools)
	if len(functionDeclarations) > 0 {
		declarations := make([]any, 0, len(functionDeclarations))
		for _, d := range functionDeclarations {
			declarations = append(declarations, d)
		}
		data["tools"] = []any{map[string]any{"function_declarations": declarations}}
		if toolConfig := buildToolConfig(request.ToolChoiceOrDefault()); toolConfig != nil {
			data["tool_config"] = toolConfig
		}
	}

	if len(systemInstruction) > 0 {
		data["system_instruction"] = systemInstruction
	}

	return apiVersion, data
}

// BuiltRequest 是 _convert_request_data 加 URL / headers 组装的结果，stream_chat 与 complete_chat 共用。
type BuiltRequest struct {
	APIVersion string
	// Model 是实际请求上游的模型名（已去掉 "-search" 联网后缀）。
	Model           string
	URL             string
	Headers         map[string]string
	Body            map[string]any
	PrefillEcho     string // 本次请求用于去除回显的 prefill 原文；空表示没有
	SanitizedBudget bool   // sanitize_thinking_for_model 是否发生了 budget → level 换算
	ThinkingSource  string // determine_thinking_source 的决策来源
	Key             string // 实际使用的 API Key
}

// prepareRequestMessages 对应 utils/request_format.prepare_request_messages：
// gemini 格式直接返回 (True, None, None)；OpenAI 格式交给 messages 包（通过钩子）转换。
func prepareRequestMessages(ctx context.Context, req *core.Request) (isGemini bool, contents []map[string]any, systemInstruction map[string]any, prefillEcho string, err error) {
	if req.IsGemini() {
		return true, nil, nil, "", nil
	}
	if PrepareRequestMessages != nil {
		return PrepareRequestMessages(ctx, req)
	}
	request := req.OpenAI
	if request == nil {
		return false, nil, nil, "", internalBug{errors.New("gemini: OpenAI 格式请求缺少 ChatCompletionRequest（req.OpenAI 为空）")}
	}
	skipRandomString := request.SourceProtocol == "claude" || request.SourceProtocol == "responses"
	if ConvertMessagesFull != nil {
		contents, systemInstruction, prefillEcho, err = ConvertMessagesFull(request.Messages, true, request.Model, skipRandomString)
	} else if ConvertMessages != nil {
		contents, systemInstruction, err = ConvertMessages(request.Messages, true, request.Model, skipRandomString)
	} else {
		return false, nil, nil, "", internalBug{ErrHooksNotWired}
	}
	if err != nil {
		// Python: except ValueError as exc: raise HTTPException(status_code=400, detail=f"Invalid request messages: {exc}")
		return false, nil, nil, "", err
	}
	return false, contents, systemInstruction, prefillEcho, nil
}

// ErrHooksNotWired 表示消息转换钩子尚未接入（属于部署/接线错误，不是客户端请求非法，因此不是 400）。
var ErrHooksNotWired = errors.New("gemini: 消息转换钩子未接入（gemini.PrepareRequestMessages / gemini.ConvertMessages 为空），无法处理 OpenAI 格式请求")

// internalBug 标记「移植/接线缺陷」类错误：按原样返回（普通 error），不包装成 400。
type internalBug struct{ err error }

func (e internalBug) Error() string { return e.err.Error() }
func (e internalBug) Unwrap() error { return e.err }

// invalidMessagesError 把消息转换错误包装成 400（对应 HTTPException(400, detail="Invalid request messages: ...")）。
func invalidMessagesError(err error) error {
	detail := err.Error()
	if d, ok := err.(interface{ Detail() string }); ok {
		detail = d.Detail()
	}
	if !strings.HasPrefix(detail, "Invalid request messages: ") {
		detail = "Invalid request messages: " + detail
	}
	body, _ := core.MarshalJSON(map[string]any{"detail": detail})
	return &upstreamerr.UpstreamError{StatusCode: 400, Body: body, Kind: upstreamerr.KindHTTP, Err: errors.New(detail), Op: "gemini.convert_messages"}
}

// build 对应 _convert_request_data：请求体构建（转换 → 清洗 → 联网搜索 → prefill 补丁 → thinking 覆盖/净化），
// 再按 streaming 组装 URL 与 headers。这是纯函数步骤，不发网络请求。
func (c *Client) build(ctx context.Context, req *core.Request, apiKey string, streaming bool) (*BuiltRequest, error) {
	if req == nil {
		return nil, errors.New("gemini: req 为空")
	}
	key := c.key(apiKey)
	model := req.Model
	formatType := req.FormatType
	isGemini := formatType == "gemini"

	var (
		contents          []map[string]any
		systemInstruction map[string]any
		prefillEcho       string
		apiVersion        string
		data              map[string]any
	)

	if isGemini {
		// api_version：请求指定且合法则沿用，否则按模型名是否含 "think" 选择
		switch req.APIVersion {
		case "v1", "v1beta", "v1alpha":
			apiVersion = req.APIVersion
		default:
			apiVersion = "v1beta"
			if strings.Contains(req.Model, "think") {
				apiVersion = "v1alpha"
			}
		}
		data = geminiPayloadDump(req.Payload)
		if _, ok := data["systemInstruction"]; ok {
			delete(data, "system_instruction")
		}
	} else {
		isGeminiFormat, convContents, convSystem, echo, err := prepareRequestMessages(ctx, req)
		if err != nil {
			var bug internalBug
			if errors.As(err, &bug) {
				return nil, bug.err
			}
			return nil, invalidMessagesError(err)
		}
		if isGeminiFormat {
			// 仅当 PrepareRequestMessages 钩子自行判定为 gemini 时（正常不会走到这里，formatType 已判定）
			return nil, errors.New("gemini: PrepareRequestMessages 钩子对 OpenAI 格式请求返回了 isGemini=true")
		}
		contents, systemInstruction, prefillEcho = convContents, convSystem, echo
		apiVersion, data = convertOpenAIRequest(req, contents, SelectSafetySettings(req.Model), systemInstruction)
	}

	data = SanitizeGeminiPayload(data)

	if config.Get().Search.SearchMode && strings.HasSuffix(req.Model, "-search") {
		logging.Default.Log(ctx, logging.Info, "开启联网搜索模式", "key", redact.KeyID(key), "model", req.Model)
		tools, _ := data["tools"].([]any)
		data["tools"] = append(tools, map[string]any{"google_search": map[string]any{}})
		model = strings.TrimSuffix(req.Model, "-search")
	}

	// Prefill 补丁（原生 Gemini 路径；OpenAI 路径已在 convert_messages 完成，prefillEcho 由钩子带回）
	if isGemini {
		// Python: set_current_prefill_echo(prefill_echo) —— 原生路径总是重置本次请求的 echo
		prefillEcho = ""
		settings := config.Get()
		if settings.PrefillFix && model != "" && NeedsModelTurnFix(model, settings.PrefillFixModels, settings.PrefillFixExcludeModels) {
			// _apply_prefill_fix：读取 PREFILL_FIX_PROMPT 并委托至 apply_prefill_fix
			contentsAny, _ := data["contents"].([]any)
			newContents, echo, changed := applyPrefillFixAny(contentsAny, model, settings.PrefillFixPrompt, func(level, msg string) {
				logging.LogByLevel(ctx, level, msg)
			})
			if changed {
				data["contents"] = newContents
			}
			prefillEcho = echo
		}
	}

	ApplyThinkingOverride(ctx, model, data)
	sanitizedBudget := SanitizeThinkingForModel(ctx, model, data)

	built := &BuiltRequest{
		APIVersion:      apiVersion,
		Model:           model,
		Headers:         stealth.GeminiHeaders(streaming),
		Body:            data,
		PrefillEcho:     prefillEcho,
		SanitizedBudget: sanitizedBudget,
		Key:             key,
	}
	built.Headers["x-goog-api-key"] = key
	action := "generateContent"
	if streaming {
		action = "streamGenerateContent?alt=sse"
	}
	built.URL = fmt.Sprintf("%s/%s/models/%s:%s", BaseURL, apiVersion, model, action)

	// 观测记录（对应 try: record_request_params(extract_gemini_upstream_params(...)) except Exception: pass）
	built.ThinkingSource = recordRequestParams(ctx, built)

	return built, nil
}

// recordRequestParams 对应 _convert_request_data 末尾的观测代码块；任何异常都吞掉（Python: except Exception: pass）。
func recordRequestParams(ctx context.Context, built *BuiltRequest) (source string) {
	defer func() {
		_ = recover()
	}()

	finalGen := core.GetMap(built.Body, "generationConfig")
	finalTC := core.GetMap(finalGen, "thinkingConfig")
	source = DetermineThinkingSource(ctx, built.Model, finalTC, built.SanitizedBudget, false)

	if ExtractGeminiUpstreamParams != nil && RecordRequestParams != nil {
		prefillFixed := built.PrefillEcho != "" || PrefillEchoFromContext(ctx) != ""
		RecordRequestParams(ctx, ExtractGeminiUpstreamParams(built.Body, built.Model, built.APIVersion, source, prefillFixed))
	}
	return source
}

// Build 对应 _convert_request_data + URL/headers 组装（streaming 取决于 req.Stream），返回完整构建结果。
func (c *Client) Build(ctx context.Context, req *core.Request, apiKey string) (*BuiltRequest, error) {
	if req == nil {
		return nil, errors.New("gemini: req 为空")
	}
	return c.build(ctx, req, apiKey, req.Stream)
}

// BuildRequestData 是 Build 的展开形式：纯请求构建步骤（转换 + 清洗 + 联网搜索 + thinking 覆盖），不发网络请求。
// URL 与 headers 的 streaming 形态取决于 req.Stream。err 为 *upstreamerr.UpstreamError（StatusCode 400，
// 对应消息参数非法）或描述内部错误的普通 error。
func (c *Client) BuildRequestData(ctx context.Context, req *core.Request, apiKey string) (apiVersion string, url string, body map[string]any, headers map[string]string, err error) {
	built, err := c.Build(ctx, req, apiKey)
	if err != nil {
		return "", "", nil, nil, err
	}
	return built.APIVersion, built.URL, built.Body, built.Headers, nil
}
