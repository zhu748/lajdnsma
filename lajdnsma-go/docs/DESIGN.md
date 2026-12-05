# lajdnsma-go — Go 重构设计

> 迁移历史文档。文中的 Python 路径和命令对应[迁移前的基线提交](https://github.com/zhu748/lajdnsma/tree/bfe2ebbeb9efe7b3b694e6e05248acd839ea7ecf)。当前构建和验证方式见仓库 README。

本目录是 `lajdnsma/`（HAJIMI：FastAPI + Vue 的 Gemini/AI Studio 代理）的 Go 语言重写。
目标：**行为对齐**（路由、错误语义、中文日志文案、配置键名、持久化文件格式与 Python 版一致），
运行模型从 asyncio 单进程换成 goroutine，HTTP 层只依赖 Go 标准库（零第三方依赖）。

## 模块映射（Python → Go）

| Python | Go 包 | 说明 |
| --- | --- | --- |
| `app/config/{settings,schema,persistence,safety}.py` | `internal/config` | 环境变量解析、设置快照（`config.Get()` 返回不可变快照，`config.Update` 复制后替换）、`settings.json` 持久化白名单、`SAFETY_MODE` |
| `app/observability/redaction.py` | `internal/redact` | 日志脱敏、key#id 格式化 |
| `app/utils/stealth.py` | `internal/stealth` | 请求头、随机 ID、full-jitter 退避 |
| `app/utils/logging.py` | `internal/logging` | 200 条面板日志 + 1000 条 feed、格式化行 |
| `app/utils/stats.py` | `internal/stats` | 计数器、分钟桶、per-key RPM 滑动窗口 |
| `app/utils/{api_key,api_key_selection,pvp}.py` | `internal/keypool` | 密钥池（fill/polling）、冷却、401/403 永久禁用登记、PVP |
| `app/utils/{http_client,sse}.py` | `internal/httpx` | 共享 HTTP 客户端（连接 10s / 读空闲 300s）、SSE 解析 |
| `app/utils/cache.py` | `internal/cache` | 响应缓存（同一 cache_key 多条）、xxhash 风格字段哈希（FNV-1a 64） |
| `app/utils/{error_handling,errors,empty_response,retry_state}.py`、`app/api/retry_engine.py` | `internal/upstreamerr`、`internal/retry` | 上游错误分类/文案、错误响应体、重试循环状态 |
| `app/utils/{rate_limiting,auth}.py` | `internal/ratelimit`、`internal/auth` | 滥用保护、密码校验 |
| `app/services/gemini*.py`、`app/utils/{thinking,chat_requests,model_mapping,protocol_*}.py`、`app/features/prefill` | `internal/gemini`、`internal/protocol/*` | 请求转换、思考预算、prefill 回显过滤、OpenAI/Anthropic/Responses 协议 |
| `app/api/*`（orchestrator、batch runner、stream handlers） | `internal/orchestrator` | 多密钥并发批次、首成功即返回、伪流式、非流式保活 |
| `app/observability/{request_params,payload_inspector,debug_capture}`、`app/utils/{request_registry,request_reporting,upstream_reporting}.py` | `internal/observability` | 请求报告、调试抓包 |
| `app/api/dashboard/*`、`app/utils/deploy_info.py` | `internal/dashboard` | 面板 API（`/api/*`） |
| `app/vertex/*` | `internal/vertex` | Vertex AI 直连 |
| `app/services/embedding.py`、`app/api/embedding_*` | `internal/embedding` | 向量接口 |
| `app/main.py`、`app/middleware.py`、`app/api/*_routes.py` | `internal/web`、`cmd/hajimi` | 路由、中间件、启动流程 |

## 约定

- 配置键名、日志文案（中文）、错误消息与 Python 版逐字一致，便于对照 `tests/` 的断言。
- 日志：`logging.Info(ctx, msg, kv...)`，`kv` 为交替的键值；`ctx` 中若带有 observability 报告则自动合并 request_id/path/model/attempt_id。
- 密钥 ID：`redact.KeyID(key)`（`hash & 0xFFFFFF`，与 Python 一样仅进程内稳定）。
- 缓存键：FNV-1a 64，字段哈希规则与 Python `_hash_field` 相同（name + 8 字节长度 + canonical JSON），仅散列函数不同。
- 时间：日志时间戳使用 `TZ`（默认 `Asia/Shanghai`）。
