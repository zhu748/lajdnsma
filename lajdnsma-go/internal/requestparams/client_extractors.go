// 本文件对应 client_extractors.py：客户端入站请求参数提取
// （按协议拆分为独立小函数：Chat / Claude / Responses / Gemini / Embedding）。
package requestparams

import (
	"reflect"
	"strings"

	"lajdnsma-go/internal/core"
)

// 协议名 → Python extract_request_object_params 为该协议生成的请求路径。
// ExtractFromClient 的 protocol 参数为协议名时据此映射；路径本身也可直接传入。
var protocolPaths = map[string]string{
	"openai":     "/v1/chat/completions",
	"chat":       "/v1/chat/completions",
	"claude":     "/v1/messages",
	"responses":  "/v1/responses",
	"embedding":  "/v1/embeddings",
	"embeddings": "/v1/embeddings",
}

// ExtractFromClient 对应 extract_client_request_params(body, path) 的 Go 侧入口：
// 从客户端原始 JSON 请求体提取元信息，兼容 Chat / Responses / Claude / Gemini / Embedding。
//
// protocol 既可以是请求路径（含 "/"，例如 "/v1/chat/completions"），也可以是协议名
// openai|chat|claude|responses|embedding|gemini；gemini 的路径按
// extract_request_object_params 的 Gemini 分支规则拼为 /v1beta/models/{model}:{generateContent|streamGenerateContent}。
// headers 仅供接口兼容：Python 实现不读取请求头，本函数同样忽略。
// 入参不会被修改，返回新字典。
func ExtractFromClient(protocol string, payload map[string]any, headers map[string]string) Params {
	path := protocol
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "openai", "chat", "claude", "responses", "embedding", "embeddings":
		path = protocolPaths[strings.ToLower(strings.TrimSpace(protocol))]
	case "gemini":
		action := "generateContent"
		if stream, ok := payload["stream"].(bool); ok && stream {
			action = "streamGenerateContent"
		}
		model, _ := payload["model"].(string)
		path = "/v1beta/models/" + model + ":" + action
	}
	if payload == nil {
		payload = map[string]any{}
	}
	return ExtractClientRequestParams(payload, path)
}

// pyList 对应 isinstance(x, list)：JSON 数组（[]any）或任意其它 Go 切片/数组；
// 字符串、字节串、字典与 nil 都不是列表。
func pyList(v any) ([]any, bool) {
	switch t := v.(type) {
	case []any:
		return t, true
	case nil, string, []byte, map[string]any, Params:
		return nil, false
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, false
	}
	out := make([]any, rv.Len())
	for i := range out {
		out[i] = rv.Index(i).Interface()
	}
	return out, true
}

// thinkingOffLevel 对应 `effort in {"none", "off", "disabled"}`。
func thinkingOffLevel(level string) bool {
	switch level {
	case "none", "off", "disabled":
		return true
	}
	return false
}

// extractEmbeddingParams 对应 _extract_embedding_params(body, out)。
func extractEmbeddingParams(body map[string]any, out Params) Params {
	inp := body["input"]
	items := body["items"]
	inputList, inputIsList := pyList(inp)
	itemList, itemsAreList := pyList(items)
	switch {
	case isString(inp):
		out["message_count"] = 1
	case inputIsList:
		out["message_count"] = len(inputList)
	case itemsAreList:
		out["message_count"] = len(itemList)
	}
	if enc, ok := body["encoding_format"].(string); ok && enc != "" {
		out["response_format"] = enc
	}
	return out
}

func isString(v any) bool {
	_, ok := v.(string)
	return ok
}

