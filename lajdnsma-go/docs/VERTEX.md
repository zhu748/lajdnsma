# Vertex 后端（internal/vertex）

`internal/vertex` 是 Python `app/vertex/` 包的 1:1 Go 移植：在 `settings.ENABLE_VERTEX`
（或 `ENABLE_VERTEX_EXPRESS` + `VERTEX_EXPRESS_API_KEY`）打开时，请求改用 Google 服务账号
（或 Express API Key）重新签名并转发到 Vertex AI 端点，而不是 AI Studio 端点。

约束：零第三方依赖；JWT 断言用 `crypto/rsa` + `crypto/x509` + `encoding/pem` 手写；
所有出站 HTTP 都经过 `internal/httpx`（带 ctx）；中文日志与错误文本与 Python 逐字一致。

## 文件映射

| Python (`app/vertex/`) | Go (`internal/vertex/`) | 说明 |
| --- | --- | --- |
| `api_helpers.py` (569) | `api_helpers.go` | 错误响应、`generationConfig`、伪流式引擎、`execute_gemini_call`、真流 |
| `auth.py` | `auth.go` | API Key 校验（`validate_api_key`）、RS256 JWT 断言、token 缓存（50 分钟 / 512 条） |
| `client_pool.py` | `client_pool.go` | 客户端池：按 key 复用、128 上限、50 分钟 TTL、退役计数 |
| `config.py` | `config.go` | 配置视图（project / location / 凭证 / express key / 伪流式开关） |
| `credentials_manager.py` | `credentials_manager.go` | 文件凭证 + `GOOGLE_CREDENTIALS_JSON` 多凭证加载、随机选取、令牌缓存 |
| `fake_stream.py` | `fake_stream.go` | `build_openai_chunk`、keepalive 心跳、分块回放 |
| `main.py` | `main.go` | `-vertex-only` 的独立 HTTP handler，提供生成、模型列表和 Vertex 状态接口 |
| `message_processing.py` | `message_processing.go` | OpenAI 消息 → Gemini `contents`（含 system / 工具结果） |
| `model_loader.py` | `model_loader.go` | 远程 `vertexModels.json` 拉取、校验、full-jitter 重试、缓存 |
| `model_names.py` | `model_names.go` | `parse_model_request` 前缀/后缀解析、变体白名单校验 |
| `models.py` | —（复用 `internal/core`） | Pydantic 请求模型由 `core.ChatCompletionRequest` 取代 |
| `native_tools.py` | `native_tools.go` | 原生工具映射（functionDeclarations / toolConfig / thinking / response_format） |
| `obfuscation.py` | `obfuscation.go` + `obfuscation_prompts.go` | 文本混淆、加密 prompt 模板（`// Protocol Instructions Placeholder //`） |
| `vertex_ai_init.py` | `vertex.go`（`Manager.Init`） | 加载本地凭证并检查客户端设置，凭证就绪时在后台预热模型缓存 |
| `routes/chat_api.py` (435) | `routes_chat.go` | OpenAI 兼容入口：express / SA / auto / openai-direct 分流 |
| `routes/models_api.py` (138) | `routes_models.go` | `ListModels`：`[PAY]` / `[EXPRESS] ` 前缀 + 后缀变体 |
| `routes/openai_direct.py` (526) | `routes_openai_direct.go` | Vertex OpenAI 兼容端点（`google/{model}`），真流 + 伪流 |
| — | `genai_client.go` | google-genai `Client(vertexai=True)` 的最小 REST 等价（generateContent / streamGenerateContent） |
| — | `util.go` | Python 语义辅助（`pyBool` / `pyFloat` / `pyQuote` / `pyStr` / 日志封装） |
| — | `credentials_hooks.go` | 面板凭证更新钩子（`PrepareCredentials` / `ReplaceCredentials` / `CredentialCount`） |

## 公开 API

```go
type Result struct { StatusCode int; ContentType string; Body []byte; Stream io.ReadCloser }

func NewManager() *Manager
func (m *Manager) ReloadConfig() error                       // config.reload_config
func (m *Manager) Init(ctx context.Context) error            // init_vertex_ai
func (m *Manager) Enabled() bool                             // ENABLE_VERTEX / EXPRESS 判定
func (m *Manager) ChatCompletions(ctx context.Context, httpReq *http.Request,
    req *core.Request, apiKey string) (*Result, error)       // chat_api.chat_completions
func (m *Manager) Close()                                    // client_pool.shutdown + close_async_client
func ListModels(ctx context.Context, m *Manager) (map[string]any, error)
func BuildOpenAIRequest(req *core.ChatCompletionRequest) map[string]any

// 独立部署形态与运维辅助
func (m *Manager) Handler() http.Handler
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request)
func (m *Manager) Startup(ctx context.Context)               // main.startup_event
func (m *Manager) UpdateConfig(ctx context.Context, name string, value any) error // config.update_config
func (m *Manager) ResetClientPool(ctx context.Context)       // reset_client_pool
func (m *Manager) CloseCachedOpenAIClients()                 // close_cached_openai_clients
func (m *Manager) PrepareCredentials(raw string) ([]map[string]any, error) // 面板凭证
func (m *Manager) ReplaceCredentials(prepared []map[string]any) error
func (m *Manager) CredentialCount() int
func (m *Manager) Config() Config
func (m *Manager) CredentialManager() *CredentialManager
```

`internal/app/adapters.go` 已经按上面这套 API 接好（`NewVertexRuntime` → `handlers.VertexRuntime`，
`InitVertex`、`Shutdown`、`VertexManager()`），因此主程序不需要再改装配代码。

## 接线说明

