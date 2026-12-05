# 原项目调研：HAJIMI（lajdnsma）架构剖析

> 迁移历史文档。文中的 Python 路径和命令对应[迁移前的基线提交](https://github.com/zhu748/lajdnsma/tree/bfe2ebbeb9efe7b3b694e6e05248acd839ea7ecf)。当前构建和验证方式见仓库 README。

调研对象：仓库根目录的 Python 版本（FastAPI + Vue 3，Python 3.12，约 20.6k 行应用代码 + 16k 行测试）。
本文记录重构前对原实现的拆解结论，是 Go 版本设计（`docs/DESIGN.md`）与验证（`docs/PARITY.md`）的依据。

## 1. 定位

一个**单进程、多协议入口的 Gemini / AI Studio 反向代理**：

- 对外暴露 OpenAI Chat Completions、OpenAI Responses、Anthropic Messages、Gemini 原生
  （`/v1beta/models/{model}:generateContent|streamGenerateContent`）四套协议；
- 对上游只讲 Gemini REST（AI Studio 的 `generativelanguage.googleapis.com`，或 Vertex AI）；
- 用**多个 API Key 轮换 + 失败重试 + 响应缓存 + 思考预算 + prefill 修正**，把一个免费/低配的
  Gemini Key 池包装成看起来像 OpenAI/Claude 的稳定服务；
- 自带一个 Vue 控制台（`/api/*`）用于配置、密钥检测、日志、统计与调试抓包。

## 2. 进程模型与状态

`uvicorn app.main:app` **单 worker**（Dockerfile 里没有 `--workers`），因为几乎所有状态都在进程内存：

| 状态 | 位置 | 说明 |
| --- | --- | --- |
| 密钥池与轮换游标 | `APIKeyManager` | fill（粘住当前 key）/ polling（轮询）两种策略 |
| 密钥冷却表、401/403 禁用登记 | `api_key.py` + `settings.DISABLED_API_KEYS` | 禁用登记落盘（`sha256:` 前缀，不存明文） |
| 响应缓存 | `ResponseCacheManager` | `cache_key → deque[响应]`，带过期与容量驱逐 |
| 进行中请求表 | `ActiveRequestsManager` | 同 key 请求合并（coalescing） |
| 统计计数、分钟桶、per-key RPM 窗口 | `ApiStatsManager` | 面板图表与限流依据 |
| 日志（面板 200 条 / feed 1000 条） | `LogManager` | 带实例 id 与自增游标 |
| 可用模型列表 | `GeminiClient.AVAILABLE_MODELS` | 启动时用第一个有效 key 拉取 |

→ 多副本会放大每个 key 的 RPM 配额并触发上游风控，这是**单进程**这个约束的根因；Go 版本沿用。

## 3. 请求生命周期（`POST /v1/chat/completions` 为例）

```
路由层 chat_routes.route_request
  ├─ 依赖注入：custom_verify_password（x-api-key > x-goog-api-key > ?key > Bearer）
  └─ verify_user_agent（WHITELIST_USER_AGENT fnmatch，命中则 403）
        ↓
handle_aistudio_chat_completion（chat_orchestrator.py）
  1. format_type == "gemini" 但 payload 为空 → 400
  2. protect_from_abuse（按 IP 的分钟/日限流，429 detail 固定文案）
  3. build_request_cache_key（PRECISE_CACHE 时全字段，否则只哈希最近 N 条消息）
  4. ensure_model_available（不在可用模型表 → 400「无效的模型」）
  5. get_cache → 命中则按协议直接回放（流式要补 SSE 帧）
  6. 可合并（非 PUBLIC_MODE / 非流式 / 未开保活）→ reuse_or_wait_active_request
  7. create_processing_task → 流式 / 保活流 / 非流式三条路径
        ↓
RetryLoopState + select_valid_api_keys（多 key 批次）
  批次内并发调用 Gemini，首个成功即返回；
  失败批次 → 分类（quota/dead/transient）→ 冷却或永久禁用 → 自适应并发 + full-jitter 退避
        ↓
finalize_gemini_response：空响应计数、写缓存、更新统计、写日志（含请求编号/上游尝试）
```

三条输出路径：

- **流式**：`streamGenerateContent?alt=sse` → 逐块转换成目标协议（OpenAI delta / Claude event /
  Responses event / Gemini 原生）→ 结束补 `[DONE]`；
- **伪流式**（`FAKE_STREAMING`）：先非流式拿到完整响应，再按 `FAKE_STREAMING_INTERVAL` 切片吐出；
- **非流式保活**（`NONSTREAM_KEEPALIVE_ENABLED`）：以 `application/json` 打开流，先周期性吐 `\n`
  防止网关超时，拿到结果后再写 JSON 体。

## 4. 关键子系统

| 子系统 | 关键设计 | 值得注意的细节 |
| --- | --- | --- |
| 密钥选择 | `SelectValidKeys` 优先复用上批暂时性失败的密钥，剩余位置按轮换策略选择，每批使用不同密钥 | 依次检查冷却、每分钟请求数（`MAX_OUTBOUND_RPM × 0.8`）和每日限额（`API_KEY_DAILY_LIMIT`） |
| PVP 模式 | 用「选择器」把某个 key 钉住持续重试（调试用） | 选择器支持完整 key / `#序号` / `key#哈希` / ≥4 位片段；匹配不到时使用普通轮换和重试次数，钉住的密钥被禁用时提前终止 |
| 失败分类 | 429 → quota（冷却，读上游 `retryDelay`）、401/403 → dead（永久禁用）、其余 → transient（同 key 重试） | `DISABLED_API_KEYS` 落盘，重启后仍然禁用 |
| 重试/并发 | `MAX_RETRY_NUM=15`、`MAX_EMPTY_RESPONSES=5`；失败批次按 `INCREASE_CONCURRENT_ON_FAILURE` 增减并发 | 退避 full-jitter，PVP 时被冷却剩余时间抬高（上限 8s） |
| 思考预算 | `ENABLE_THINKING`/`MAX_THINKING`/`MAX_THINKING_MODEL_LEVELS`、`reasoning_effort` → `thinkingBudget` | 上限 24576；`include_thoughts` 与 `expose_reasoning` 联动 |
| prefill 修正 | 新世代模型不接受以 assistant 回合结尾；`PREFILL_FIX` 改写成 user 续写指令 | 流式时必须过滤模型回显的 prefill 文本（`PREFILL_FIX_STRIP_ECHO`） |
| 缓存 | 同 key 可存多份响应，取用时按 FIFO 取第一份未过期的 | 命中即消费（`get_and_remove`），避免重复回放同一响应 |
| 可观测 | 每个请求一个 `request_report`（contextvar），日志自动带上 request_id/path/model | `DEBUG_MODE` 时把完整请求/响应落盘（有总大小上限） |
| 面板 | 23 条 `/api/*`：配置热更新、密钥检测进度、日志、统计、调试抓包、部署信息 | 会话 Cookie 由 `WEB_PASSWORD` 派生 HMAC，12h / 记住我 N 天 |
| Vertex | 服务账号 JWT → OAuth token → 区域端点；或 express 模式用 API Key | 与 AI Studio 路径共用同一套编排 |

## 5. 配置与持久化

- 全部配置来自环境变量（无 `.env` 自动加载），`app/config/schema.py` 用 `SettingSpec` 表驱动：
  `kind`（bool/int/float/str/list/dict/set/object）、`persist`、`min/max` 钳制；
- `settings.json` 只持久化 43 个白名单键（`ENABLE_STORAGE=true` 时），写临时文件后 `os.replace`；
- 非持久化项（密码、密钥、凭证、白名单等）永不落盘。

## 6. 原实现的痛点（重构动因）

1. **单线程事件循环 + 大量同步解析**：SSE 逐块 JSON 解析、日志格式化在热路径上，高并发时 CPU 打满。
2. **状态散落在模块级全局变量**（`route_runtime`、`api_stats_manager`、`log_manager`），初始化顺序脆弱，
   测试必须靠 `SKIP_CHECK_API_KEY` 之类的开关绕开启动探测。
3. **协议转换代码重复**：OpenAI / Claude / Responses 三套各自实现一遍「Gemini 响应 → 目标协议」。
4. **伪流式/缓存命中的 SSE 直接 `yield` dict**，在真实网关下会抛 `TypeError`。
5. **部署依赖 Python 运行时**：镜像 ~200MB、启动慢，且 `google-genai`/`httpx` 版本漂移会改变行为。

## 7. Go 重构的取舍

| 维度 | 决策 | 理由 |
| --- | --- | --- |
| 并发 | goroutine + `context`，保留「批次并发、首个成功即返回」语义 | 与 asyncio 语义等价，但无 GIL、无事件循环饥饿 |
| HTTP | 只用标准库 `net/http`（HTTP/2、gzip/deflate 透明解压自实现） | 零第三方依赖，镜像可做到 ~20MB（静态二进制 + slim 基础镜像） |
| 状态 | 显式依赖注入（`app.App` → `Runtime` → `Handler`），单例仍保留但可替换 | 去掉初始化顺序耦合，测试可直接装配 |
| 协议 | 统一「Gemini 响应 → 中间表示 → 各协议编码」 | 消除三套重复转换 |
| 前端 | 不重写，`go:embed` 打包 Python 项目已构建的产物 | 面板不是重构目标，避免回归 |
| 兼容 | 配置键、日志文案、错误消息、`settings.json` 逐字节对齐 | 可直接复用原项目的测试断言与运维习惯 |

详细落地见 `docs/DESIGN.md`（包映射与约定）、`docs/PORTING.md`（移植规则）、
各包说明（`HANDLERS`/`ORCHESTRATOR`/`DASHBOARD`/`VERTEX`）与 `docs/PARITY.md`（对齐验证）。
