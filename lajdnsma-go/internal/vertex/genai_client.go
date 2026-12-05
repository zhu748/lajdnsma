// 对应 google-genai 的 Client(vertexai=True, ...) 的最小 REST 等价实现：
// 只覆盖本项目用到的 generateContent / streamGenerateContent，凭证由
// credentials_manager + auth.go 提供，HTTP 全部经过 internal/httpx。

package vertex

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

// 以下变量允许测试替换端点，生产环境保持 Google 官方地址。
var (
	// aiPlatformBaseURL 是 global 位置与 Express 模式的端点。
	aiPlatformBaseURL = "https://aiplatform.googleapis.com"
	// regionalBaseURLTemplate 是区域端点模板（{location}-aiplatform.googleapis.com）。
	regionalBaseURLTemplate = "https://%s-aiplatform.googleapis.com"
	// vertexAPIVersion 对应 genai SDK 使用的 Vertex REST 版本。
	vertexAPIVersion = "v1beta1"
	// vertexDefaultLocation 对应 chat_api / vertex_ai_init 里硬编码的 "global"。
	vertexDefaultLocation = "global"
)

// maxUpstreamBodyBytes 限制非流式响应体的读取上限。
const maxUpstreamBodyBytes = 32 << 20

// upstreamHTTPError 表示上游返回了非 2xx 状态。
type upstreamHTTPError struct {
	StatusCode int
	Body       string
}

// Error 实现 error 接口。
func (e *upstreamHTTPError) Error() string {
	return fmt.Sprintf("upstream status %d: %s", e.StatusCode, e.Body)
}

func (e *upstreamHTTPError) Code() int { return e.StatusCode }

// vertexClient 对应 genai.Client(vertexai=True, credentials/api_key, project, location)。
type vertexClient struct {
	httpClient *http.Client
	release    func()
	baseURL    string
	projectID  string
	location   string
	token      string
	apiKey     string
	express    bool
	obfuscate  bool
	key        poolKey
	credential *Credential
	mu         sync.Mutex
}

// newServiceAccountClient 构造服务账号（Vertex AI）客户端。
func newServiceAccountClient(cfg Config, credential *Credential, token, projectID string) *vertexClient {
	location := vertexDefaultLocation
	baseURL := aiPlatformBaseURL
	if location != "global" {
		baseURL = fmt.Sprintf(regionalBaseURLTemplate, location)
	}
	key := poolKey{
		Kind:     "sa",
		Endpoint: baseURL,
		Identity: credential.identity(),
		Extra:    projectID + "|" + location,
	}
	return &vertexClient{
		baseURL:    baseURL,
		projectID:  projectID,
		location:   location,
		token:      token,
		obfuscate:  cfg.Obfuscation,
		key:        key,
		credential: credential,
	}
}

// newExpressClient 构造 Express 模式客户端（只用 API Key，无项目/区域路径）。
func newExpressClient(cfg Config, apiKey string) *vertexClient {
	baseURL := aiPlatformBaseURL
	key := poolKey{Kind: "express", Endpoint: baseURL, Token: apiKey}
	return &vertexClient{
		baseURL:   baseURL,
		apiKey:    apiKey,
		express:   true,
		obfuscate: cfg.Obfuscation,
		key:       key,
	}
}

// generateContentURL 拼出 generateContent / streamGenerateContent 的完整 URL。
func (c *vertexClient) generateContentURL(model string, stream bool) string {
	var builder strings.Builder
	builder.WriteString(c.baseURL)
	builder.WriteString("/")
	builder.WriteString(vertexAPIVersion)
	if c.express {
		builder.WriteString("/publishers/google/models/")
	} else {
		builder.WriteString("/projects/")
		builder.WriteString(c.projectID)
		builder.WriteString("/locations/")
		builder.WriteString(c.location)
		builder.WriteString("/publishers/google/models/")
	}
	builder.WriteString(url.PathEscape(model))
	if stream {
		builder.WriteString(":streamGenerateContent?alt=sse")
	} else {
		builder.WriteString(":generateContent")
	}
	return builder.String()
}

// requestHeaders 构造出站请求头（含 Express 模式的混淆头）。
func (c *vertexClient) requestHeaders(stream bool) map[string]string {
	headers := stealth.GeminiHeaders(stream)
	if c.express {
		headers["x-goog-api-key"] = c.apiKey
	} else {
		headers["Authorization"] = "Bearer " + c.token
	}
	return headers
}

// refreshToken 刷新服务账号令牌（对应 google-auth 在 401 时的自动重取）。
func (c *vertexClient) refreshToken(ctx context.Context, rejected string) error {
	if c.credential == nil {
		return fmt.Errorf("no credential to refresh")
	}
	token, err := refreshAuthAfter(ctx, c.credential, rejected)
	if err != nil {
		return err
	}
	if token == "" {
		return fmt.Errorf("empty token after refresh")
	}
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return nil
}

