package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/active"
	"lajdnsma-go/internal/cache"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/protocol/openai"
	"lajdnsma-go/internal/ratelimit"
	"lajdnsma-go/internal/retry"
	"lajdnsma-go/internal/stats"
)

// waitForExistingTaskTimeout 对应 request_helpers.wait_for_existing_task(timeout=240.0)。
const waitForExistingTaskTimeout = 240 * time.Second

// Runtime 取代 route_runtime 的模块级全局变量（对应 init_router 的入参）。
type Runtime struct {
	Keys            *keypool.Pool
	Cache           *cache.Manager
	Active          *active.Manager
	AvailableModels func() []string
	Safety          []config.SafetySetting
	SafetyG2        []config.SafetySetting

	limiter *ratelimit.Limiter

	mu    sync.Mutex
	tasks map[string]*processingTask
}

// NewRuntime 对应 init_router(keys, cache, active, models)：models 为可用模型列表的读取函数。
func NewRuntime(keys *keypool.Pool, cacheMgr *cache.Manager, activeMgr *active.Manager, models func() []string) *Runtime {
	standard, g2 := config.SafetySettings()
	return &Runtime{
		Keys:            keys,
		Cache:           cacheMgr,
		Active:          activeMgr,
		AvailableModels: models,
		Safety:          standard,
		SafetyG2:        g2,
		limiter:         ratelimit.New(),
		tasks:           map[string]*processingTask{},
	}
}

// VerifyUserAgent 对应 verify_user_agent：白名单为空直接放行，否则按 fnmatchcase 匹配（403 "Not allowed client"）。
// 返回 bool 以便 HTTP 层直接判断；需要错误对象时用 CheckUserAgent。
func (rt *Runtime) VerifyUserAgent(r *http.Request) bool {
	return rt.CheckUserAgent(r) == nil
}

// CheckUserAgent 是 verify_user_agent 的错误版本：不通过时返回 *HTTPError{403, "Not allowed client"}。
func (rt *Runtime) CheckUserAgent(r *http.Request) error {
	patterns := config.Get().WhitelistUserAgent
	if len(patterns) == 0 {
		return nil
	}
	userAgent := ""
	if r != nil {
		userAgent = strings.ToLower(r.Header.Get("User-Agent"))
	}
	for _, pattern := range patterns {
		if fnmatchCase(userAgent, pattern) {
			return nil
		}
	}
	return newHTTPError(http.StatusForbidden, "Not allowed client")
}

// GetCache 对应 get_cache：命中时返回响应（流式为 *ChatResult，非流式为 JSON 对象）。
// 没有 ctx 参数（对外 API 固定），内部使用 getCache 以便日志带上 request_id。
func (rt *Runtime) GetCache(cacheKey string, isStream, isGemini, includeReasoning bool) (any, bool) {
	result, ok := rt.getCache(context.Background(), cacheKey, isStream, isGemini, includeReasoning)
	if !ok {
		return nil, false
	}
	if result.Stream != nil {
		return result, true
	}
	parsed, err := core.Unmarshal(result.Body)
	if err != nil {
		return result, true
	}
	return parsed, true
}

// getCache 是 get_cache 的 ctx 版本：命中缓存后按请求格式组装响应。
func (rt *Runtime) getCache(ctx context.Context, cacheKey string, isStream, isGemini, includeReasoning bool) (*ChatResult, bool) {
	if rt.Cache == nil {
		return nil, false
	}
	cached, hit := rt.Cache.GetAndRemove(cacheKey)
	if !hit || cached == nil {
		return nil, false
	}
	response, ok := cached.(*core.GeminiResponse)
	if !ok || response == nil {
		return nil, false
	}
	requestType := "non-stream"
	if isStream {
		requestType = "stream"
	}
	logging.Infof(ctx, fmt.Sprintf("缓存命中: %s...", cacheKeyPrefix(cacheKey)),
		"request_type", requestType, "model", response.Model(), "cache_hit", true)
	if isGemini && isStream {
		payload := openai.EnsureGeminiTimingFields(response.Data)
		return &ChatResult{StatusCode: 200, ContentType: "text/event-stream", Stream: newStringStream(core.SSEData(payload))}, true
	}
	if isGemini {
		return jsonResult(200, openai.EnsureGeminiTimingFields(response.Data)), true
	}
	converted := openai.FromGeminiWithOptions(ctx, response, response.Model(), openai.ConvertOptions{
		Stream:           isStream,
		IncludeReasoning: boolPtr(includeReasoning),
	})
	// 注意：Python 此处把 dict 直接 f-string 拼接（`f"{chunk}{sse_done()}"`），
	// 缓存命中时会写出 Python dict repr；Go 侧按设计意图写出合法 SSE 分片。
	if isStream {
		return &ChatResult{StatusCode: 200, ContentType: "text/event-stream", Stream: newStringStream(core.SSEData(converted) + core.SSEDone())}, true
	}
	return jsonResult(200, openai.ApplyChatCompletionResponseModel(converted)), true
}