// extractGeminiClientParams 对应 _extract_gemini_client_params(body, out)。
func extractGeminiClientParams(body map[string]any, out Params) Params {
	if contents, ok := pyList(body["contents"]); ok {
		out["message_count"] = len(contents)
		imageCount := 0
		for _, raw := range contents {
			if c := asMap(raw); c != nil {
				imageCount += countImagesInContent(c["parts"])
			}
		}
		out["image_count"] = imageCount
	}
	if pyTruthy(pyOr(body["systemInstruction"], body["system_instruction"])) {
		out["has_system_prompt"] = true
	}

	if gen := asMap(body["generationConfig"]); gen != nil {
		extractGeminiGenerationFields(gen, out, true)
		if tc := asMap(pyOr(gen["thinkingConfig"], gen["thinking_config"])); tc != nil && len(tc) > 0 {
			level, budget, includeThoughts := thinkingConfigFields(tc)
			reqThink := map[string]any{"raw_field": "thinkingConfig"}
			if level != "" {
				reqThink["level"] = level
				reqThink["enabled"] = true
			}
			if budget != nil {
				reqThink["budget"] = *budget
				reqThink["enabled"] = *budget != 0
			}
			if includeThoughts != nil {
				reqThink["include_thoughts"] = *includeThoughts
			}
			out["requested_thinking"] = reqThink
		}
	}

	extractGeminiToolsAndConfig(body, out)
	return out
}

// extractResponsesClientParams 对应 _extract_responses_client_params(body, out)。
func extractResponsesClientParams(body map[string]any, out Params) {
	inp := body["input"]
	hasSys := pyTruthy(body["instructions"])
	imgCount := 0
	if isString(inp) {
		out["message_count"] = 1
	} else if list, ok := pyList(inp); ok {
		out["message_count"] = len(list)
		for _, raw := range list {
			item := asMap(raw)
			if item == nil {
				continue
			}
			if role, _ := item["role"].(string); role == "system" || role == "developer" {
				hasSys = true
			}
			if t, _ := item["type"].(string); t == "input_image" || t == "image_url" {
				imgCount++
			} else {
				imgCount += countImagesInContent(item["content"])
			}
		}
	}
	if hasSys {
		out["has_system_prompt"] = true
	}
	if imgCount != 0 {
		out["image_count"] = imgCount
	}

	if maxOut := posIntOrNone(pyOr(body["max_output_tokens"], body["max_completion_tokens"], body["max_tokens"])); maxOut != nil {
		out["requested_max_output_tokens"] = *maxOut
		out["max_output_tokens"] = *maxOut
	}

	if fmt := normalizeResponseFormat(body["text"]); fmt != "" {
		out["response_format"] = fmt
	}

	if reasoning := asMap(body["reasoning"]); reasoning != nil && len(reasoning) > 0 {
		reqThink := map[string]any{"raw_field": "reasoning.effort"}
		if effort := cleanLevel(reasoning["effort"]); effort != "" {
			reqThink["level"] = effort
			reqThink["enabled"] = !thinkingOffLevel(effort)
		}
		if reasoning["summary"] != nil {
			reqThink["include_thoughts"] = true
		}
		if len(reqThink) > 1 {
			out["requested_thinking"] = reqThink
		}
	}
}

// extractChatThinkingFields 对应 _extract_chat_thinking_fields(source_get)：
// 从 reasoning_effort / thinking_budget / enable_thinking / expose_reasoning 组装 requested_thinking，
// 后出现的 budget 覆盖 effort 的 enabled；enable_thinking 仅在尚未确定时补默认（setdefault）。
func extractChatThinkingFields(get func(key string) any) map[string]any {
	reqThink := map[string]any{}
	if effort := cleanLevel(get("reasoning_effort")); effort != "" {
		reqThink["level"] = effort
		reqThink["enabled"] = !thinkingOffLevel(effort)
		reqThink["raw_field"] = "reasoning_effort"
	}
	if budget := intOrNone(get("thinking_budget")); budget != nil {
		reqThink["budget"] = *budget
		reqThink["enabled"] = *budget != 0
		reqThink["raw_field"] = "thinking_budget"
	}
	if enableThinking := boolOrNone(get("enable_thinking")); enableThinking != nil {
		if _, ok := reqThink["enabled"]; !ok {
			reqThink["enabled"] = *enableThinking
		}
		if _, ok := reqThink["raw_field"]; !ok {
			reqThink["raw_field"] = "enable_thinking"
		}
	}
	if expose := boolOrNone(get("expose_reasoning")); expose != nil {
		reqThink["include_thoughts"] = *expose
	}
	return reqThink
}

