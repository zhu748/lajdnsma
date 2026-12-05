# lajdnsma-go 移植约定（给所有贡献者 / 子代理）

> 迁移历史文档。文中的 Python 路径和命令对应[迁移前的基线提交](https://github.com/zhu748/lajdnsma/tree/bfe2ebbeb9efe7b3b694e6e05248acd839ea7ecf)。当前构建和验证方式见仓库 README。

本目录是 Python 项目（仓库根目录）（HAJIMI Gemini API Proxy，FastAPI）的 Go 重写。
目标：**行为级 1:1 移植**——相同的路由、相同的配置键、相同的中文日志与错误文案、相同的响应 JSON 结构。

## 构建与测试

```bash
export PATH=$PATH:/usr/local/go/bin
cd lajdnsma-go
gofmt -w internal cmd   # CI 使用 Go 1.24 的 gofmt；写法需保证更高版本的 gofmt 结果相同
go build ./... && go vet ./...
go test ./...
```

- Go 1.24+，模块名 `lajdnsma-go`，**零第三方依赖**（只用标准库）。
- 只修改分配给你的包目录（`internal/<pkg>/`）及其 `_test.go`。需要改共享包时不要直接改，在结果里说明。

## 包映射（Python → Go）

| Python | Go | 说明 |
| --- | --- | --- |
| app/config/* | internal/config | Settings（atomic 快照，`config.Get()`/`config.Update(fn)`/`config.Save()`） |
| app/utils/logging.py, request_registry.py | internal/logging | `logging.Infof(ctx, msg, kv...)`，kv 为交替 key/value |
| app/utils/stats.py | internal/stats | `stats.Default` |
| app/utils/rate_limiting.py | internal/ratelimit | |
| app/utils/auth.py | internal/auth | |
| app/utils/http_client.py, sse.py | internal/httpx | `httpx.Do(ctx, req, idleTimeout)`、`httpx.SSEReader` |
| app/utils/stealth.py | internal/stealth | 头部与随机 ID |
| app/observability/redaction.py | internal/redact | `redact.KeyID`、`redact.KeyHexID`、`redact.RedactLogText` |
| app/utils/cache.py | internal/cache | 响应缓存 + 缓存键哈希 |
| app/utils/error_handling.py, errors.py | internal/upstreamerr | 错误分类、客户端文案、错误响应体 |
| app/utils/api_key.py, api_key_selection.py, pvp.py | internal/keypool | 密钥池、冷却、选择、PVP |
| app/models/schemas.py, services/gemini_response.py, utils/sse.py | internal/core | `core.Request`、`core.GeminiResponse`、JSON/SSE 工具 |
| app/services/gemini.py, gemini_payload.py, thinking.py, model_loader.py | internal/gemini | 上游客户端 |
| app/features/prefill/*, services/gemini_messages.py, utils/chat_requests.py, request_format.py | internal/gemini | 请求规整 |
| app/utils/response.py, protocol_*.py, tool_deltas.py, gemini_response_processing.py | internal/protocol/openai | OpenAI 兼容转换 |
| app/utils/anthropic_*.py | internal/protocol/anthropic | Claude/Anthropic 转换 |
| app/utils/responses_*.py | internal/protocol/responses | OpenAI Responses 转换 |
| app/observability/*, utils/request_params/*, request_reporting.py, upstream_reporting.py | internal/observability | 请求登记、调试捕获 |
| app/api/*（编排、批处理、流式） | internal/orchestrator | 重试循环与请求处理 |
| app/api/dashboard/*, utils/deploy_info.py | internal/dashboard | 管理面板 API |
| app/vertex/* | internal/vertex | Vertex AI 后端 |
| app/api/embedding_*, services/embedding.py | internal/embedding | 向量接口 |
| app/main.py, middleware.py, routes | internal/web, cmd/hajimi | HTTP 入口 |

## 编码规则

1. **先读 Python 源码再写**：每个函数对应一个 Go 函数，文件头注释写明对应 Python 文件。不要"改进"行为；可疑之处照搬并加注释。
2. **JSON 一律 `map[string]any` / `[]any`**：入站请求体与上游响应体保持通用结构（Python 侧就是 dict）。用 `core.AsMap/AsSlice/AsString/AsFloat/AsInt/GetMap/GetSlice/GetString` 安全取值，数字统一 `float64`。输出用 `core.MarshalJSON`（不转义 HTML/非 ASCII）。
3. **可选值用指针**（`*int`、`*float64`、`*bool`）区分"未提供"与零值；Python 的 `None` ↔ Go `nil`，序列化时用 `omitempty` 或显式 `nil` 保持与 Python 一致的键存在性。
4. **日志文案逐字照搬**（含中文、标点、占位符）。用 `logging.Infof/Warnf/Errorf(ctx, msg, kv...)`；kv 里放结构化字段（`"key", redact.KeyID(key)`、`"status_code", code`、`"event", "..."` 等，对应 Python `extra={...}`）。
5. **错误文案逐字照搬**。上游错误经 `keypool.HandleUpstreamError` / `upstreamerr.Handle` 得到客户端文案；协议错误体用 `upstreamerr.OpenAIErrorResponse` 等。
6. **上下文**：所有可能等待的函数第一个参数 `ctx context.Context`；日志从 ctx 取 request_id（`logging.WithReport`）。
7. **并发**：共享状态用 `sync.Mutex`；不要用 `init()` 副作用；全局单例只放在明确的地方（如 `stats.Default`）。
8. **ID 生成**统一用 `stealth.Gen*`；随机数用 `crypto/rand`（`stealth.FullJitterBackoff`）。
9. **测试**：每个包至少一个 `_test.go`，覆盖主路径 + 边界（空响应、缺字段、工具调用、思考内容）。有 Python 可对照的，用 Python 生成固定输入输出对作为用例（在测试注释里说明来源）。
10. 不要引入第三方依赖；不要使用 `interface{}` 以外的泛型黑魔法；保持 `go vet` 干净。