// ---- 可用模型 / 安全设置 ----

func (rt *Runtime) models() []string {
	if rt.AvailableModels != nil {
		return rt.AvailableModels()
	}
	return gemini.GetAvailableModels()
}

// safetySettings 返回 (standard, g2) 安全设置；未注入时回退到 config 的默认值。
func (rt *Runtime) safetySettings() ([]config.SafetySetting, []config.SafetySetting) {
	standard, g2 := rt.Safety, rt.SafetyG2
	if standard == nil && g2 == nil {
		return config.SafetySettings()
	}
	return standard, g2
}

// ---- 进行中任务（对应 active_requests_manager + asyncio.Task） ----

// processingTask 对应 create_processing_task 返回的 asyncio.Task：
// done 关闭表示处理结束，result/err 保存结果。
type processingTask struct {
	key    string
	cancel context.CancelFunc
	done   chan struct{}
	result *ChatResult
	err    error
	handle *active.Task
}

func (t *processingTask) finished() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// createProcessingTask 对应 create_processing_task：按请求类型选择流式 / 保活 / 非流式处理。
func (rt *Runtime) createProcessingTask(ctx context.Context, req *core.Request, isGemini bool, cacheKey string) *processingTask {
	taskCtx, cancel := context.WithCancel(ctx)
	task := &processingTask{key: cacheKey, cancel: cancel, done: make(chan struct{})}
	task.handle = active.NewTask(cancel, task.done)
	go func() {
		var result *ChatResult
		var err error
		switch {
		case req.Stream:
			result, err = rt.processStreamRequest(taskCtx, req, cacheKey)
		case config.Get().NonstreamKeepaliveEnabled:
			result, err = rt.processNonstreamWithKeepaliveStream(taskCtx, req, cacheKey, isGemini)
		default:
			result, err = rt.processNonstreamRequest(taskCtx, req, cacheKey, isGemini)
		}
		task.result, task.err = result, err
		close(task.done)
	}()
	return task
}

// registerActive 对应 active_requests_manager.add(pool_key, task)。
func (rt *Runtime) registerActive(poolKey string, task *processingTask) {
	if poolKey == "" || config.Get().PublicMode || rt.Active == nil {
		return
	}
	rt.Active.Add(poolKey, task.handle)
	rt.mu.Lock()
	rt.tasks[poolKey] = task
	rt.mu.Unlock()
}

// removeActive 对应 active_requests_manager.remove(pool_key, expected=task)。
func (rt *Runtime) removeActive(poolKey string, task *processingTask) {
	if poolKey == "" || config.Get().PublicMode || rt.Active == nil {
		return
	}
	rt.Active.Remove(poolKey, task.handle)
	rt.mu.Lock()
	if current, ok := rt.tasks[poolKey]; ok && current == task {
		delete(rt.tasks, poolKey)
	}
	rt.mu.Unlock()
}

func (rt *Runtime) lookupActive(poolKey string) *processingTask {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.tasks[poolKey]
}

