package gemini

// 对应 app/services/gemini.py 的 GeminiClient：上游调用（stream_chat / complete_chat）、
// 模型目录查询（list_available_models / list_native_models）、进程级 AVAILABLE_MODELS，
// 以及与 internal/messages、observability、debug_capture 之间的钩子（本包只定义钩子，由 main 启动时接入）。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/messages"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

// BaseURL 是 Gemini 上游根地址（Python 写死为 https://generativelanguage.googleapis.com），测试可覆盖。
var BaseURL = "https://generativelanguage.googleapis.com"

var searchSupportedPrefixes = []string{"gemini-2", "gemini-3", "gemini-4"}

// ExtraModels 对应 GeminiClient.EXTRA_MODELS：EXTRA_MODELS 环境变量（逗号分隔），进程启动时读取一次。
var ExtraModels = ParseExtraModels(os.Getenv("EXTRA_MODELS"))

// ParseExtraModels 对应 EXTRA_MODELS 的解析：逗号分隔、去空白、丢弃空项。
func ParseExtraModels(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

type modelCatalog struct {
	revision uint64
	loadedAt time.Time
	base     modelCatalogView
	search   modelCatalogView
}

type modelCatalogView struct {
	names []string
	index map[string]struct{}
}

var availableModels atomic.Pointer[modelCatalog]
var modelCatalogRevision atomic.Uint64

func currentModelCatalog(search bool) modelCatalogView {
	catalog := availableModels.Load()
	if catalog == nil {
		return modelCatalogView{}
	}
	if search {
		return catalog.search
	}
	return catalog.base
}

// GetAvailableModels 返回只读的模型目录快照。联网搜索开关立即影响别名。
func GetAvailableModels() []string {
	return AvailableModelNames(config.Get().Search.SearchMode)
}

// AvailableModelNames returns the read-only list for a specific search setting.
func AvailableModelNames(search bool) []string {
	return currentModelCatalog(search).names
}

// HasAvailableModel checks the catalog with the request's search setting.
func HasAvailableModel(model string, search bool) bool {
	_, ok := currentModelCatalog(search).index[model]
	return ok
}

// ModelCatalogNeedsRefresh reports whether discovery is missing or stale.
func ModelCatalogNeedsRefresh(maxAge time.Duration) bool {
	catalog := availableModels.Load()
	return catalog == nil || len(catalog.base.names) == 0 || time.Since(catalog.loadedAt) >= maxAge
}

// SetAvailableModels 发布完整目录，并预先生成两个模式下的视图。
func SetAvailableModels(models []string) {
	publishModelCatalog(buildModelCatalog(modelCatalogRevision.Add(1), models))
}

func buildModelCatalog(revision uint64, models []string) *modelCatalog {
	catalog := &modelCatalog{revision: revision, loadedAt: time.Now()}
	if models != nil {
		catalog.base = modelNamesWithAliases(models, false)
		catalog.search = modelNamesWithAliases(models, true)
	}
	return catalog
}

func publishModelCatalog(catalog *modelCatalog) {
	for {
		current := availableModels.Load()
		if current != nil && catalog.revision <= current.revision {
			return
		}
		if availableModels.CompareAndSwap(current, catalog) {
			return
		}
	}
}

func modelNamesWithAliases(models []string, search bool) modelCatalogView {
	names := make([]string, 0, len(models)+len(ExtraModels))
	index := make(map[string]struct{}, cap(names))
	add := func(name string) {
		if _, exists := index[name]; name != "" && !exists {
			names = append(names, name)
			index[name] = struct{}{}
		}
	}
	for _, name := range models {
		name = normalizeModelName(name)
		add(name)
		if search && hasAnyPrefix(name, searchSupportedPrefixes) && !strings.HasSuffix(name, "-search") {
			add(name + "-search")
		}
	}
	for _, name := range ExtraModels {
		add(normalizeModelName(name))
	}
	return modelCatalogView{names: names, index: index}
}

func normalizeModelName(name string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), "models/"))
}

var ErrEmptyModelCatalog = errors.New("gemini: 上游未返回可用模型（模型目录为空）")