// doRequest 发送一次上游请求；服务账号模式遇到 401 时刷新令牌重试一次。
func (c *vertexClient) doRequest(ctx context.Context, target string, body map[string]any, stream bool) (*http.Response, error) {
	var sentToken string
	send := func() (*http.Response, error) {
		// 对应 google-auth 在发请求前自动获取令牌：池内新客户端可能还没有令牌。
		c.mu.Lock()
		needToken := !c.express && c.token == "" && c.credential != nil
		c.mu.Unlock()
		if needToken {
			if err := c.refreshToken(ctx, ""); err != nil {
				return nil, err
			}
		}
		c.mu.Lock()
		headers := c.requestHeaders(stream)
		sentToken = c.token
		c.mu.Unlock()
		observability.RecordUpstreamRequest(ctx, http.MethodPost, target, headers, body)
		req, err := httpx.NewJSONRequest(ctx, http.MethodPost, target, body, headers)
		if err != nil {
			return nil, err
		}
		return httpx.DoWithClient(ctx, c.httpClient, req, 0)
	}

	resp, err := send()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && !c.express && c.credential != nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		resp.Body.Close()
		if refreshErr := c.refreshToken(ctx, sentToken); refreshErr != nil {
			return nil, refreshErr
		}
		return send()
	}
	return resp, nil
}

// generateContent 对应 client.aio.models.generate_content。
func (c *vertexClient) generateContent(ctx context.Context, model string, body map[string]any) (_ map[string]any, err error) {
	ctx, attempt := observability.BeginUpstream(ctx, "Vertex AI", model, c.apiKey, false)
	defer func() { attempt.Finish(ctx, err) }()
	resp, err := c.doRequest(ctx, c.generateContentURL(model, false), body, false)
	if err != nil {
		return nil, err
	}
	observability.RecordHTTPResponseMeta(ctx, resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		payload, _ := httpx.ReadAllLimit(resp, 1<<20)
		observability.RecordHTTPResponseError(ctx, resp, payload)
		return nil, &upstreamHTTPError{StatusCode: resp.StatusCode, Body: truncateText(string(payload), 1024)}
	}
	payload, err := httpx.ReadAllLimit(resp, maxUpstreamBodyBytes)
	if err != nil {
		return nil, err
	}
	parsed, err := core.Unmarshal(payload)
	if err != nil {
		return nil, err
	}
	object := core.AsMap(parsed)
	if object == nil {
		return nil, fmt.Errorf("upstream response is not a JSON object")
	}
	observability.RecordUpstreamResponseBody(ctx, object, false)
	if failure := upstreamerr.FromGooglePayload(object); failure != nil {
		return nil, &upstreamHTTPError{StatusCode: failure.StatusCode, Body: truncateText(string(failure.Body), 1024)}
	}
	attempt.Observe(ctx, object)
	return object, nil
}

// vertexStream 对应 generate_content_stream 的返回迭代器。
type vertexStream struct {
	body    io.ReadCloser
	reader  *httpx.SSEReader
	ctx     context.Context
	attempt *observability.Attempt
}

// Next 返回下一个分块，流结束时返回 io.EOF。
func (s *vertexStream) Next() (map[string]any, error) {
	payload, err := s.reader.Next()
	if err == nil {
		observability.RecordUpstreamResponseBody(s.ctx, payload, true)
		if failure := upstreamerr.FromGooglePayload(payload); failure != nil {
			err = &upstreamHTTPError{StatusCode: failure.StatusCode, Body: truncateText(string(failure.Body), 1024)}
			s.attempt.Finish(s.ctx, err)
			return nil, err
		}
		s.attempt.Observe(s.ctx, payload)
	} else if err != io.EOF {
		s.attempt.Finish(s.ctx, err)
	}
	return payload, err
}

// Close 关闭上游连接。
func (s *vertexStream) Close() error {
	s.attempt.Finish(s.ctx, s.ctx.Err())
	return s.body.Close()
}

