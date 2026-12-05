# internal/orchestrator —— 编排层移植说明

本包是 Python 侧 `app/api/*` 编排代码的 1:1 移植：负责「请求 → 缓存 / 合流 → 密钥轮换 → 上游调用 →
流式或非流式响应组装」的全部控制流。HTTP 层（`internal/handlers`）只做参数解析与响应写出。

## Python → Go 文件映射

| Python | Go | 说明 |
| --- | --- | --- |
| `app/api/route_runtime.py` | `runtime.go` | `init_router` 的全局变量改为 `Runtime` 字段；`verify_user_agent`、`get_cache`、`init_router` |
| `app/api/chat_orchestrator.py` | `chat.go` + `runtime.go` | `handle_aistudio_chat_completion`；进行中任务注册 / 合流 / 等待在 `runtime.go` |
| `app/api/orchestration_helpers.py` | `chat.go` | 路由入口的公共前置（格式校验、限流、缓存键、模型校验、缓存读取、合流判定、任务创建） |
| `app/api/request_helpers.py` | `chat.go` + `runtime.go` | `ensure_model_available`、`wait_for_existing_task`（240s）、`build_request_cache_key` |
| `app/utils/cache.py::generate_cache_key` | `cachekey.go` | 逐字段哈希（协议 / 模型 / 生成参数 / tools / 系统指令 / 消息窗口） |
| `app/api/nonstream_handlers.py` | `nonstream.go` | 非流式请求循环、保活流生成器 |
| `app/api/nonstream_batch_runner.py` | `nonstream.go` | 并发批次、`wait_any`、超时 / 取消、成功即取消其余任务 |
| `app/api/nonstream_completion.py` | `nonstream.go` | `run_single_nonstream_call` |
| `app/api/nonstream_status_handlers.py` | `nonstream.go` | `handle_nonstream_task_status`（success / empty / error / cancelled） |
| `app/api/stream_handlers.py` | `stream.go` | `process_stream_request`、`stream_response_generator`、两个流式生成器入口 |
| `app/api/native_stream_handlers.py` | `native_stream.go` | 原生流式（单密钥、不调并发、finish marker 校验、中途失败 error 分片） |
| `app/api/fake_stream_handlers.py` | `fake_stream.go` | `handle_fake_streaming`（复用非流式单次调用，`request_type="fake-stream"`） |
| `app/api/fake_stream_batch_runner.py` | `fake_stream.go` | 保活分片 + 首个成功即返回 |
| `app/api/retry_engine.py` | `internal/retry`（复用） | `RetryLoopState` 已由 `retry.LoopState` 提供，本包只负责装配参数 |
| `app/utils/retry_state.py` | `internal/retry`（复用） | 同上 |
| `app/api/model_handlers.py` | `models.go` | `filter_model_names`、`build_aistudio_model_list`、`build_claude_model_list` |
| `app/api/protocol_routes.py` | `protocol.go` | 入口签名（路由注册在 `internal/handlers` / `internal/web`） |
| `app/api/protocol_handlers.py` | `protocol.go` | `_handle_protocol_request`、`_adapt_json_response`、`_adapt_json_keepalive`、`_map_to_available_model` |
| `app/api/protocol_adapters.py` | `protocol.go` | 直接调用 `internal/protocol/{responses,anthropic,openai}` 的转换器 |
| `app/api/vertex_request_adapter.py` | `chat.go` | `VertexRequestBuilder` 钩子（Go 侧无 `internal/vertex` 聊天后端） |
| `app/utils/response_loop_helpers.py` | `util.go` | 逐字日志文案（`请求开始，使用密钥：…`、`空响应次数: n/m`、`密钥轮换失败：所有可用密钥均已尝试` 等） |
| `app/utils/sse.py` | `internal/core`（复用） | `SSEData / SSEText / SSEDone / SSEEvent` |

## 导出的公共 API