// Client 对应 GeminiClient(api_key)。各方法的 apiKey 参数优先于字段；两者都为空时请求不带密钥。
type Client struct {
	APIKey string
}

// NewClient 返回不带密钥的客户端（密钥随后通过各方法的 apiKey 参数传入）。
func NewClient() *Client { return &Client{} }

// NewClientForKey 对应 GeminiClient(api_key)。
func NewClientForKey(apiKey string) *Client { return &Client{APIKey: apiKey} }

func (c *Client) key(apiKey string) string {
	if apiKey != "" {
		return apiKey
	}
	if c == nil {
		return ""
	}
	return c.APIKey
}

// ---------------------------------------------------------------------------
// 钩子：internal/messages（消息转换 / prefill 回显过滤）
// ---------------------------------------------------------------------------

var (
	// PrepareRequestMessages 对应 utils/request_format.prepare_request_messages，由 internal/messages 实现：
	// gemini 格式返回 (true, nil, nil, "", nil)；OpenAI 格式转换消息并带回 prefill 原文
	// （Python 用 contextvar 传递 echo，Go 用返回值）。err 应为可转成 400 的参数错误。
	PrepareRequestMessages func(ctx context.Context, req *core.Request) (isGemini bool, contents []map[string]any, systemInstruction map[string]any, prefillEcho string, err error)

	// ConvertMessages 对应 convert_openai_messages 的精简形态（不带回 prefill 原文）。
	ConvertMessages func(msgs []map[string]any, useSystemPrompt bool, model string, skipRandomString bool) (contents []map[string]any, systemInstruction map[string]any, err error)

	// ConvertMessagesFull 对应 convert_openai_messages 的完整形态（第三个返回值为 prefill 原文）。
	ConvertMessagesFull func(msgs []map[string]any, useSystemPrompt bool, model string, skipRandomString bool) (contents []map[string]any, systemInstruction map[string]any, prefillEcho string, err error)
)

// ---------------------------------------------------------------------------
// 钩子：app/utils/debug_capture.py 与 observability（request_params / upstream_reporting）
// 未接入（nil）时全部跳过；钩子内部的 panic 不会影响请求（对应 Python 侧的 try/except 保护）。
// ---------------------------------------------------------------------------

// UpstreamAttemptObserver 对应 app/utils/upstream_reporting.py 的 observe_upstream 装饰器。
type UpstreamAttemptObserver interface {
	// Begin 对应 Attempt(...) + report.begin_attempt。返回的 ctx 会贯穿本次上游调用的其余钩子
	// （对应 Python 用 contextvar 标记当前 attempt），返回 nil 时沿用入参 ctx。
	Begin(ctx context.Context, backend, model, key string, streaming bool) (attemptCtx context.Context, attempt any)
	// Observe 对应 report.observe_attempt(record, payload)：流式为每个块，非流式为最终响应。
	Observe(ctx context.Context, attempt any, payload map[string]any)
	// End 对应 attempt.finish(error)。
	End(ctx context.Context, attempt any, err error)
}

var (
	RecordUpstreamRequest      func(ctx context.Context, method, url string, headers map[string]string, body any)
	RecordHTTPResponseMeta     func(ctx context.Context, resp *http.Response)
	RecordHTTPResponseError    func(ctx context.Context, resp *http.Response, body []byte)
	RecordUpstreamResponseBody func(ctx context.Context, body any, isStream bool)

	// ExtractGeminiUpstreamParams 对应 app/utils/request_params.extract_gemini_upstream_params。
	ExtractGeminiUpstreamParams func(data map[string]any, model, apiVersion, thinkingSource string, prefillFixed bool) map[string]any
	// RecordRequestParams 对应 app/utils/upstream_reporting.record_request_params。
	RecordRequestParams func(ctx context.Context, params map[string]any)
	// ObserveUpstream 对应 observe_upstream("AI Studio", streaming=...)。
	ObserveUpstream UpstreamAttemptObserver
)

func safeCall(fn func()) {
	defer func() { _ = recover() }()
	fn()
}