// extractChatOrClaudeClientParams 对应 _extract_chat_or_claude_client_params(body, out, protocol)。
func extractChatOrClaudeClientParams(body map[string]any, out Params, protocol string) {
	messages, isList := pyList(body["messages"])
	hasSys := false
	if protocol == ProtocolClaude {
		hasSys = pyTruthy(body["system"])
	}
	imgCount := 0
	if isList {
		out["message_count"] = len(messages)
		for _, raw := range messages {
			msg := asMap(raw)
			if msg == nil {
				continue
			}
			if role, _ := msg["role"].(string); role == "system" || role == "developer" {
				hasSys = true
			}
			imgCount += countImagesInContent(msg["content"])
		}
	}
	if hasSys {
		out["has_system_prompt"] = true
	}
	if imgCount != 0 {
		out["image_count"] = imgCount
	}

	if maxOut := posIntOrNone(pyOr(body["max_completion_tokens"], body["max_tokens"], body["max_output_tokens"])); maxOut != nil {
		out["requested_max_output_tokens"] = *maxOut
		out["max_output_tokens"] = *maxOut
	}

	if fmt := normalizeResponseFormat(body["response_format"]); fmt != "" {
		out["response_format"] = fmt
	}

	if protocol == ProtocolClaude {
		if thinking := asMap(body["thinking"]); thinking != nil && len(thinking) > 0 {
			ttype := cleanLevel(thinking["type"])
			budget := intOrNone(thinking["budget_tokens"])
			reqThink := map[string]any{"raw_field": "thinking"}
			switch ttype {
			case "enabled":
				reqThink["enabled"] = true
				if budget != nil {
					reqThink["budget"] = *budget
				}
			case "disabled":
				reqThink["enabled"] = false
				reqThink["budget"] = 0
			}
			if len(reqThink) > 1 {
				out["requested_thinking"] = reqThink
			}
		}
	} else if reqThink := extractChatThinkingFields(func(key string) any { return body[key] }); len(reqThink) > 0 {
		out["requested_thinking"] = reqThink
	}
}

// extractCommonOpenAIParams 对应 _extract_common_openai_params(body, out, model)。
func extractCommonOpenAIParams(body map[string]any, out Params, model string) {
	for _, key := range []string{"temperature", "top_p", "top_k", "presence_penalty", "frequency_penalty"} {
		if _, present := body[key]; !present {
			continue
		}
		if val := numOrNone(body[key]); val != nil {
			out[key] = val
		}
	}

	if cand := posIntOrNone(body["n"]); cand != nil {
		out["candidate_count"] = *cand
	}
	if seed := intOrNone(body["seed"]); seed != nil {
		out["seed"] = *seed
	}
	stopRaw := body["stop_sequences"]
	if _, present := body["stop"]; present {
		stopRaw = body["stop"]
	}
	if stopCnt := countStopSequences(stopRaw); stopCnt != nil {
		out["stop_count"] = *stopCnt
	}

	if tools, ok := pyList(body["tools"]); ok && len(tools) > 0 {
		out["tools_count"] = len(tools)
	}
	tcRaw := body["tool_choice"]
	if tcNorm := normalizeToolChoice(tcRaw); tcNorm != "" {
		out["tool_choice"] = tcNorm
	}
	if parallel, ok := body["parallel_tool_calls"].(bool); ok {
		out["parallel_tool_calls"] = parallel
	} else if tc, ok := tcRaw.(map[string]any); ok {
		if disable, ok := tc["disable_parallel_tool_use"].(bool); ok {
			out["parallel_tool_calls"] = !disable
		}
	}

	if model != "" && !pyTruthy(out["requested_thinking"]) {
		lowModel := strings.ToLower(model)
		switch {
		case strings.HasSuffix(lowModel, "-nothinking"):
			out["requested_thinking"] = map[string]any{"enabled": false, "budget": 0, "raw_field": "suffix"}
		case strings.HasSuffix(lowModel, "-max"):
			out["requested_thinking"] = map[string]any{"enabled": true, "level": "high", "raw_field": "suffix"}
		}
	}
}