```go
type Runtime struct {
    Keys *keypool.Pool
    Cache *cache.Manager
    Active *active.Manager
    AvailableModels func() []string
    Safety, SafetyG2 []config.SafetySetting
}
func NewRuntime(keys, cacheMgr, activeMgr, models) *Runtime

// User-Agent 白名单（对应 verify_user_agent）
func (rt *Runtime) VerifyUserAgent(r *http.Request) bool     // 直接给 HTTP 层用
func (rt *Runtime) CheckUserAgent(r *http.Request) error      // 错误版：*HTTPError{403, "Not allowed client"}

// 缓存（对应 get_cache）
func (rt *Runtime) GetCache(cacheKey string, isStream, isGemini, includeReasoning bool) (any, bool)

// 聊天入口
type ChatResult struct { StatusCode int; ContentType string; Body []byte; Stream io.ReadCloser }
func (rt *Runtime) HandleAistudioChat(ctx, req *core.Request, httpReq *http.Request) (*ChatResult, error)
func (rt *Runtime) HandleVertexChat(ctx, req *core.Request, httpReq *http.Request) (*ChatResult, error)

// 协议入口
func (rt *Runtime) HandleResponsesRequest(ctx, payload map[string]any, httpReq *http.Request) (*ChatResult, error)
func (rt *Runtime) HandleClaudeMessagesRequest(ctx, payload map[string]any, httpReq *http.Request) (*ChatResult, error)

// 模型列表
func BuildAistudioModelList(available, whitelist, blocked []string) map[string]any
func BuildClaudeModelList(available, whitelist, blocked []string, aliases map[string]any, defaultModel string) map[string]any
```

`ChatResult` 与 `internal/handlers.Result` 字段一一对应（`StatusCode / ContentType / Body / Stream`），
cmd 层只需做类型转换即可；本包不导入 `internal/handlers`，避免循环依赖。

错误约定：所有 Python 侧 `HTTPException` 路径都以 `ChatResult`（`{"detail": …}` 或协议错误体）返回，
`error` 只用于真正的内部故障（如 `ctx` 取消）。`*HTTPError` 是内部类型，`Handle*` 不会把它透出。

## 启动时必须完成的接线

1. **`NewRuntime`**：`keys`（`keypool.New()`）、`cache`（`cache.NewManager(settings.CacheExpiryTime, …)`）、
   `active`（`active.NewManager()`）、`models`（返回可用模型列表的函数，通常包 `gemini.GetAvailableModels`）。
   `Safety` / `SafetyG2` 由 `config.SafetySettings()` 填充（`NewRuntime` 已自动完成，可覆盖）。
2. **消息转换钩子**（否则 `gemini` 客户端拒绝 OpenAI 格式请求，报
   `gemini: 消息转换钩子未接入（gemini.PrepareRequestMessages / gemini.ConvertMessages 为空）`）：
   ```go
   gemini.PrepareRequestMessages = messages.PrepareRequestMessagesCtx
   gemini.ConvertMessages = messages.ConvertOpenAIMessages
   ```
3. **Vertex 后端**（可选，`ENABLE_VERTEX=true` 时必须）：
   ```go
   orchestrator.VertexRequestBuilder = func(req *core.ChatCompletionRequest) *core.Request { … }
   orchestrator.VertexHandler = func(ctx context.Context, r *http.Request, req *core.Request) (*orchestrator.ChatResult, error) { … }
   ```
   未注入时 `HandleVertexChat` 返回 500 `{"detail": "Vertex AI backend is not configured"}`。
4. **日志 / 观测**：`ctx` 需已通过 `observability.WithReport(ctx, report)` 挂上请求报告，日志才会带 request_id。
   路由字段由本包调用 `observability.RouteRequest(ctx, "AI Studio"|"Vertex AI", req)` 写入。
5. **协议路由**：`/v1/responses`、`/v1/messages` 等由 `internal/handlers` 注册，调用本包的两个 `Handle*Request`。