var newPrefillEchoFilter = func(echo string) prefillEchoFilter {
	return messages.NewEchoStreamFilter(echo)
}

func newEchoFilter(prefill string) prefillEchoFilter {
	if prefill == "" {
		return nil
	}
	return newPrefillEchoFilter(prefill)
}

// ---------------------------------------------------------------------------
// 观测辅助
// ---------------------------------------------------------------------------

func beginAttempt(ctx context.Context, req *core.Request, key string, streaming bool) (context.Context, any) {
	if ObserveUpstream == nil {
		return ctx, nil
	}
	defer func() { _ = recover() }()
	attemptCtx, attempt := ObserveUpstream.Begin(ctx, "AI Studio", req.Model, key, streaming)
	if attemptCtx == nil {
		attemptCtx = ctx
	}
	return attemptCtx, attempt
}

func endAttempt(ctx context.Context, attempt any, err error) {
	if ObserveUpstream == nil || attempt == nil {
		return
	}
	defer func() { _ = recover() }()
	ObserveUpstream.End(ctx, attempt, err)
}

func observePayload(ctx context.Context, attempt any, payload map[string]any) {
	if ObserveUpstream == nil || attempt == nil {
		return
	}
	defer func() { _ = recover() }()
	ObserveUpstream.Observe(ctx, attempt, payload)
}

// recordUpstreamRequest 对应 record_upstream_request(method="POST", url=url, headers=headers, body=data)。
func recordUpstreamRequest(ctx context.Context, method, url string, headers map[string]string, body any) {
	if RecordUpstreamRequest != nil {
		safeCall(func() { RecordUpstreamRequest(ctx, method, url, headers, body) })
	}
}

// logUpstreamErrorSummary 对应 _log_upstream_error_summary：非 200 响应时记录脱敏后的上游错误摘要。
func logUpstreamErrorSummary(ctx context.Context, status int, body []byte, keyID, requestType, model string) {
	defer func() { _ = recover() }()

	parsed, _ := core.Unmarshal(body)
	summary := upstreamerr.Summarize(status, core.AsMap(parsed))
	if summary == "" {
		return
	}
	logging.Default.Log(ctx, logging.Warning, fmt.Sprintf("上游错误 (%s, HTTP %d): %s", requestType, status, summary),
		"key", keyID, "request_type", requestType, "model", model, "status_code", status)
}

// wrapReadErr 把响应体读取错误转成 UpstreamError，并保留 httpx.IdleTimedOut 语义（上游读空闲超时 → KindTimeout）。
func wrapReadErr(resp *http.Response, err error) error {
	if resp != nil && httpx.IdleTimedOut(resp) {
		return &upstreamerr.UpstreamError{
			Kind: upstreamerr.KindTimeout,
			Err:  fmt.Errorf("%w: %w", httpx.ErrIdleTimeout, err),
			Op:   "gemini.read",
		}
	}
	return upstreamerr.Wrap(err)
}

func readHTTPError(resp *http.Response) *upstreamerr.UpstreamError {
	body, err := httpx.ReadAllLimit(resp, 1<<20)
	return upstreamerr.FromResponse(resp, body, err)
}

func readChatHTTPError(ctx context.Context, resp *http.Response, key, requestType, model string) *upstreamerr.UpstreamError {
	err := readHTTPError(resp)
	if RecordHTTPResponseError != nil {
		safeCall(func() { RecordHTTPResponseError(ctx, resp, err.Body) })
	}
	logUpstreamErrorSummary(ctx, resp.StatusCode, err.Body, redact.KeyID(key), requestType, model)
	return err
}

// ---------------------------------------------------------------------------
// stream_chat
// ---------------------------------------------------------------------------

// Stream 对应 stream_chat 的异步生成器：Next 逐个返回 SSE JSON 块（已过 debug 记录与 prefill 回显过滤），
// 流结束时补发被扣留的 prefill 前缀尾块（若有）。Close 必须调用（对应生成器关闭时的 finally）。
type Stream struct {
	ctx     context.Context
	resp    *http.Response
	reader  *httpx.SSEReader
	filter  prefillEchoFilter
	attempt any
	done    bool
	err     error
	once    sync.Once
}