// ExtractClientRequestParams 对应 extract_client_request_params(body, path="")：
// 从客户端原始 JSON 请求体提取元信息，兼容 Chat / Responses / Claude / Gemini / Embedding。
// body 为 nil 时对应 Python 的非 dict 入参，返回空字典。
func ExtractClientRequestParams(body map[string]any, path string) Params {
	if body == nil {
		return Params{}
	}

	protocol := ProtocolLabelFromPath(path)
	out := Params{"protocol": protocol}
	if apiVer := extractAPIVersion(path); apiVer != "" {
		out["api_version"] = apiVer
	}

	var model string
	if m, ok := body["model"].(string); ok {
		model = m
	} else {
		model = extractGeminiModelFromPath(path)
	}
	if stream, ok := body["stream"].(bool); ok {
		out["stream_requested"] = stream
	} else if strings.Contains(path, ":streamGenerateContent") {
		out["stream_requested"] = true
	} else if strings.Contains(path, ":generateContent") {
		out["stream_requested"] = false
	}

	if model != "" && strings.HasSuffix(strings.ToLower(model), "-search") {
		out["search_enabled"] = true
	}

	switch protocol {
	case ProtocolEmbedding:
		return extractEmbeddingParams(body, out)
	case ProtocolGemini:
		return extractGeminiClientParams(body, out)
	case ProtocolResponses:
		extractResponsesClientParams(body, out)
	default:
		extractChatOrClaudeClientParams(body, out, protocol)
	}

	extractCommonOpenAIParams(body, out, model)
	return out
}

// pydantic ChatCompletionRequest（app/models/schemas.py）中非 Optional 字段的默认值：
// 请求对象上 getattr 永远能读到这些值，Go 侧用指针表示“未提供”，在此回填同样的默认值。
const (
	defaultTemperature       = 0.7
	defaultPresencePenalty   = 0.0
	defaultFrequencyPenalty  = 0.0
	defaultN                 = 1
	defaultToolChoice        = "auto"
	defaultEnableThinkingVal = true
)

