# 行为对齐（Parity）报告

当前服务由 Go 实现，读取原有环境变量和持久化配置，沿用 API、面板和容器入口。下面的迁移记录使用 [迁移前的基线提交](https://github.com/zhu748/lajdnsma/tree/bfe2ebbeb9efe7b3b694e6e05248acd839ea7ecf) 中的 Python 后端作为行为基线。

切换前用同一假上游比较了 **107 个 HTTP 场景**，全部一致。检查包括状态码、归一化的 JSON 和 SSE、以及实际发出的上游请求，并增加了有效的 Gemini 原生鉴权和 Vertex 参数校验。Python 基线执行了 669 个测试与 119 个子用例。Go 侧保留固定的 JSON/SSE 样本和端到端测试，持续覆盖协议行为。

切换时补齐了密钥启动探测与禁用登记恢复、配置写入并发、Vertex 连接池和流式配置热更新。Go 端使用模拟 REST 传输验证了 Vertex Express 的鉴权、真流式和伪流式，真实 Vertex 服务账号仍需使用实际环境验证。第 6 节记录了 API 文档和独立 Vertex 入口的后续恢复。

## 1. 路由覆盖

| 来源（Python） | 路径 | Go 实现 | 验证 |
| --- | --- | --- | --- |
| `chat_routes.py` | `POST /aistudio/chat/completions` | `internal/handlers/chat.go` | e2e |
| `chat_routes.py` | `POST /vertex/chat/completions` | `internal/handlers/chat.go` + `internal/vertex` | vertex 单测 |
| `chat_routes.py` | `POST /v1/chat/completions`、`POST /chat/completions` | `internal/handlers/chat.go` | e2e（非流式/流式/缓存/轮换/503） |
| `protocol_routes.py` | `POST /v1/responses`、`/responses` | `internal/handlers/protocol.go` | e2e + `internal/protocol/responses` 单测 |
| `protocol_routes.py` | `POST /messages`、`/v1/messages`、`/claude/*`、`/anthropic/*` | `internal/handlers/protocol.go` | e2e + `internal/protocol/anthropic` 单测 |
| `protocol_routes.py` | `POST /{api_version}/models/{model}:{action}`、`/gemini/...` | `internal/handlers/chat.go`（兜底分发） | e2e（含 400「无效的 Gemini API 版本」/「无效的请求路径」） |
| `model_routes.py` | `GET /v1/models`、`/models`、`/aistudio/models`、`/vertex/models`、`/claude/v1/models`、`/anthropic/v1/models` | `internal/handlers/models.go` | e2e + handlers 单测 |
| `model_routes.py` | `GET /v1beta/models`、`/gemini/v1beta/models`、`/gemini/v1/models` | `internal/handlers/models.go` | handlers 单测 |
| `embedding_routes.py` | `POST /v1/embeddings`、`/api/vector/query`、`/api/vector/insert` | `internal/handlers/protocol.go` + `internal/embedding` | e2e + embedding 单测 |
| `dashboard/*.py` | 23 条 `/api/*` | `internal/dashboard` | 路由逐条比对一致（脚本 diff）+ 44 单测 |
| `main.py` | `GET /health` | `internal/web/web.go` | e2e + 二进制冒烟 |
| `main.py` | 控制台首页与 `/assets/*` | `internal/web`（`go:embed`） | e2e + 冒烟（资源与 Python 完全一致） |

## 2. 验证手段

### 2.1 金标准（golden）对照测试
用**真实 Python 实现**生成期望输出，再断言 Go 输出逐字节/逐字段一致：

| 测试 | 生成脚本 | 对照内容 |
| --- | --- | --- |
| `internal/gemini/reference_test.go` | `internal/gemini/testdata/gen_reference.py` | `GeminiClient._convert_request_data`：6 组请求（基础/工具/JSON Schema/思考预算/Claude 协议/原生 Gemini）的 `api_version` 与请求体 |
| `internal/protocol/openai/testdata/gen_reference.py` | 同上目录 | `openAI_from_Gemini` / 流式分片 / 工具调用增量等 25 组用例 |
| `internal/protocol/anthropic/reference_test.go` | `testdata`（由 `app.utils.anthropic_requests` 生成） | Claude 请求转换 |
| `internal/protocol/anthropic/stream_reference_test.go` | 由 `app.utils.anthropic_stream.openai_stream_to_claude_stream` 生成 | Claude 流式事件序列（逐帧语义比对，归一化 msg id 与时间戳） |

### 2.2 端到端测试 `internal/e2e`
真实装配（`app.New` → `app.BuildHandler` → `web` 中间件）对着 `testutil.Gemini` 假上游跑通 18 个用例：
健康检查、鉴权 401/403、非流式与缓存命中、流式 SSE 与 `[DONE]`、Gemini 原生 `generateContent`、
非法 API 版本、Claude Messages、Responses API、模型列表（含 whitelist 过滤与 Claude 别名表）、
向量接口、无效模型 400、面板登录 + `dashboard-data` + `logs`、首页 HTML、统计落库、
51MB 请求体 413、429 后密钥冷却与轮换、全部密钥失效 503。

### 2.3 Python 基线
`python3 -m pytest tests -q`（Python 项目）：**665 passed, 4 failed**，4 个失败均为
环境相关的既有问题（`test_p0_audit_fixes`、`test_release_review[credentials]`、
`test_release_review[credential_update]`、`test_review_contracts[vertex_sdk]` 的
`KeyError: 'thought_signature'`），与本次移植无关。

### 2.4 配置文件逐字节对齐
同一组环境变量下分别运行两套实现的「加载 → 保存」：
`settings.json` 的 43 个键、键顺序、4 空格缩进、浮点数写法（`1.0` 而非 `1`）、
行尾无换行均**逐字节相同**（含 `search` 子对象、模型别名表、`PREFILL_FIX_MODELS` 列表、
`DISABLED_API_KEYS` 登记）。

### 2.5 面板数据形状
用真实的 Python 实现（`app.api.dashboard.stats.get_dashboard_data`，注入 stub 运行时）与 Go 二进制
（`GET /api/dashboard-data`）分别取一次面板主数据，**60 个字段名与顺序完全一致**
（`api_key_stats`、`key_count`、`calls_time_series`、`monitor`、`pvp_key` …）。

### 2.6 二进制冒烟
`make build` 后直接运行 `bin/hajimi`，实测：`/health` → `{"status":"ok"}`；`/` → 控制台 HTML；
`/assets/*` → 静态资源；`/api/dashboard-data`（无 Cookie）→ `401 {"detail":"Authentication required"}`；
`/v1/chat/completions`（无鉴权）→ `401 {"detail":"Unauthorized: Invalid token"}`；
`/v2/models/...:generateContent` → `400 {"detail":"无效的 Gemini API 版本"}`；
未知路径 → `404 {"detail":"Not Found"}`；响应头 `Server: cloudflare`（与 Python 中间件一致）。

### 2.7 测试规模与最终验证
- 31 个包有测试、425 个 `Test` 函数（含大量表驱动子用例）；`go test ./... -count=1` 与 `-race` 均全绿。
- 代码量：Go 源码 37.8k 行（internal + cmd），测试 17.5k 行，合计 176 个 .go 文件。
- 二进制冒烟（见 2.6）与端到端（`internal/e2e`，18 个用例）在同一份 `app.BuildHandler` 上完成，测试与生产走完全相同的装配路径。

### 2.8 Python / Go 差分验证（同一假上游、同一批请求）

`tools/difftest/harness.py`（历史提交中的 `make difftest`）把原始 Python 应用与 Go 二进制同时指向一个本地假上游，
依次发送 103 个请求并逐个比较：状态码、`Content-Type`、归一化后的响应体（JSON 或逐帧 SSE），
以及两边**实际发往上游的请求**（方法、路径、请求头、请求体）。用例覆盖：

- OpenAI 协议：基础对话、system/参数、工具调用（自动/强制/禁用）、思考与 `thinking_budget`、
  工具历史、图片、流式（含工具、思考、`include_usage`）、缓存命中、`n=1` 限制、非法角色、
  缺少 `model`、`max_completion_tokens` 别名、非法 JSON（含 CPython 的报错文案与出错字符位置）；
- Claude 协议（`/v1/messages` 及别名路径）、Responses 协议（`/v1/responses`）：非流式与流式；
- Gemini 原生：`generateContent` / `streamGenerateContent`、`v1`/`v1beta`/`v1alpha`、`models/` 前缀、
  `-search` 模型、非法版本与非法动作、`alt` 缺省；
- 模型列表（OpenAI / AI Studio / Claude / Gemini 原生及各种嗅探方式）、向量接口、
  鉴权（Bearer / `x-api-key` / `?key` / 错误密码）、非对象与截断的请求体、404、405、健康检查、控制台首页。

结果：**103 个用例全部一致**（随机 ID、时间戳与运行环境相关的 `User-Agent` 归一化后）。
差分过程中发现并修复的问题见 3.1 的"差分验证"各行。

## 3. 已知差异（有意为之）

| 差异 | 说明 |
| --- | --- |
| 缓存键 | Go 将完整请求哈希为 SHA-256。Gemini 原生请求包含整个载荷。Python 基线按历史消息窗口计算进程内缓存键 |
| 伪流式 / 缓存命中的 SSE | Python 直接 `yield` 字典（实际会抛 `TypeError`），Go 输出合法 SSE 帧（`data: {...}\n\n`），对外更正确 |
| 并发模型 | asyncio 协程 → goroutine + `context`；`ActiveRequestsManager`、并发批次、保活流语义保持 |
| HTTP 客户端 | `httpx` + `http2` → `net/http`（`ForceAttemptHTTP2`）；连接池、超时、gzip/deflate 透明解压自行实现 |
| 前端资源 | 不重写；Vue 构建直接更新 Go 的模板目录，`go:embed` 将产物编入二进制 |
| Anthropic 流式收尾 | Go 的 `StreamEncoder` 需要显式 `End()` 才发送终止事件（处理器已按此调用），输出序列与 Python 相同 |
| 每日重置任务 | Python 用 APScheduler（cron 15:00 Asia/Shanghai），Go 用自研 `maintenance.Scheduler` + 内嵌 `time/tzdata` |
| 校验错误里的字典字面量 | Python 的 `f"...{item}"` 保留 JSON 插入顺序；Go 的 `pyRepr` 按 key 排序输出（确定性），字段内容与文案模板一致 |
| `redact.KeyID("")` | Go 返回 `key#unknown`，Python 返回空串（仅影响日志字段） |
| 密钥显示标识 | Go 用 FNV-1a，Python 用内置 `hash()`。两版持久化禁用登记均使用 SHA-256 前 24 个十六进制字符 |
| 上游请求头大小写 | `net/http` 规范化为 `X-Goog-Api-Key`，Python（httpx）发送小写 `x-goog-api-key`；HTTP 头名不区分大小写，经 HTTP/2 传输时两者在线上都是小写 |
| `User-Agent` | Python 为 `google-genai-sdk/1.52.0 gl-python/3.12.<补丁号>`（取决于运行环境的 Python 版本），Go 固定为 `gl-python/3.12` |
| 流式分片的 `model` 字段 | 原实现的 `openAI_from_Gemini` 没有 model 参数，原生流式分片的 `model` 恒为 `gemini`（非流式为请求的模型名）。Go 保持这一行为；如需"修正"应两边同时改 |
| Claude 协议不输出 thinking 块 | 原实现的 `claude_request_to_chat_request` 总是显式传入 `expose_reasoning=False`，因此即使请求开启了 thinking，Claude 响应也不带 `thinking` 块。Go 保持一致 |
| Python NaN 字面量的 422 | FastAPI 对 `{"model": NaN}` 这类"CPython 合法、Go encoding/json 拒绝"的载荷实际返回 **500**（Starlette 序列化 422 中的 NaN 时崩溃，走全局处理器）。Go 用 `pyJSONScan`+`pyParseJSON` 判定合法后走同样的字段校验路径，序列化失败时返回同形 500（`handlers/pyjson_value.go`）。`{"messages":[NaN]}`、`"temperature": NaN` 在 Python 侧被 pydantic 接受并透传上游，Go 侧报同形 500——已登记的接受差异 |
| 数字回显格式 | 普通数字 Go 一律解析为 float64，`"1"` 回显 `1`（Python 是 `1.0`/`1` 取决于字面量）；超过 15 位的整数用 `PyInt` 原文回显；`1e999`→`Infinity`、`-1e999`→`-Infinity`、`1e-999`→`0.0`（`pyParseJSON`） |
| 孤立 UTF-16 代理项 | Python 序列化回显时抛异常（500），Go 替换为 U+FFFD（`pyParseJSON` 的 `parseString`） |
| vertex 日志格式 | Python 的 `vertex_log_manager` 有 `[vertex_id]-[operation]-[status]` 专用格式化模板；Go 复用统一的 `FormatEntry`，只以 `request_type=vertex` 标注（面板显示 “Vertex” 类别）。**缓冲已对齐**：Go 与 Python 一样分成两个各 200 条的环形缓冲，面板合并后取尾 |
| 面板密钥检测的三态语义 | Python 的“检测 API 密钥”按钮 finally 段无条件清空冷却与失败分类；Go 保留冷却/禁用登记——面板探测只验证 models 列表，无法证伪生成接口的 401/403/限流，清空会把不可用密钥重新放回轮换（对应 Python 侧缺陷）。`ClearFailureKinds` 已提供 |
| 限流分钟桶 | 两侧均按请求路径分桶；Go 的日重置时刻用 UTC epoch-day（与 Python `time.time()//86400` 一致） |
| CORS 预检 | 与 Starlette CORSMiddleware 实测一致：允许 → 200 “OK” + `Access-Control-Max-Age: 600`；不允许 → 400 “Disallowed CORS origin” |


## 3.1 移植过程中修掉的真实缺陷

这些不是"差异"，而是**原实现语义在移植时被漏掉、已修正并补了回归测试**的点：

| 位置 | 问题 | 修复 |
| --- | --- | --- |
| `internal/core/types.go` | `MarshalJSON` 无条件把 `\u2028`/`\u2029` 换成裸字符，连载荷里的**字面文本** `\u2028`（编码器输出 `\\u2028`）也被替换，产出 `{"s":"\` + 裸 U+2028 + `"}` 这种非法转义；模型输出或工具参数里出现该文本即触发，客户端 JSON 解析失败 | 新增 `unescapeLineSeparators`：逐字节扫描，前置反斜杠个数为奇数则跳过（该反斜杠本身已被转义）。`MarshalIndent` 原先完全不做还原（与 `json.dumps(indent=4, ensure_ascii=False)` 不一致），一并补上；顺带去掉一次全量拷贝 |
| `internal/fnmatch`（新） | `fnmatchcase` 有三份各自为政的实现（`messages/detector.go`、`orchestrator/util.go`、`gemini/model_mapping.go`），且都缺起始锚——Python 调用方是 `re.match`（锚定开头），Go 的 `MatchString` 是任意位置搜索，模式 `abc` 会匹配 `xabc`；后两者还把 `^` 当作取反符（Python 只认 `!`） | 合并为单一 `internal/fnmatch`（含 `sync.Map` 编译缓存），`Translate` 输出加 `\A` 起始锚，三处调用点统一 |
| `internal/orchestrator/protocol.go` | Responses 流的 `response.created`/`response.in_progress` 被延迟到首个上游分片才发；Python `responses_stream.py:63-64` 是生成器一启动就 yield。上游慢时客户端长时间无事件，上游首包即错时客户端先收到 `response.failed` 却从未见过 `response.created` | `streamEncoder.prologue()` 增加 Responses 分支，提前写出开场事件（`Start()` 自带幂等守卫） |
| `internal/stats/stats.go` | `usage_percent` 用「乘 10000 加 0.5 再截断」，在 `2.675`、`1.005` 这类二进制无法精确表示的边界上比 Python 的 `round(x, 2)` 多进一位 | 改用 `strconv.FormatFloat(v,,2,64)` + `ParseFloat`，与 CPython 的十进制正确舍入、tie 取偶逐位一致 |
| `internal/logging/logging.go` | 只有一个 200 条面板缓冲，Vertex 启动期的日志会把普通请求日志整批挤掉；Python 是两个独立缓冲（`log_manager` + `vertex_log_manager`）各 200 条再合并 | 拆分 `vertexPanel`，`Snapshot` 合并两缓冲，`PurgeExpired`/`ClearAll` 一并覆盖 |
| `internal/redact` | PEM 私钥正则缺 `|$` 分支，未闭合的私钥会被原样写进日志 | 与 Python `_RE_PRIVATE_KEY` 对齐（含 EC/OPENSSH 等更宽的超集） |
| `internal/messages` | `thoughtSignature` 写进 `functionCall` 内部 | 移到 part 级（Python `fc_part["thoughtSignature"]`），带思考签名的工具历史不再 400 |
| `internal/messages` | `functionResponse` 的 `id` 放在 part 级 | 移入 `functionResponse` 内 |
| `internal/messages` | `tool_calls` 缺 `type` 被拒；`arguments` 非法 JSON 与"非对象"共用文案；`content:null → ""` 对所有角色生效 | 与 Python 一致：`type` 默认 `function`、两种错误文案分开、仅 `tool` 角色补空串 |
| `internal/messages` | prefill 的 include/exclude 模式未做模型名装饰剥离 | 复用 `stripModelDecorations`，`models/` 前缀与大小写不再失效 |
| `internal/messages` | 包级 prefill echo 跨请求泄漏（Python 用 contextvar） | 入口先清空 |
| `internal/core` | `expose_reasoning: false` 被当成"未提供" | 用 `json.RawMessage` 区分"缺席"与"显式 false" |
| `internal/logging` | `GetFeed` 在 `after > seq`（清空/重启）时永远看不到新日志 | 归零重放；`timestamp` 改为 Python 的 `YYYY-MM-DD HH:MM:SS`；缺省状态码输出空串而非 `<nil>` |
| `internal/stats` | `TimeSeries` 少一个点（Python 是 `minutes+1`） | 修正为 `minutes+1` |
| `internal/upstreamerr` | `ExtractRetryDelay` 大小写敏感、不支持裸数字、`0s` 被钳成 5；`Classify` 对内层状态码失效；Responses 错误体多输出 `param` | 与 Python 逐条对齐 |
| `internal/httpx` | `SSEReader` 在 `data: [DONE]` 后仍继续解析后续事件 | 置 `done` 标志，之后恒 `io.EOF` |
| `internal/cache` | 驱逐堆与容量统计的边界（缓存条目为 0 时） | 与 Python `clean_if_needed` 对齐 |
| **差分验证发现** | | |
| `internal/app` | `SKIP_CHECK_API_KEY=true` 时启动流程不加载模型列表，所有对话请求都会被以"无效的模型"拒绝（e2e 曾显式调用 `LoadModels` 而漏掉） | 两个启动分支都加载模型；补 `TestProbeKeysSkipsCheckButLoadsModels` |
| `internal/handlers` | 模型列表接口未校验密码（Python 的全部模型列表路由都依赖 `custom_verify_password`） | 补鉴权；补 `TestModelListsRequirePassword` |
| `internal/handlers` | 向量接口的校验顺序（密码 → User-Agent）与 Python（User-Agent → 密码）相反；`/v1/embeddings` 的请求体校验应先于限流 | 与 `embedding_routes.py` 对齐 |
| `internal/orchestrator` | Claude / Responses 的流式响应完全为空并以 "Upstream stream ended without a finish reason." 结束：协议适配层从未把 chat 层分片交给编码器 | 两个 sink 消费 chat 层分片；Claude 流先发 `message_start` |
| `internal/orchestrator` | Claude 非流式响应总是带 `thinking` 块（不看请求是否输出 `reasoning_content`） | 按 `include_reasoning_for_request` 决定 |
| `internal/handlers` | 非法 JSON 的 `loc` 位置与 `ctx.error` 文案不符合 FastAPI（`loc` 是 CPython 的 0 起始**字符**偏移；截断输入的文案取决于截断位置） | 按 CPython 规则还原；补 18 个对照用例 |
| `internal/handlers`、`internal/embedding` | 缺失字段的 `input` 应是"去掉该字段的请求体"；`input: ""` / `[]` 的文案与 `ctx`；Union 列表元素的错误形状 | 与 pydantic 2.11 实测一致 |
| `internal/protocol/openai`（调用方） | 非流式响应缺少 `reasoning_content: null`、`tool_calls: null`，`usage` 缺少 `completion_tokens_details: null`（FastAPI `response_model` 的固定形状） | 编排层按 `ChatCompletionResponse` 形状输出 |
| `internal/web` | 405 响应体是纯文本，FastAPI 是 `{"detail":"Method Not Allowed"}` | 改写并保留 `Allow` 头 |
| **本轮全面审计（Python 基线 bfe2ebb ↔ Go）发现并修复** | | |
| `internal/handlers` | `pyJSONError` 靠匹配 encoding/json 的报错文案，Go 工具链升级即失效（Go 1.27 已改文案 → 控制字符/转义错误退化为 "Expecting value"）；合法的 NaN/Infinity 载荷会在 `perr.Pos` 空指针 panic | 自实现 CPython json 扫描器（`pyjson_decode.go`，1105 条 testdata 语料 + 本地 9705 条全量差分）；`ReadJSONObject` 失败后先扫描再决定 422/500 |
| `internal/handlers`、`internal/auth` | `PUBLIC_MODE=true` 直接免鉴权（Python 的 `custom_verify_password` 从不读该开关） | 删除两处短路；`PUBLIC_MODE` 仅保留合并/保活语义 |
| `internal/observability` | Anthropic 流式观测三处：`"message-start"` 事件名拼错、`stop_reason`/`incomplete_details.reason` 双重取键恒空 → Claude 流式请求全部误报“响应不完整” | 事件名与取键对齐 `payload_inspector.py`；补回归测试 |
| `internal/orchestrator` | Claude 非流式 keepalive 分支把 chat.completion 当 Gemini 响应解析 → 开 `NONSTREAM_KEEPALIVE_ENABLED` 后 `/v1/messages` 恒空响应 | keepalive 分支改走 `openai.OpenAIChatToClaudeResponse` |
| `internal/orchestrator` | keepalive 路径错误地过 `response_model` 序列化 → 响应体多出 `tool_calls:null` 等字段 | 与 Python 一致：keepalive 直出，不经 response_model |
| `internal/dashboard` | “检测 API 密钥”结果不落盘（重启丢配置）；search_mode 切换后不重置密钥栈、不刷新模型列表 | `config.Update`+`Save`；补 `resetKeyStack`+`refreshAvailableModels` |
| `internal/app` | 每日重置不清请求记录历史 | `DailyReset` 补 `observability.Default.ClearHistory()` |
| `internal/dashboard` | `last_24h_tokens` 用 24h 滚动窗口；`stats_period_started_at` 无时区 | 改自重置累计 + `pyISO` 带偏移 |
| `internal/logging` | 面板日志用英文大写级别标签 | `LEVEL_LABELS`/`TYPE_LABELS` 中文化对齐 |
| `internal/config` | `WEB_PASSWORD=""` 回退 `PASSWORD`（fail-open） | 显式空串即空密码（fail-closed），与 `env_str` 默认值语义一致 |
| `internal/keypool` | fill（非轮换）模式一批可选多个密钥，破坏粘性栈顶的反风控设计 | 非 polling 每批恒 1 个 |
| `internal/retry` | `ReachedEmptyResponseLimit` 带 `count>0` 守卫，`MaxEmptyResponses=0` 语义反转 | 裸 `>=` 对齐 |
| `internal/protocol/anthropic` | `parallel_tool_calls` 未取反（Claude 的禁用语义是反的） | `enabled := !disable` |
| `internal/messages` | `thought_signature` 回退链被包进 `if extra_content` | 链移出：googleExtra → toolCall 两侧键名 |
| `internal/core`、`internal/handlers` | `max_tokens` 缺 `gt=0` 校验；`max_completion_tokens`/`max_tokens` 同传时优先级反了 | 补 422 `greater_than`；别名优先取 `max_completion_tokens`（pydantic AliasChoices） |
| `internal/protocol/openai` | usage 帧的判据是指针非 nil（全 0 也输出 usage 字段） | 真值判断（0=falsy） |
| `internal/handlers` | `splitModelAction` 用尾冒号而非首冒号 | 首冒号 + `removeprefix("models/")` |
| `internal/ratelimit` | 限流桶按“组”合并（/v1/chat/completions 与 /chat/completions 共享 30/min）；embedding 429 形状不对 | 按真实路径分桶；`{"detail":{"message":...}}` |
| `internal/gemini` | 上游空模型目录 → `/v1/models` 5xx | warning + 200 空列表（探测 200+空=密钥有效） |
| `internal/handlers`（embedding） | `/v1/embeddings` 无可用密钥返回 503 而非 401；三端点 500 兜底文案不分端点；422 形状（input 双错误、encoding_format:null、literal ctx.expected）不对齐 | 全部对齐 `embedding_routes.py` + pydantic 2.14 实测 |
| `internal/handlers`、`internal/web` | 全局 500 形状缺 `param`/`code` 的 null；CORS 预检 204 空体 | `ErrorResponse.model_dump()` 平铺（含 `translate_error` 入日志）；Starlette 预检 200/400 |
| `internal/vertex` | safetySettings 应放请求顶层而非 generationConfig；主应用 Vertex 路径丢 OpenAI 默认值（temperature 0.7 等）；`stop` 字符串未归一为数组；伪流式错误帧在 auto 重试缺失；standalone `/v1/models` 无鉴权、`/health` 缺头 403；express-only 分叉；模型配置预热与失败缓存 | 全部对齐 `vertex` 包 Python 语义（详见 `internal/vertex` 各注释） |
| `internal/web` | 恰好等于上限的请求体被 413（Python 先读后判） | 读满后下一次 Read 才报超限 |
| `internal/orchestrator` | keepalive 帧复用同一 id/created | 每次重新生成 |
| `internal/upstreamerr` | `ExtractRetryDelay` 不接受 `+5s`/`1e3s`（Python `float()` 可解析） | 后缀分派 + `strconv.ParseFloat`（含 inf/nan 语义） |
| `internal/redact` | `SanitizeKeyString` 每次调用重新编译正则（日志热路径） | 包级预编译 |
| `internal/gemini`、`internal/config`、`internal/dashboard`、`internal/handlers` | 别名表键序丢失：`SelectAliasModel` 按模式字符串排序取第一个匹配，Python 按 JSON 声明序；`/v1/models` 的别名顺序也随 map 迭代随机 | `Settings` 增 `ClaudeModelAliasesOrder`/`ResponsesModelAliasesOrder`（`DecodeOrderedDict` 从原始 JSON 取序，环境变量、`settings.json`、面板写入三条路径都回填），`SelectAliasModelOrdered`/`orderedAliasKeys` 按声明序取首个匹配；顺带删除 `internal/orchestrator` 里与 `internal/handlers` 重复且输出顺序随机的 `BuildClaudeModelList`/`BuildAistudioModelList` |
| 死代码清理 | `debugcapture/collector_api.go`（393 行零引用）、`observability/inspect.go`（390 行仅测试）、`openai` FromGeminiChunk*/ChunkSSE 封装、`anthropic.FromGemini`/`StreamEncoder` 死方法、`responses` FromGemini* 包装、`ChatStreamNormalizer.Usage/FinishReason`、`ToolCallDeltas`/`allSlice`、`handlers` HTTPStatus 接口分支、`httpx` WriteTimeout/PoolTimeout、`active.maxSize` | 删除；`upstreamerr.Translate` 接入全局 500 日志（Python `main.py:256` 同款）后不再是死代码 |

## 4. 回归方式

```bash
cd lajdnsma-go
go vet ./...
go test -race ./...
```

如需复核迁移前的 Python 行为，可在独立 Git 工作树检出上述基线提交。旧差分工具及样本生成脚本随该提交保留，Go 测试继续读取已提交的固定样本。

## 5. 对 `66be6de` 的复审与优化

对照 `bfe2ebb` 的 Python 后端与 `66be6de` 的 Go 主分支。当前生产入口、容器和 Windows 启动脚本均运行 Go，Vue 原始源码仍由 Node 构建，生产资源随二进制发布。核对了生产路由及配置入口，Python 基线 `settings.py` 中的环境变量均有对应读取。主应用的 Chat Completions、Responses、Messages、Gemini 原生、模型列表、向量接口与管理面板都有 Go 实现。

| 范围 | 发现与处理 |
| --- | --- |
| Gemini 原生 | 缺失或类型错误的 `contents`、`generationConfig` 等字段曾进入上游，可能触发多次重试。恢复请求体校验与 422 字段路径。对已识别的原生路由恢复错误方法的 405。 |
| Chat Completions | 恢复常用数字和布尔值的兼容转换，让类型错误返回 422。明确 `max_completion_tokens` 优先级，显式 `null` 也覆盖 `max_tokens`。带 `payload` 的 Gemini 包装请求使用 `/aistudio/chat/completions`。 |
| Claude 与 Responses | Claude 缓存和 Vertex 非流式结果复用同一 Chat 转换路径，保留文本、工具与用量。协议适配逐段下发 JSON 保活空白，转换最后的 JSON。客户端断开时关闭被包装的上游流。错误状态保留各协议的错误结构。 |
| 并发批次 | 按已收到的完成通知计数，避免扫描完成标记时略过尚未读取的成功任务。普通非流式、JSON 保活和假流式共享此规则。 |
| Prefill | AI Studio、Gemini 原生和 Vertex 共用模型适配规则。请求自身携带回显文本，移除了进程级回显变量及重复的检测和回显类型。 |
| Vertex 启动 | 配置了凭证时在后台预热模型目录，Express 单独启用也能正常初始化。外部模型目录延迟不会阻塞进程监听。 |
| SSE 读取 | 每条协议适配流复用读取缓冲。读取同时返回数据和终止错误时，先消费数据，再交给解析器处理终止错误。 |

### 本次验证

- 历史差分 103 项在修改前后均一致。追加 16 项覆盖 Gemini 字段和方法、Chat 参数与尾斜杠、协议结果和保活，修改前发现 13 项差异，修改后 16 项一致。比较使用本地假上游，并核对响应与上游请求。并发批次、Claude 缓存和启动预热另有 Go 回归用例。
- 锁定依赖下的 Python 基线为 669 个测试、119 个子用例通过。Go 1.24.12 的格式、`go vet`、`go test -race -count=1 ./...`、Windows amd64 交叉编译均通过。前端 81 个测试、生产资源构建、Chromium 面板回归及 Docker 健康检查通过。
- 用相同的 2 MiB 内存流测量 SSE 读取适配器，单次从约 2.13 MB、67 次分配降至约 41 KB、2 次分配。测量范围为读取适配器。

### 仍有差异的范围

- FastAPI 自动生成的 OpenAPI、Swagger UI 和 ReDoc 由历史版本保留。Go 有独立 Vertex HTTP handler，当前发行版没有独立 Vertex 启动入口。主应用提供 `/vertex/models`、`/vertex/chat/completions` 和通用 `/health`。
- Python 的非标准 JSON、任意精度整数、部分 FastAPI 校验及错误文案边界仍有差异。Go 使用完整请求作为缓存键，同类 API 别名共用分钟限额。迁移记录中的历史行为以对应提交为准。
- 本次上游验证使用模拟服务器和传输层。真实 Vertex 服务账号的 OAuth 和真实 AI Studio 配额仍需用部署凭证验证。

## 6. API 文档、独立 Vertex 入口与请求兼容

- 网关和独立 Vertex 分别提供 `/openapi.json`、`/docs`、`/redoc` 及 Swagger OAuth 回调页。OpenAPI 3.1 契约来自 Python 基线 `bfe2ebb`，补充了实际接受的鉴权方式。网关文档会根据 `DASHBOARD_URL` 调整首页路径。JSON 契约内嵌于 Go 二进制，文档页面加载固定版本的 Swagger UI 和 ReDoc 资源。 [Swagger UI 5.27.1](https://github.com/swagger-api/swagger-ui/tree/v5.27.1) · [ReDoc 2.5.0](https://github.com/Redocly/redoc/tree/v2.5.0)
- 发行版的 `-vertex-only` 恢复独立启动入口。生成和模型列表需要有效的 Bearer 密码，诊断接口区分缺失凭据和错误密码。独立模式使用旧版的采样默认值，并提供容器统一探测的 `/health`。
- HTTP 层识别旧版支持的 UTF-8 BOM、UTF-16 和 UTF-32，按媒体类型判断 JSON 请求体。保留大整数在校验回显、Gemini 原生请求和工具参数中的精度，并补齐 AI Studio 双请求模型的校验、分支选择及流式布尔值转换。
- 新增 30 个 HTTP 对照场景，修改前 9 项一致，修改后 29 项一致。当时唯一对照差异是旧版对有效的非流式 AI Studio 原生包装请求发出上游请求后返回 500，详见第 8 节。真实 Vertex 服务账号和 AI Studio 配额仍需用实际部署凭证验证。
- 复跑上轮 119 个场景全部一致。新增的独立 Vertex 测试对照了 13 个 HTTP 场景，覆盖 Bearer 鉴权、根路由、状态、请求校验和 CORS，全部一致。Chromium 验证了两种模式的 Swagger UI 和 ReDoc，Docker 验证了独立模式的状态和健康检查。
- Go 的强类型整数字段仍受目标平台的整数范围约束。非有限浮点数以及部分 Python 专有 JSON 序列化细节仍有差异。

## 7. 配置热更新、故障恢复与请求热路径

| 范围 | 本轮修复 |
| --- | --- |
| 面板配置 | 启用存储时，先把可持久化配置写入 `settings.json`，再发布到运行中的服务。写入失败会返回 500，并保留原配置及对应的留存上限。只在内存生效的密钥和凭证走各自的更新流程。API 密钥探测继续由密钥池独立保存禁用状态。 |
| AI Studio 请求缓存 | 相同请求的缓存及并发合并使用同一份生成配置快照。联网搜索、思考档位、prefill 和安全设置变化后采用新的键。调试开关不影响缓存命中。 |
| AI Studio 模型目录 | 启动后目录为空时，每分钟尝试恢复一次。更新成功后停止访问上游。较早发起的刷新即使完成得更晚，也不能覆盖较新发布的目录。 |
| Vertex 模型目录 | 初始化失败后等待 30 秒再接受常规重试，面板显式刷新可以立即尝试。并发等待中的请求可以在首次加载者取消后继续获取目录。刷新期间继续返回最近成功的目录。 |
| 上游响应体 | 空闲检测按最近收到数据的时间判断。关闭压缩响应体时先取消底层读取，再关闭解压器。 |
| 响应缓存与请求统计 | 响应缓存按全局与单键 FIFO 队列维护，过期清理在首个未过期项处结束。请求历史用定长环保存，时间桶最多每分钟清理一次。 |

- 用同一台 Linux amd64 环境、Go 1.24.12 和每组 3 次测量的中位数对照 `66be6de`。缓存保有 2,048 项时，单次存取从 383 ns、3 次分配降至 225 ns、1 次分配。清理 2,048 项均未过期的缓存从约 76 µs 降至 55 ns。累计 1,440 个时间桶时，请求结束登记从约 9.4 µs 降至 0.43 µs。以上数据衡量对应函数。
- 与 Python 基线复跑主应用 149 个 HTTP 场景，148 项一致。当时唯一差异是旧版 AI Studio 包装请求返回 500，详见第 8 节。独立 Vertex 的 13 个 HTTP 场景全部一致。
- Linux 原生构建、Windows amd64 交叉构建、Docker 镜像构建与网关和独立 Vertex 的健康检查均通过。上游故障由本地模拟服务复现，真实 Google 凭证和配额未参与验证。

## 8. AI Studio 原生包装响应

- 旧版 FastAPI 在 `POST /aistudio/chat/completions` 只声明了 OpenAI 成功响应，收到 Gemini 原生 JSON 后会在响应校验阶段报 500。当前 Go 网关按请求格式返回相应的 JSON。
- Go 网关的 OpenAPI 现在同时声明 OpenAI 和 Gemini 的 JSON 响应，以及流式 SSE。新增端到端用例覆盖纯 Gemini 包装、同时携带 `messages` 和 `payload` 的请求，以及两种请求的缓存命中。模拟上游验证了原生响应返回 200，并保留 `candidates` 和 `usageMetadata`。

## 9. Go 请求重试、流式取消与限流

| 范围 | 本轮修复 |
| --- | --- |
| 空响应重试 | `MAX_EMPTY_RESPONSES=0` 时允许正常发出首批请求，收到空响应后停止重试。没有收到数据帧就正常结束的原生 SSE 也计入空响应上限。 |
| 流式连接 | AI Studio 真流式、假流式、JSON 保活和 Vertex 共用可取消的响应管道。请求取消时解除阻塞的读取和写入。下游刷新失败时关闭上游流。 |
| SSE 协议转换 | 先处理与心跳一起到达的完整事件。遇到解析或读取错误时，Responses 返回 `response.failed`，Messages 返回 `error`。 |
| 密钥轮换 | 选中密钥时同步登记 RPM，避免并发批次重复占用剩余额度。选中后取消的尝试计入当前窗口。临时故障按较晚的截止时间保留冷却。清除禁用登记时不会遗留永久冷却记录。 |
| HTTP 限流 | 用结构化键维护每个客户端路径的分钟计数，以及每个客户端的 UTC 日期计数。新窗口复用同一条目。 |

- 对照 `41626c4` 的限流微基准使用同一台 Linux amd64 环境和 Go 1.24.12，取五次运行的中位数。同一客户端从 463 ns 降至 142 ns，轮换 2,048 个客户端时从 567 ns 降至 197 ns，每次从 8 次内存分配降至 0 次。数据仅覆盖限流检查函数。
- 七个回归用例在 `41626c4` 上复现失败，在本轮改动后通过。Go 静态检查、全量竞态测试、Linux 原生构建和 Windows amd64 交叉构建均通过。Docker 中的网关与独立 Vertex 均通过健康检查。

## 10. Vertex 客户端复用、配置热更新与面板状态

| 范围 | 本轮修复 |
| --- | --- |
| Vertex 客户端池 | 获取客户端时同步登记占用，退役后等最后一个请求释放再关闭连接。OpenAI Direct 按服务账号和端点复用传输，令牌与请求头在发送时单独设置。命中时用链表更新 LRU 顺序。 |
| OAuth 令牌 | 每个凭证独立协调刷新。等待可以随请求取消，轮换私钥后会使用新的令牌缓存条目。重置前发出的刷新结果无法回填已重置的缓存。 |
| Vertex 配置 | 请求进入时固定生成和流式配置。后续热更新从下一次请求生效。 |
| 请求面板 | 请求记录与阶段计数来自同一快照，面板生成明细期间可以继续登记新请求。重叠的上游尝试按当前运行数更新。 |
| 持久化与抓包 | 密钥禁用状态发布后再写盘，写盘期间允许正常轮换。抓包回退目录重新加载自己的索引，删除失败的文件继续计入配额。面板从同一份索引读取记录数和字节数。 |

- 对照 `41626c4` 的本地微基准取五次运行的中位数。池中轮换复用 128 个 Vertex 客户端，单次取得和释放从 4.99 µs 降至 223 ns，从 24 KiB 降至 48 B。已有 2,048 个请求在途时，登记和结算一个请求从 6.03 µs 降至 344 ns，每次增加一次链表节点分配。测量范围为对应函数。
- 六个回归用例在 `41626c4` 上复现失败，在本轮通过。八个相关用例在竞态检测下重复运行 10 次。Go 静态检查、全量竞态测试、Linux 原生构建和 Windows amd64 交叉构建均通过。Docker 中的网关与独立 Vertex 均通过健康检查。

## 11. 模型目录、协议映射与上游恢复

| 范围 | 本轮修复 |
| --- | --- |
| AI Studio 模型目录 | 上游未提供可用模型时，保留已经发布的目录。启动和面板刷新可继续尝试其他密钥。配置了 `EXTRA_MODELS` 时，扩展模型也可以提供可用目录。原生模型列表继续原样返回上游空页。 |
| 模型校验 | 发布目录时同时构建成员查询索引。请求使用同一份联网搜索配置处理模型映射、模型校验、缓存和请求参数。无效模型在生成缓存键之前返回。 |
| Claude 与 Responses | Responses 按配置声明顺序匹配通配别名，精确匹配优先。两个协议使用 Vertex 统一的模型名解析，Claude 保留 `[PAY]` 和 `[EXPRESS]` 原生变体。 |
| Vertex OpenAI Direct | 上游明确返回 401 时，刷新被拒绝的令牌并重试一次。非流式、真流式和假流式共用此流程。两次 HTTP 尝试分别记录，重试保留请求体和计费项目。 |
| AI Studio 冷却 | 429 和带重试提示的 503 使用 `Retry-After` 或 JSON `retryDelay`，都有效时取较长的值并按 5 至 3,600 秒限制。错误体截断或超过 1 MiB 时保留 HTTP 状态与重试头。跳过 NaN 延时。 |
| 后台任务 | 收到退出信号后停止调度和剩余密钥探测，在共同的停机期限内等待退出。每日重置按本地日历计算下一次 15:00，跨夏令时切换时保持本地时刻。 |

- 与本轮开始时的 Go 工作区对照，10 组回归用例复现失败并在修改后通过。全量竞态测试通过，涉及网络重试、目录刷新、协议映射与停机的用例在竞态检测下重复运行 5 次。
- 在同一台 Linux amd64 环境中用 Go 1.24.12 各运行 5 次并取中位数。查找列表末尾的模型时，32 项目录从 126.70 ns 降至 10.93 ns，256 项目录从 923.60 ns 降至 9.81 ns，两组均为每次零分配。测量范围为模型校验函数。
- `go vet`、Linux 原生构建、Windows amd64 交叉构建和 Docker 镜像构建通过。容器中的网关与独立 Vertex 均通过健康检查，收到 SIGTERM 后以状态码 0 退出。