// Response 返回上游 HTTP 响应（状态 200）。
func (s *Stream) Response() *http.Response { return s.resp }

// finish 对应生成器的 finally：关闭响应体、记录「流式请求结束」、结束观测 attempt。只执行一次。
func (s *Stream) finish(err error) {
	s.once.Do(func() {
		if s.resp != nil && s.resp.Body != nil {
			_ = s.resp.Body.Close()
		}
		logging.Default.Log(s.ctx, logging.Info, "流式请求结束")
		endAttempt(s.ctx, s.attempt, err)
	})
}

// Next 返回下一个响应块；流结束返回 io.EOF；读取出错返回 *upstreamerr.UpstreamError（错误会粘滞）。
// 跳过 SSE 的 event: / 注释行，只解析 data: 行的 JSON。
func (s *Stream) Next() (*core.GeminiResponse, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.done {
		return nil, io.EOF
	}

	chunk, err := s.reader.Next()
	if err == nil {
		if RecordUpstreamResponseBody != nil {
			safeCall(func() { RecordUpstreamResponseBody(s.ctx, chunk, true) })
		}
		if failure := upstreamerr.FromGooglePayload(chunk); failure != nil {
			if s.resp != nil {
				failure.RetryAfter = s.resp.Header.Get("Retry-After")
			}
			err = failure
		}
	} else if !errors.Is(err, io.EOF) {
		err = wrapReadErr(s.resp, err)
	}
	if err != nil {
		s.done = true
		if !errors.Is(err, io.EOF) {
			s.err = err
		}
		if s.filter != nil && s.ctx.Err() == nil {
			if tail := messages.BuildTailChunk(s.filter.FinalizeGemini()); tail != nil {
				observePayload(s.ctx, s.attempt, tail)
				s.finish(s.err)
				return core.WrapGemini(tail), nil
			}
		}
		s.finish(s.err)
		return nil, err
	}

	if s.filter != nil {
		s.filter.FilterGeminiChunk(chunk)
	}
	observePayload(s.ctx, s.attempt, chunk)
	return core.WrapGemini(chunk), nil
}

// Close 提前终止流（客户端断开等）：关闭响应体并执行 finally 逻辑；可重复调用。
func (s *Stream) Close() error {
	s.done = true
	s.finish(nil)
	return nil
}

// StreamChat 对应 stream_chat：POST {api_version}/models/{model}:streamGenerateContent?alt=sse。
// 状态码不是 200 时在返回流之前就返回 *upstreamerr.UpstreamError（StatusCode + Body）；
// 网络错误返回 upstreamerr.Wrap(err)。空闲读超时为 httpx.ReadTimeout（对应 Python READ_TIMEOUT=300）。
func (c *Client) StreamChat(ctx context.Context, req *core.Request, apiKey string) (*Stream, error) {
	if req == nil {
		return nil, errors.New("gemini: req 为空")
	}
	key := c.key(apiKey)
	logging.Default.Log(ctx, logging.Info, "流式请求开始", "key", redact.KeyID(key), "request_type", "stream", "model", req.Model)

	attemptCtx, attempt := beginAttempt(ctx, req, key, true)
	s := &Stream{ctx: attemptCtx, attempt: attempt}

	built, err := c.build(attemptCtx, req, apiKey, true)
	if err != nil {
		endAttempt(attemptCtx, s.attempt, err)
		return nil, err
	}

	// PrefillEchoStreamFilter(get_current_prefill_echo() if PREFILL_FIX_STRIP_ECHO else "")
	echo := ""
	if config.CurrentGenerationSettings(attemptCtx).Settings.PrefillFixStripEcho {
		echo = built.PrefillEcho
	}
	s.filter = newEchoFilter(echo)

	recordUpstreamRequest(attemptCtx, http.MethodPost, built.URL, built.Headers, built.Body)

	httpReq, err := httpx.NewJSONRequest(attemptCtx, http.MethodPost, built.URL, built.Body, built.Headers)
	if err != nil {
		err = upstreamerr.Wrap(err)
		endAttempt(attemptCtx, s.attempt, err)
		return nil, err
	}
	resp, err := httpx.Do(attemptCtx, httpReq, httpx.ReadTimeout)
	if err != nil {
		err = upstreamerr.Wrap(err)
		endAttempt(attemptCtx, s.attempt, err)
		return nil, err
	}
	if RecordHTTPResponseMeta != nil {
		safeCall(func() { RecordHTTPResponseMeta(attemptCtx, resp) })
	}
	if resp.StatusCode != 200 {
		uerr := readChatHTTPError(attemptCtx, resp, key, "stream", req.Model)
		s.finish(uerr) // finally: 记录「流式请求结束」
		return nil, uerr
	}

	s.resp = resp
	s.reader = httpx.NewSSEReader(resp.Body)
	return s, nil
}

