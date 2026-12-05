# lajdnsma-go — HAJIMI Gemini 代理的 Go 重构

`lajdnsma/`（HAJIMI：FastAPI + Vue 的 Gemini / AI Studio 代理）的 Go 语言重写。
目标是**行为对齐**：路由、状态码、错误语义、中文日志文案、配置键名、`settings.json`
持久化格式都与 Python 版一致，同时把运行模型从 asyncio 单进程换成 goroutine，
HTTP 层只依赖 Go 标准库（**零第三方依赖**）。

## 与 Python 版的关系

- Python 项目（本目录的上一级，即仓库根目录）保持不动，作为对照实现与回归基准。
- 配置项、`.env` 变量、`settings.json` 字段、面板 API 路径与响应形状全部沿用。
- 控制台前端不重写：构建时通过 `make ui` 把 Python 项目已构建好的
  `app/templates/{index.html,assets}` 复制到 `internal/web/templates`，用 `go:embed` 打进二进制。

## 目录结构

```
cmd/hajimi/            进程入口：启动探测、后台任务、HTTP 服务
internal/config/       环境变量 → Settings 快照；settings.json 持久化；SAFETY_MODE
internal/core/         请求/响应模型、JSON 与 SSE 原语
internal/keypool/      密钥池（fill/polling）、冷却、401/403 永久禁用登记、PVP、密钥选择
internal/cache/        响应缓存（同一 cache_key 多条）+ 字段哈希
internal/retry/        重试循环状态（批次大小、并发调整、退避）
internal/upstreamerr/  上游错误分类、错误文案、错误响应体
internal/gemini/       Gemini 上游客户端（请求构建、流式/非流式、模型列表、思考预算）
internal/messages/     OpenAI 消息 → Gemini contents；prefill 修正与回显过滤
internal/protocol/     openai / anthropic / responses 三套协议的转换与流式编码
internal/orchestrator/ 聊天编排：多密钥并发批次、首成功即返回、伪流式、非流式保活
internal/observability/ 请求报告、上游观测、请求参数提取
internal/debugcapture/ 调试抓包（记录、存储、TXT 导出）
internal/requestparams/ 请求参数提取（客户端/上游）
internal/dashboard/    面板 API（/api/*）
internal/vertex/       Vertex AI 直连（服务账号 JWT、express 模式）
internal/embedding/    向量接口（batchEmbedContents）
internal/logging/      日志管理（面板 200 条 + feed 1000 条）
internal/stats/        调用/令牌统计、分钟桶、per-key RPM 窗口
internal/ratelimit/    按 IP 的分钟/日限流
internal/auth/         密码与密钥提取校验
internal/httpx/        共享 HTTP 客户端、SSE 解析
internal/stealth/      请求头、随机 ID、full-jitter 退避
internal/redact/       日志脱敏与 key#id
internal/handlers/    HTTP 入口：鉴权、请求体校验、各协议路由处理
internal/app/          装配：启动探测、后台任务、运行时接线
internal/active/       进行中请求登记（相同请求合并）
internal/maintenance/  后台定时任务（缓存清理、每日重置、日志清理）
internal/web/          路由、中间件、静态资源
internal/e2e/          端到端测试（真实装配 + 假上游）
tools/difftest/        Python / Go 差分验证脚本（同一假上游、同一批请求）
docs/                  架构调研、设计、移植约定、逐包说明与对齐报告
```

## 构建与运行

```bash
# 1) 同步控制台静态资源（首次或前端更新后）
make ui

# 2) 编译
make build          # → bin/hajimi

# 3) 运行（环境变量与 Python 版完全相同，见 .env.example）
PASSWORD=your-password GEMINI_API_KEYS=AIza... ./bin/hajimi
```

默认监听 `:7860`（`PORT` 可覆盖），存活探针 `GET /health`。

Docker：

```bash
make ui
docker build -t hajimi-go --build-arg BUILD_COMMIT=$(git rev-parse HEAD) .
docker run -p 7860:7860 -e PASSWORD=... -e GEMINI_API_KEYS=... hajimi-go
```

## 关键行为约定

- **单进程**：key 冷却表、限流计数、响应缓存、统计都是进程内存态，多副本会放大
  每个 key 的 RPM 配额并触发上游风控（与 Python 版 `uvicorn` 单 worker 的原因相同）。