// generateContentStream 对应 client.aio.models.generate_content_stream。
func (c *vertexClient) generateContentStream(ctx context.Context, model string, body map[string]any) (_ *vertexStream, err error) {
	ctx, attempt := observability.BeginUpstream(ctx, "Vertex AI", model, c.apiKey, true)
	defer func() {
		if err != nil {
			attempt.Finish(ctx, err)
		}
	}()
	resp, err := c.doRequest(ctx, c.generateContentURL(model, true), body, true)
	if err != nil {
		return nil, err
	}
	observability.RecordHTTPResponseMeta(ctx, resp)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		payload, _ := httpx.ReadAllLimit(resp, 1<<20)
		observability.RecordHTTPResponseError(ctx, resp, payload)
		return nil, &upstreamHTTPError{StatusCode: resp.StatusCode, Body: truncateText(string(payload), 1024)}
	}
	return &vertexStream{body: resp.Body, reader: httpx.NewSSEReader(resp.Body), ctx: ctx, attempt: attempt}, nil
}

// buildGenerateContentRequest 把 genai SDK 的 snake_case config 转成 REST 请求体。
func buildGenerateContentRequest(contents any, genConfig map[string]any) map[string]any {
	body := map[string]any{"contents": contents}
	generationConfig := map[string]any{}
	for key, value := range genConfig {
		if value == nil {
			continue
		}
		switch key {
		case "system_instruction":
			body["systemInstruction"] = normalizeSystemInstruction(value)
		case "tools":
			body["tools"] = normalizeTools(value)
		case "tool_config":
			body["toolConfig"] = normalizeToolConfig(value)
		case "automatic_function_calling":
			// SDK 专用选项（禁用自动执行），REST 不接受。
		case "safety_settings":
			// REST GenerateContentRequest 的 safetySettings 是请求顶层字段
			//（GenerateContentRequestSafetySetting），放进 generationConfig 会被拒。
			body["safetySettings"] = value
		case "thinking_config":
			generationConfig["thinkingConfig"] = normalizeThinkingConfig(value)
		case "response_mime_type":
			generationConfig["responseMimeType"] = value
		case "response_json_schema":
			generationConfig["responseJsonSchema"] = value
		case "max_output_tokens":
			generationConfig["maxOutputTokens"] = value
		case "stop_sequences":
			generationConfig["stopSequences"] = value
		case "top_p":
			generationConfig["topP"] = value
		case "top_k":
			generationConfig["topK"] = value
		case "presence_penalty":
			generationConfig["presencePenalty"] = value
		case "frequency_penalty":
			generationConfig["frequencyPenalty"] = value
		case "candidate_count":
			generationConfig["candidateCount"] = value
		default:
			generationConfig[key] = value
		}
	}
	if len(generationConfig) > 0 {
		body["generationConfig"] = generationConfig
	}
	return body
}

// normalizeSystemInstruction 把 str / list[str] / Content 统一成 Content。
func normalizeSystemInstruction(value any) any {
	switch typed := value.(type) {
	case string:
		return map[string]any{"parts": []any{map[string]any{"text": typed}}}
	case []any:
		parts := make([]any, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				parts = append(parts, map[string]any{"text": text})
				continue
			}
			parts = append(parts, item)
		}
		return map[string]any{"parts": parts}
	}
	return value
}

// normalizeTools 把 Tool 对象统一成 REST 形态。
func normalizeTools(value any) any {
	list, ok := value.([]any)
	if !ok {
		return value
	}
	tools := make([]any, 0, len(list))
	for _, rawTool := range list {
		tool, ok := rawTool.(map[string]any)
		if !ok {
			tools = append(tools, rawTool)
			continue
		}
		if _, ok := tool["google_search"]; ok {
			tools = append(tools, map[string]any{"googleSearch": map[string]any{}})
			continue
		}
		tools = append(tools, tool)
	}
	return tools
}

// normalizeToolConfig 把 function_calling_config 转成 camelCase。
func normalizeToolConfig(value any) any {
	config, ok := value.(map[string]any)
	if !ok {
		return value
	}
	callingConfig := core.AsMap(config["function_calling_config"])
	if callingConfig == nil {
		return value
	}
	normalized := map[string]any{
		"mode": callingConfig["mode"],
	}
	if allowed, ok := callingConfig["allowed_function_names"]; ok && allowed != nil {
		normalized["allowedFunctionNames"] = allowed
	}
	return map[string]any{"functionCallingConfig": normalized}
}

// normalizeThinkingConfig 把 thinking_budget / include_thoughts 转成 camelCase。
func normalizeThinkingConfig(value any) any {
	config, ok := value.(map[string]any)
	if !ok {
		return value
	}
	normalized := map[string]any{}
	for key, item := range config {
		switch key {
		case "thinking_budget":
			normalized["thinkingBudget"] = item
		case "include_thoughts":
			normalized["includeThoughts"] = item
		default:
			normalized[key] = item
		}
	}
	return normalized
}

// truncateText 截断错误文本，避免日志与响应过大。
func truncateText(text string, limit int) string {
	// Python 截断按字符（[:limit]），Go 字节截断可能切断 UTF-8 多字节序列。
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}