// ---------------------------------------------------------------------------
// complete_chat
// ---------------------------------------------------------------------------

// CompleteChat 对应 complete_chat：POST {api_version}/models/{model}:generateContent。
// 非 2xx → *upstreamerr.UpstreamError（StatusCode + Body），并记录上游错误摘要；
// 网络错误 → upstreamerr.Wrap(err)。
func (c *Client) CompleteChat(ctx context.Context, req *core.Request, apiKey string) (*core.GeminiResponse, error) {
	if req == nil {
		return nil, errors.New("gemini: req 为空")
	}
	key := c.key(apiKey)
	attemptCtx, attempt := beginAttempt(ctx, req, key, false)

	result, err := c.completeChat(attemptCtx, req, key, attempt)
	if err != nil {
		endAttempt(attemptCtx, attempt, err)
		return nil, err
	}
	observePayload(attemptCtx, attempt, result.Data)
	endAttempt(attemptCtx, attempt, nil)
	return result, nil
}

func (c *Client) completeChat(ctx context.Context, req *core.Request, key string, attempt any) (*core.GeminiResponse, error) {
	built, err := c.build(ctx, req, key, false)
	if err != nil {
		return nil, err
	}

	recordUpstreamRequest(ctx, http.MethodPost, built.URL, built.Headers, built.Body)

	httpReq, err := httpx.NewJSONRequest(ctx, http.MethodPost, built.URL, built.Body, built.Headers)
	if err != nil {
		return nil, upstreamerr.Wrap(err)
	}
	resp, err := httpx.Do(ctx, httpReq, httpx.ReadTimeout)
	if err != nil {
		return nil, upstreamerr.Wrap(err)
	}
	if RecordHTTPResponseMeta != nil {
		safeCall(func() { RecordHTTPResponseMeta(ctx, resp) })
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readChatHTTPError(ctx, resp, key, "non-stream", req.Model)
	}
	body, err := httpx.ReadAll(resp)
	if err != nil {
		return nil, wrapReadErr(resp, err)
	}

	decoded, err := core.Unmarshal(body)
	if err != nil {
		return nil, fmt.Errorf("gemini: 上游 generateContent 响应不是合法 JSON: %w", err)
	}
	payload := core.AsMap(decoded)
	if payload == nil {
		return nil, errors.New("gemini: 上游 generateContent 响应不是 JSON 对象")
	}
	if RecordUpstreamResponseBody != nil {
		safeCall(func() { RecordUpstreamResponseBody(ctx, payload, false) })
	}
	if failure := upstreamerr.FromGooglePayload(payload); failure != nil {
		failure.RetryAfter = resp.Header.Get("Retry-After")
		return nil, failure
	}
	if config.CurrentGenerationSettings(ctx).Settings.PrefillFixStripEcho {
		if filter := newEchoFilter(built.PrefillEcho); filter != nil {
			filter.FilterCompleteResponse(payload)
		}
	}
	result := core.WrapGemini(payload)
	result.WireBytes = len(body)
	return result, nil
}