- **密钥失败处理**：401/403 永久禁用并登记到 `settings.json` 的 `DISABLED_API_KEYS`
  （`sha256:` + 24 位前缀），429 默认冷却 60s，500/503 冷却 5s，网络错误 30s。
- **重试与并发**：默认 `MAX_RETRY_NUM=15`、`MAX_EMPTY_RESPONSES=5`，批次内多密钥并发，
  首个成功即返回；失败批次按 `INCREASE_CONCURRENT_ON_FAILURE` 调整并发，退避带 full-jitter。
- **prefill 修正**：新世代模型要求以 model 回合结尾，`PREFILL_FIX` 会改写末轮并在
  流式输出时过滤掉回显（`PREFILL_FIX_STRIP_ECHO`）。
- **协议兼容**：`/v1/chat/completions`、`/v1/responses`、`/v1/messages`（Anthropic）、
  `/v1beta/models/{model}:generateContent|streamGenerateContent`（Gemini 原生）全部支持，
  并按请求特征自动识别模型列表格式。

## 测试与验证

```bash
export PATH=$PATH:/usr/local/go/bin
gofmt -l internal cmd   # 应无输出（CI 使用 Go 1.24 的 gofmt；更高版本的 gofmt 对个别写法结果不同，
                       # 请避免“多个多行元素写在同一行”这类两种版本格式化结果不一致的写法）
go vet ./...
go test ./... -count=1
```

三层验证：

1. **金标准对照**：`internal/gemini`、`internal/protocol/{openai,anthropic,responses}`
   的 `testdata/gen_reference.py` 直接调用 Python 实现生成期望值（请求体、响应体、SSE 帧），
   Go 侧断言逐字段一致。
2. **端到端**：`internal/e2e` 用真实装配（`app.New` → `app.BuildHandler` → 中间件）
   对着假上游跑 18 个场景：鉴权、非流式/流式、缓存命中、Gemini 原生路径、Claude、
   Responses、模型列表、向量接口、面板登录与数据、413 体积限制、429 冷却轮换、全密钥失效 503。
3. **二进制冒烟**：`make build && ./bin/hajimi`，实测 `/health`、`/`、`/assets/*`、
   面板 401、鉴权 401、非法 API 版本 400、未知路径 404 与 `Server: cloudflare` 响应头。
4. **Python / Go 差分验证**：`make difftest` 把原始 Python 应用与 Go 二进制指向同一个本地假上游，
   发送同一批 103 个请求，逐个比较状态码、响应体、SSE 事件以及两边发往上游的请求，当前全部一致。
   原理与用法见 [`tools/difftest/README.md`](tools/difftest/README.md)。Go 二进制为此提供了仅测试用的
   `GEMINI_BASE_URL` / `EMBEDDING_BASE_URL` 环境变量，未设置时始终访问官方地址。

Python 基线 `python3 -m pytest tests -q` 最近一次为 669 passed / 119 subtests passed
（更早一次有 4 个与环境相关的用例失败：`test_p0_audit_fixes`、`test_release_review`、`test_review_contracts`）。

## 状态

Python 版全部模块已映射到 Go 包，路由与面板 23 条 API 逐条比对一致。
文档索引：

| 文档 | 内容 |
| --- | --- |
| [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) | 原项目调研：进程模型、请求生命周期、关键子系统、痛点与重构取舍 |
| [`docs/DESIGN.md`](docs/DESIGN.md) | Python → Go 包映射与编码约定 |
| [`docs/PORTING.md`](docs/PORTING.md) | 并行移植时的规则（1:1 语义、文案逐字一致、零第三方依赖） |
| [`docs/HANDLERS.md`](docs/HANDLERS.md) | HTTP 入口层：鉴权顺序、路由表、错误映射 |
| [`docs/ORCHESTRATOR.md`](docs/ORCHESTRATOR.md) | 聊天编排：缓存、合并、批次重试、伪流式/保活 |
| [`docs/DASHBOARD.md`](docs/DASHBOARD.md) | 面板 API、会话与配置热更新 |
| [`docs/VERTEX.md`](docs/VERTEX.md) | Vertex AI 直连（JWT、连接池、模型命名） |
| [`docs/PARITY.md`](docs/PARITY.md) | 对齐验证矩阵、金标准/端到端/冒烟/差分证据、已知差异 |