1. **启动**：主程序在完成 `config.Load()` 后调用 `app.InitVertex(ctx)`（内部 `ReloadConfig` + `Init`）。
   `Init` 返回 `ErrNoCredentials` 时表示没有可用凭证，`adapters.go` 只记日志不阻塞启动。
2. **请求分流**：`handlers` 通过 `VertexRuntime.Enabled()` 判断是否走 Vertex；
   `ChatCompletions` 返回的 `Result` 直接写回响应（`Body` 非流式 / `Stream` SSE）。
3. **模型列表**：`/v1/models` 用 `vertex.ListModels(ctx, manager)`，返回 `{"object":"list","data":[...]}`。
4. **配置热更新**：面板改凭证走 `PrepareCredentials` → 持久化 → `ReplaceCredentials`；
   改开关走 `Manager.UpdateConfig`（日志文本与 Python 一致）。
5. **Express 模式**：`VERTEX_EXPRESS_API_KEY` 支持逗号分隔多 key；`Enabled()` 在
   `ENABLE_VERTEX_EXPRESS` 为真且存在 key 时返回 true。
6. **端点覆盖**：`genai_client.go` 中的 `aiPlatformBaseURL` / `regionalBaseURLTemplate`
   是包级变量，测试可替换，生产保持 Google 官方地址。

## 与 Python 的已知差异（有意为之）

- **工具调用 arguments**：Python `json.dumps(...)` 默认带 `", "` / `": "` 分隔符；Go 侧统一用
  `core.MarshalJSON` 输出紧凑 JSON。两者语义相同，仅空白不同（OpenAI 客户端都按 JSON 解析）。
- **`Init` 的返回值**：Python 返回 `bool`，Go 返回 `error`（`ErrNoCredentials` 对应 False 分支），
  中文日志文本保持不变。
- **Pydantic 校验**：`models.py` 的字段校验由 `core.ChatCompletionRequest` 的 `UnmarshalJSON`
  （含 `max_completion_tokens` 别名）承担，未提供的可选字段保持 nil。
- **SDK 选项**：`automatic_function_calling` 只是 SDK 层开关，REST 请求体里不发送（与 SDK 行为一致）。
- **凭证 JSON 常量**：Python 用 `json.JSONDecoder(parse_constant=...)` 拒绝 `NaN` / `Infinity`，
  Go 侧由 `containsNonFiniteConstant` 做同样的拒绝（错误文本一致：`凭证 JSON 不允许非有限数字`），
  字符串字面量内出现这些单词不算。
- **`关闭 OpenAI 客户端失败`**：Python 的 `_close_client_quietly` 会在 `close()` 抛异常时记 warning；
  Go 的 `http.Client.CloseIdleConnections()` 无返回值，`CloseCachedOpenAIClients` 因此不会产生这条日志。
- **凭证管理器来源**：Python 每次请求都从 `request.app.state` 取并打日志；Go 由
  `credentialManagerForRequest` 复现同样的两条日志（`使用应用状态中的凭证管理器` /
  `应用状态中没有凭证管理器，正在新建`），正常路径下每个请求打一次（`resolve_*_client` 内再打一次，
  与 Python 的调用次数一致）。

## 测试

`vertex_test.go` 全部离线（不访问网络）：

- `TestSignJWTClaimsAndSignature`：断言 header `{alg: RS256, typ: JWT}`、claims
  `iss/scope/aud/iat/exp(=iat+3600)`，并用生成的 RSA 公钥验证签名。
- `TestParseModelRequest` / `TestValidateSpecialVariants`：`-openai` / `-auto` / `-search` /
  `-encrypt(-full)` / `-nothinking` / `-max` / `[PAY]` / `[EXPRESS] ` 的解析与白名单校验。
- `TestObfuscateWordAndDeobfuscate`：`obfuscate_word` 与 `deobfuscate_text`。
- `TestBuildGenerateContentRequest`：REST 字段名（`systemInstruction` / `tools` / `toolConfig` /
  `generationConfig.*`）与 nil 选项剔除。
- `TestNativeRequestOptions*` / `TestCandidateToolCalls`：工具声明、`tool_config` 模式、
  thinking、response_format、functionCall → tool_calls 映射。
- `TestReplayAsSSE` / `TestSplitForTest`：伪流式分块拼装、role 帧、finish_reason、`[DONE]`。
- `TestBuildOpenAIRequest` / `TestValidateModelsPayload`：OpenAI 直连请求体与远程模型配置校验。
- `TestCreateGeminiPrompt`：OpenAI 消息 → Gemini `contents`（system 走 `systemInstruction`、
  assistant `tool_calls` → `functionCall`、tool 消息按 `tool_call_id` 回填 `functionResponse.name`、
  连续同角色合并、未知角色报错）。
- `TestParseCredentialsJSON`：空输入、`NaN`/`Infinity` 拒绝、单对象/数组/逗号分隔、末尾逗号、
  非对象等错误文本。


## 独立部署

```bash
./bin/hajimi -vertex-only
```

可使用 `HOST`、`PORT` 或 `-port` 指定监听地址和端口。容器可在镜像名后传入 `/app/hajimi -vertex-only`。认证和上游凭证继续使用同一份部署配置。

| 方法与路径 | 行为 |
| --- | --- |
| `POST /v1/chat/completions`、`GET /v1/models` | 需要 `Authorization: Bearer <PASSWORD>` |
| `GET /vertex/health` | 验证 Bearer 密码后返回健康状态 |
| `GET /vertex/status`、`GET /`、`GET /health` | 返回公开的进程状态。容器使用 `/health` |
| `GET /openapi.json`、`GET /docs`、`GET /redoc` | 提供独立 Vertex 契约和文档 |