## 与 Python 的已知差异（均为 Go 侧结构差异，非行为差异）

- **流式实现**：Python 用 `async generator + StreamingResponse`，Go 用 `io.Pipe` + goroutine；
  `ChatResult.Stream.Close()` 会取消上游请求（等价于客户端断连时 Starlette 关闭生成器）。
- **假流式分片**：Python 的 `_fake_stream_keepalive_chunk` 返回 **dict**，Starlette 无法直接写出
  （`TypeError: sequence item 0: expected str instance, dict found`）；Go 侧按设计意图用 `sse_data(dict)` 输出。
  这是唯一有意的行为修正，注释已在 `fake_stream.go` 标明。
- **`VerifyUserAgent`**：任务书要求返回 `error`，但 `internal/handlers.Runtime` 需要 `bool`；本包同时提供
  `VerifyUserAgent(r) bool`（HTTP 层用）与 `CheckUserAgent(r) error`（错误版）。
- **`get_cache` 的 `includeReasoning`**：Go 的 `openai.ConvertOptions.IncludeReasoning` 是 `*bool`，本包传指针以区分
  「未指定」与「false」。
- **缓存键**：`cache.Hasher` 的分隔格式与 Python `hashlib` 不同（不含 `\0`），因此 Go 与 Python 的缓存**不互通**；
  只要进程内自洽即可（Python 侧缓存本来也是进程内 LRU）。
- **缓存命中的 OpenAI 流式响应**：Python 的 `get_cache` 写成 `f"{chunk}{sse_done()}"`，而 `chunk` 是 dict，
  于是缓存命中时会输出 Python dict 的 repr（`{'id': ...}data: [DONE]`）——客户端无法解析。Go 侧按设计意图
  输出合法 SSE（`sse_data(chunk) + sse_done()`），见 `runtime.go` 的 `getCache` 注释。
- **`max_completion_tokens`**：Go 的 `ChatCompletionRequest` 把它并入 `MaxTokens`，缓存键统一以 `max_tokens`
  作为字段名（Python 会按实际字段名区分）。

## 测试

`internal/orchestrator/orchestrator_test.go`（27 个用例，全部离线）：

- 缓存键：稳定性、模型 / 消息 / 温度 / 协议敏感性、`last_n_messages` 窗口（系统指令在窗口外走 `instruction` 分支）、
  Gemini `payload.contents` 分支、两种格式各自使用 `CACHE_EXPIRY_TIME` / `MAX_CACHE_ENTRIES` 的怪癖。
- `fnmatchcase`（`*`、`?`、`[...]`、`[!...]`）与 `verify_user_agent`（白名单为空放行、UA 小写化、403 文案）。
- 模型列表：白名单 / 黑名单、Claude 别名优先与通配忽略、默认模型回退、空列表 `first_id/last_id = null`。
- 假流式：保活分片形态（`delta: {}`，与 Python `if content:` 一致）、SSE 帧格式、抖动区间。
- 批次记账：`remove_completed_tasks`、成功即取消其余、空响应累加、超时返回 `pending`、`serialize_json`。
- 错误体：`bodyHasError`、`_error_status`（`code` 优先，`rate_limit_error → 429`，否则 502）、错误消息提取。
- 协议适配：Claude 非流式用 `*core.GeminiResponse` 转换、Claude/Responses 错误体、`{"detail": …}` 形状。
- 端到端（`httptest` + `gemini.BaseURL` 覆盖）：非流式 200 + `choices`、未知模型 400 `无效的模型`、
  Gemini 缺 `payload` 400、流式 SSE 以 `data: [DONE]` 结尾。

运行：

```bash
export PATH=$PATH:/usr/local/go/bin
cd lajdnsma-go && gofmt -w internal/orchestrator && go build ./internal/orchestrator/ \
  && go vet ./internal/orchestrator/ && go test ./internal/orchestrator/
```
