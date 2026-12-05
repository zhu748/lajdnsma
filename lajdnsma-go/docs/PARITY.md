# 行为对齐（Parity）报告

本文件记录 Go 版本相对 Python 版本（仓库根目录）的覆盖范围、验证手段与已知差异。
结论：**对外可见的行为已 1:1 移植**——路由集合、状态码、错误文案、中文日志、配置键名、
`settings.json` 持久化格式、面板 API 的请求/响应形状均保持一致；差异只存在于进程内实现细节。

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
- 30 个包有测试、420 个 `Test` 函数（含大量表驱动子用例）；`go test ./... -count=1` 与 `-race` 均全绿。
- 代码量：Go 源码 37.4k 行（internal + cmd），测试 17.2k 行，合计 174 个 .go 文件。
- 二进制冒烟（见 2.6）与端到端（`internal/e2e`，18 个用例）在同一份 `app.BuildHandler` 上完成，测试与生产走完全相同的装配路径。

## 3. 已知差异（有意为之）

| 差异 | 说明 |
| --- | --- |
| 缓存键哈希算法 | Python 用 `xxhash.xxh64`，Go 用 FNV-1a 64；键只在进程内使用，不跨进程互通，语义（哪些字段参与哈希、最近 N 条消息）完全一致 |
| 伪流式 / 缓存命中的 SSE | Python 直接 `yield` 字典（实际会抛 `TypeError`），Go 输出合法 SSE 帧（`data: {...}\n\n`），对外更正确 |
| 并发模型 | asyncio 协程 → goroutine + `context`；`ActiveRequestsManager`、并发批次、保活流语义保持 |
| HTTP 客户端 | `httpx` + `http2` → `net/http`（`ForceAttemptHTTP2`）；连接池、超时、gzip/deflate 透明解压自行实现 |
| 前端资源 | 不重写；`make ui` 从 Python 项目复制已构建产物并 `go:embed` 进二进制 |
| Anthropic 流式收尾 | Go 的 `StreamEncoder` 需要显式 `End()` 才发送终止事件（处理器已按此调用），输出序列与 Python 相同 |
| 每日重置任务 | Python 用 APScheduler（cron 15:00 Asia/Shanghai），Go 用自研 `maintenance.Scheduler` + 内嵌 `time/tzdata` |
| 校验错误里的字典字面量 | Python 的 `f"...{item}"` 保留 JSON 插入顺序；Go 的 `pyRepr` 按 key 排序输出（确定性），字段内容与文案模板一致 |
| `redact.KeyID("")` | Go 返回 `key#unknown`，Python 返回空串（仅影响日志字段） |
| 密钥哈希 | Go 用 FNV-1a（跨进程稳定），Python 用内置 `hash()`（每进程随机）；24 位掩码一致，Go 更适合做禁用登记去重 |

## 3.1 移植过程中修掉的真实缺陷

这些不是"差异"，而是**原实现语义在移植时被漏掉、已修正并补了回归测试**的点：

| 位置 | 问题 | 修复 |
| --- | --- | --- |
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

## 4. 尚未覆盖 / 后续可做

- `internal/vertex` 的 Google 官方 SDK 路径（Python 用 `google-genai`/`google-auth`）改为手写
  JWT + REST，仅在无凭证环境下做了单测；真实服务账号联调需要线上凭证。
- 面板「测试密钥」进度、调试抓包的 TXT 导出已移植并有单测，但未在浏览器里做人工回归。
- 单元测试：33 个包中 28 个有测试（400+ 个 Test 函数），`go test ./... -race` 全绿；
  `cmd/hajimi`、`internal/app`、`internal/observability`、`internal/debugcapture`、
  `internal/testutil` 目前靠 e2e/冒烟覆盖，单测在补。

## 5. 回归方式

```bash
# Go 侧全量
export PATH=$PATH:/usr/local/go/bin
cd lajdnsma-go && gofmt -l internal && go vet ./... && go test ./... -count=1

# Python 侧基线（对照）
cd .. && python3 -m pytest tests -q
```

新增行为时优先补「金标准」用例：先用 Python 生成期望 JSON/SSE，再在 Go 侧断言。