// reuseOrWaitActive 对应 chat_orchestrator 的合流分支 + wait_for_existing_task。
// 返回 (结果, true) 表示直接复用已有任务的结果。
func (rt *Runtime) reuseOrWaitActive(ctx context.Context, poolKey string, req *core.Request) (*ChatResult, bool) {
	existing := rt.lookupActive(poolKey)
	if existing == nil {
		return nil, false
	}
	if existing.finished() {
		// 对应 `if not active_task or active_task.done(): return None`
		rt.removeActive(poolKey, existing)
		return nil, false
	}
	logging.Infof(ctx, "发现相同请求的进行中任务",
		"request_type", "non-stream", "model", req.Model, "coalesced", true)
	timer := time.NewTimer(waitForExistingTaskTimeout)
	defer timer.Stop()
	select {
	case <-existing.done:
		if existing.err == nil && existing.result != nil {
			return existing.result, true
		}
		if existing.err != nil {
			logging.Warnf(ctx, fmt.Sprintf("等待的已有任务失败，改为独立处理: %s (%v)", poolKey, existing.err),
				"request_type", "non-stream", "model", req.Model)
		}
		rt.removeActive(poolKey, existing)
		return nil, false
	case <-timer.C:
		logging.Warnf(ctx, fmt.Sprintf("等待已有任务超时: %s", poolKey), "request_type", "non-stream", "model", req.Model)
		return nil, false
	case <-ctx.Done():
		return nil, false
	}
}

// awaitTask 对应 `return await process_task`：等待处理结束并处理异常/兜底缓存。
func (rt *Runtime) awaitTask(ctx context.Context, task *processingTask, poolKey, cacheKey string, req *core.Request, isGemini bool) (*ChatResult, error) {
	defer rt.removeActive(poolKey, task)
	select {
	case <-task.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if task.err == nil && task.result != nil {
		return task.result, nil
	}
	if task.err != nil {
		var httpErr *HTTPError
		if errors.As(task.err, &httpErr) {
			return nil, httpErr
		}
	}
	includeReasoning := openai.IncludeReasoningForRequest(req.OpenAI)
	if cached, ok := rt.getCache(ctx, cacheKey, req.Stream, isGemini, includeReasoning); ok {
		return cached, nil
	}
	logging.Errorf(ctx, "上游服务请求失败")
	return nil, newHTTPError(http.StatusInternalServerError, "Upstream service error. Please retry later.")
}

// handleUpstreamError 对应 handle_gemini_error（统一走 keypool / upstreamerr）。
func (rt *Runtime) handleUpstreamError(ctx context.Context, err error, apiKey string) string {
	if rt.Keys != nil {
		return rt.Keys.HandleUpstreamError(ctx, err, apiKey)
	}
	return upstreamerrSummary(err)
}

// cacheStore 返回可安全传给 openai.FinalizeGeminiResponse 的缓存接口（nil 管理器用空实现）。
func (rt *Runtime) cacheStore() openai.CacheStore {
	if rt.Cache == nil {
		return nilCacheStore{}
	}
	return rt.Cache
}

type nilCacheStore struct{}

func (nilCacheStore) Store(string, any) {}

// recordStats 对应 update_api_call_stats 的写入侧。
func recordStats(apiKey, model string, tokens int64) {
	stats.Default.Update(apiKey, model, tokens)
}

// clientHost 对应 _client_host：取客户端 IP。
func clientHost(r *http.Request) string {
	if r == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// protectFromAbuse 对应 protect_from_abuse：超过限额返回 429（detail 为 {"message": ...}）。
func (rt *Runtime) protectFromAbuse(httpReq *http.Request) *ChatResult {
	if rt.limiter == nil || httpReq == nil {
		return nil
	}
	settings := config.Get()
	path := ""
	if httpReq.URL != nil {
		path = httpReq.URL.Path
	}
	err := rt.limiter.Check(clientHost(httpReq), path, settings.MaxRequestsPerMinute, settings.MaxRequestsPerDayPerIP)
	if err == nil {
		return nil
	}
	return jsonResult(http.StatusTooManyRequests, map[string]any{"detail": map[string]any{"message": err.Error()}})
}

// emptyLimitResult 把 retry 的 (status, content-type, body) 转成 ChatResult。
func emptyLimitResult(status int, contentType string, body []byte) *ChatResult {
	return jsonBodyResult(status, contentType, body)
}

// allKeysFailedResult 对应 build_all_keys_failed_response。
func allKeysFailedResult(isGemini bool, model string, stream bool) *ChatResult {
	status, contentType, body := retry.BuildAllKeysFailedResponse(isGemini, model, stream)
	return jsonBodyResult(status, contentType, body)
}

// logAllKeysFailed 对应 log_all_keys_failed。
func logAllKeysFailed(ctx context.Context, requestType, model, key string) {
	retry.LogAllKeysFailed(ctx, requestType, model, key)
}

// upstreamerrSummary 在 keypool 缺失时兜底（只用于测试装配）。
func upstreamerrSummary(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