// ExtractRequestObjectParams 对应 extract_request_object_params(request)：
// 从已解析的请求对象补全元信息（兼容超过 256KB 的大请求体）。
// Gemini 请求（FormatType == "gemini" 且 Payload 非空）按 exclude_none 序列化后走客户端提取；
// 其它请求读取 OpenAI 兼容字段（core.ChatCompletionRequest）。
// 入参不会被修改。
func ExtractRequestObjectParams(request *core.Request) Params {
	if request == nil {
		return Params{}
	}
	if request.FormatType == "gemini" && request.Payload != nil {
		body := dropNilDeep(request.Payload)
		body["stream"] = request.Stream
		if request.Model != "" {
			body["model"] = request.Model
		}
		ver := request.APIVersion
		pathVersion := ver
		if pathVersion == "" {
			pathVersion = "v1beta"
		}
		action := "generateContent"
		if request.Stream {
			action = "streamGenerateContent"
		}
		path := "/" + pathVersion + "/models/" + request.Model + ":" + action
		res := ExtractClientRequestParams(body, path)
		if ver != "" {
			res["api_version"] = ver
		}
		return res
	}

	req := request.OpenAI
	if req == nil {
		req = &core.ChatCompletionRequest{}
	}
	proto := ProtocolChat
	if req.SourceProtocol != "" {
		proto = ProtocolLabelFromPathAndSource("", req.SourceProtocol)
	}
	out := Params{"protocol": proto}
	// Python 读取 request.model / request.stream；Go 侧 OpenAI 请求与统一 Request 上的同名字段
	// 由 core.NewOpenAIRequest 保持一致，这里以 OpenAI 请求为准、统一字段兜底。
	model := req.Model
	if model == "" {
		model = request.Model
	}
	if strings.HasSuffix(strings.ToLower(model), "-search") {
		out["search_enabled"] = true
	}
	// pydantic 的 stream 默认 False，getattr 永不为 None。
	out["stream_requested"] = req.Stream

	out["message_count"] = len(req.Messages)
	hasSys := false
	imgs := 0
	for _, m := range req.Messages {
		if role, _ := m["role"].(string); role == "system" || role == "developer" {
			hasSys = true
		}
		imgs += countImagesInContent(m["content"])
	}
	if hasSys {
		out["has_system_prompt"] = true
	}
	if imgs != 0 {
		out["image_count"] = imgs
	}

	if maxTok := posIntOrNone(intPtrAny(req.MaxTokens)); maxTok != nil {
		out["requested_max_output_tokens"] = *maxTok
		out["max_output_tokens"] = *maxTok
	}

	for _, attr := range []string{"temperature", "top_p", "top_k", "presence_penalty", "frequency_penalty"} {
		var raw any
		switch attr {
		case "temperature":
			raw = floatPtrAnyDefault(req.Temperature, defaultTemperature)
		case "top_p":
			raw = floatPtrAny(req.TopP)
		case "top_k":
			raw = floatPtrAny(req.TopK)
		case "presence_penalty":
			raw = floatPtrAnyDefault(req.PresencePenalty, defaultPresencePenalty)
		case "frequency_penalty":
			raw = floatPtrAnyDefault(req.FrequencyPenalty, defaultFrequencyPenalty)
		}
		if val := numOrNone(raw); val != nil {
			out[attr] = val
		}
	}

	if nVal := posIntOrNone(intPtrAnyDefault(req.N, defaultN)); nVal != nil {
		out["candidate_count"] = *nVal
	}
	if seed := intOrNone(intPtrAny(req.Seed)); seed != nil {
		out["seed"] = *seed
	}
	if stopCnt := countStopSequences(req.Stop); stopCnt != nil {
		out["stop_count"] = *stopCnt
	}
	if fmt := normalizeResponseFormat(req.ResponseFormat); fmt != "" {
		out["response_format"] = fmt
	}

	if len(req.Tools) > 0 {
		out["tools_count"] = len(req.Tools)
	}
	toolChoice := req.ToolChoice
	if toolChoice == nil {
		toolChoice = defaultToolChoice // pydantic 默认 "auto"
	}
	if tcNorm := normalizeToolChoice(toolChoice); tcNorm != "" {
		out["tool_choice"] = tcNorm
	}
	if parallel, ok := boolPtrAny(req.ParallelToolCalls).(bool); ok {
		out["parallel_tool_calls"] = parallel
	}

	enableThinking := boolPtrAny(req.EnableThinking)
	if enableThinking == nil {
		enableThinking = defaultEnableThinkingVal // pydantic 默认 True
	}
	reqThink := extractChatThinkingFields(func(key string) any {
		switch key {
		case "reasoning_effort":
			return req.ReasoningEffort
		case "thinking_budget":
			return intPtrAny(req.ThinkingBudget)
		case "enable_thinking":
			return enableThinking
		case "expose_reasoning":
			if req.ExposeReasoning {
				return true
			}
			return nil
		}
		return nil
	})
	if len(reqThink) > 0 {
		out["requested_thinking"] = reqThink
	}
	return out
}

// intPtrAny / floatPtrAny / boolPtrAny 把 Go 的可选指针转换为 Python getattr 的返回值：
// nil 指针对应 None；def 是 pydantic 字段默认值（Python 侧永远读得到该值）。
func intPtrAnyDefault(p *int, def int) any {
	if p == nil {
		return def
	}
	return *p
}

// intPtrAny / floatPtrAny：Optional 字段，未提供即 None。
func intPtrAny(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

func floatPtrAny(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

// floatPtrAnyDefault：带 pydantic 默认值的非 Optional 字段。
func floatPtrAnyDefault(p *float64, def float64) any {
	if p == nil {
		return def
	}
	return *p
}

func boolPtrAny(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

// dropNilDeep 对应 payload.model_dump(exclude_none=True)：深拷贝并去掉值为 None 的键，入参不变。
func dropNilDeep(src map[string]any) map[string]any {
	out := make(map[string]any, len(src))
	for k, v := range src {
		if v == nil {
			continue
		}
		if sub := asMap(v); sub != nil {
			out[k] = dropNilDeep(sub)
			continue
		}
		if list, ok := pyList(v); ok {
			items := make([]any, 0, len(list))
			for _, item := range list {
				if item == nil {
					continue
				}
				if sub := asMap(item); sub != nil {
					items = append(items, dropNilDeep(sub))
				} else {
					items = append(items, item)
				}
			}
			out[k] = items
			continue
		}
		out[k] = v
	}
	return out
}