// ConvertMessages 对应 GeminiClient.convert_messages：OpenAI 消息 → (contents, system_instruction)。
// 实际转换由 internal/messages 通过钩子提供；model 为空时传 req 的模型名由调用方决定。
func (c *Client) ConvertMessages(messages []map[string]any, useSystemPrompt bool, model string, skipRandomString bool) (contents []map[string]any, systemInstruction map[string]any, err error) {
	switch {
	case ConvertMessagesFull != nil:
		contents, systemInstruction, _, err = ConvertMessagesFull(messages, useSystemPrompt, model, skipRandomString)
	case ConvertMessages != nil:
		contents, systemInstruction, err = ConvertMessages(messages, useSystemPrompt, model, skipRandomString)
	default:
		return nil, nil, errors.New("gemini: 消息转换钩子未接入（gemini.ConvertMessages 为空）")
	}
	if err != nil {
		return nil, nil, invalidMessagesError(err)
	}
	return contents, systemInstruction, nil
}

// ---------------------------------------------------------------------------
// 模型目录
// ---------------------------------------------------------------------------

// ListNativeModels returns one upstream page. Only the pagination parameters
// are forwarded. The gateway's access password stays at the HTTP entry point.
func (c *Client) ListNativeModels(ctx context.Context, apiKey, pageSize, pageToken string) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	target := strings.TrimRight(BaseURL, "/") + "/v1beta/models"
	query := url.Values{}
	if pageSize != "" {
		query.Set("pageSize", pageSize)
	}
	if pageToken != "" {
		query.Set("pageToken", pageToken)
	}
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	headers := stealth.KeyProbeHeaders()
	headers["x-goog-api-key"] = c.key(apiKey)
	req, err := httpx.NewJSONRequest(ctx, http.MethodGet, target, nil, headers)
	if err != nil {
		return nil, upstreamerr.Wrap(err)
	}
	resp, err := httpx.Do(ctx, req, 60*time.Second)
	if err != nil {
		return nil, upstreamerr.Wrap(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, readHTTPError(resp)
	}
	body, err := httpx.ReadAllLimit(resp, 4<<20)
	if err != nil {
		return nil, wrapReadErr(resp, err)
	}
	decoded, err := core.Unmarshal(body)
	if err != nil {
		return nil, fmt.Errorf("gemini: 上游 models 响应不是合法 JSON: %w", err)
	}
	data := core.AsMap(decoded)
	if data == nil {
		return nil, errors.New("gemini: 上游 models 响应不是 JSON 对象")
	}
	if failure := upstreamerr.FromGooglePayload(data); failure != nil {
		failure.RetryAfter = resp.Header.Get("Retry-After")
		return nil, failure
	}
	return data, nil
}

// RefreshModels fetches the complete catalog and only publishes it once the
// last page arrives. A failed refresh leaves the previous catalog available.
func (c *Client) RefreshModels(ctx context.Context, apiKey string) error {
	revision := modelCatalogRevision.Add(1)
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	pageToken := ""
	seenTokens := make(map[string]bool)
	models := []string{}
	for range 100 {
		data, err := c.ListNativeModels(ctx, apiKey, "", pageToken)
		if err != nil {
			return err
		}
		rawModels := data["models"]
		items, ok := rawModels.([]any)
		if rawModels != nil && !ok {
			return errors.New("gemini: 上游 models 字段不是列表")
		}
		for _, item := range items {
			if name := core.GetString(core.AsMap(item), "name"); name != "" {
				models = append(models, name)
			}
		}
		token := data["nextPageToken"]
		pageToken, ok = token.(string)
		if token != nil && !ok {
			return errors.New("gemini: 上游模型分页令牌不是字符串")
		}
		if pageToken == "" {
			if err := ctx.Err(); err != nil {
				return err
			}
			catalog := buildModelCatalog(revision, models)
			if len(catalog.base.names) == 0 {
				return ErrEmptyModelCatalog
			}
			publishModelCatalog(catalog)
			return nil
		}
		if seenTokens[pageToken] {
			return errors.New("gemini: 模型分页令牌重复")
		}
		seenTokens[pageToken] = true
	}
	return errors.New("gemini: 模型目录超过分页上限")
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
