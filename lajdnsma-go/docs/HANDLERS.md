# internal/handlers — HTTP 入口层

对应 Python 侧 `app/api/*_routes.py`。这一层只做三件事：**鉴权**、**解析请求**、
**把编排层结果写成 HTTP 响应**；真正的业务在 `internal/orchestrator`。

## 鉴权顺序

Python 用 FastAPI 依赖链 `Depends(custom_verify_password)` + `Depends(route_runtime.verify_user_agent)`，
顺序固定为**先密码、后 User-Agent**。Go 侧在 `(*Handler).authorize` 中复刻：

1. `PUBLIC_MODE=true` 直接放行；
2. 否则取客户端密钥（优先级 `x-api-key` > `x-goog-api-key` > `?key` > `Authorization: Bearer`），
   与 `PASSWORD` 常量时间比较，失败 → `401 {"detail":"Unauthorized: Invalid token"}`；
3. `WHITELIST_USER_AGENT` 非空时按 fnmatch 匹配，失败 → `403 {"detail":"Not allowed client"}`。

## 路由与处理器

| 路由 | 处理器 | Python 对应 |
| --- | --- | --- |
| `POST /v1/chat/completions`、`/chat/completions` | `ChatCompletions` | `chat_routes.py` |
| `POST /aistudio/chat/completions` | `AIStudioChat` | `chat_routes.py` |
| `POST /vertex/chat/completions` | `VertexChat` | `chat_routes.py` |
| `POST /v1/responses`、`/responses` | `Responses` | `protocol_routes.py` |
| `POST /v1/messages` 等 6 个变体 | `ClaudeMessages` | `protocol_routes.py` |
| `POST /{ver}/models/{model}:{action}`、`/gemini/{ver}/models/...` | `GeminiGenerate` | `protocol_routes.py` |
| `GET /v1/models`、`/models`、`/aistudio/models`、`/vertex/models`、`/claude/v1/models`、`/anthropic/v1/models` | `Models` | `model_routes.py` |
| `GET /v1beta/models`、`/gemini/v1beta/models`、`/gemini/v1/models` | `GeminiNativeModels` | `model_routes.py` |
| `POST /v1/embeddings` | `Embeddings` | `embedding_routes.py` |
| `POST /api/vector/query`、`/api/vector/insert` | `VectorQuery`、`VectorInsert` | `embedding_routes.py` |

路由表本身在 `internal/web`，处理器由 `cmd/hajimi` 装配后注入 `web.Routes`。

## 请求解析

`ParseChatRequest` 复刻 `Union[ChatCompletionRequest, AIRequest]` 的分派：

- 含 `payload` 字段或 `format_type == "gemini"` → Gemini 原生格式（`core.NewGeminiRequest`）；
- 否则 → OpenAI 格式，`messages` 必须是对象数组（`core.ChatCompletionRequest`）。

校验失败返回 FastAPI 形状的 422：

```json
{"detail": [{"type": "missing", "loc": ["body", "model"], "msg": "Field required", "input": null}]}
```

Gemini 原生路径（`GeminiGenerate`）的判定顺序与 Python 一致：

1. `api_version` 必须是 `v1` / `v1beta` / `v1alpha`，否则 `400 {"detail":"无效的 Gemini API 版本"}`；
2. 路径末段必须形如 `model:generateContent` 或 `model:streamGenerateContent`，
   否则 `400 {"detail":"无效的请求路径"}`；
3. 去掉 `models/` 前缀，`stream` 由 action 决定，`key` / `alt` 查询参数忽略。

## 接口限流

生成和向量端点在 HTTP 入口共用限流器。每个 IP 使用一个日计数和各接口类型的分钟计数。同一协议的路径别名共用分钟计数。通过反向代理部署时，可用 `TRUSTED_PROXIES` 指定受信任代理的 IP 或 CIDR。

## 模型列表

`filterModels` 复刻 `model_handlers.filter_model_names`：

- `WHITELIST_MODELS` 非空 → 只保留白名单成员（保持上游顺序）；
- 否则剔除 `BLOCKED_MODELS`。

`BuildAistudioModelList` 的条目固定为
`{"id": ..., "object": "model", "created": 1678888888, "owned_by": "organization-owner"}`；
`buildClaudeModelList` 优先返回别名（不含 `*` 且目标可用），否则退回默认模型或完整列表，
响应形状为 `{"data":[{type,id,display_name,created_at}],"has_more":false,"first_id":...,"last_id":...}`。

通用模型列表依次识别 Gemini 原生、Claude 和 OpenAI 兼容请求。Claude 与 OpenAI 目录根据 `ENABLE_VERTEX` 选择生成后端。Gemini 原生目录透传 `pageSize` 和 `pageToken`。启动时另行遍历全部 AI Studio 模型页，完整读取后发布目录。

## 错误映射

| 场景 | 响应 |
| --- | --- |
| 密码错误 | `401 {"detail":"Unauthorized: Invalid token"}` |
| User-Agent 不在白名单 | `403 {"detail":"Not allowed client"}` |
| 请求体超限（>50MB） | `413 {"error":{"message":"Request body too large.","type":"invalid_request_error"}}` |
| 参数校验失败 | `422 {"detail":[...]}` |
| 无可用密钥（模型列表） | `401 {"detail":"No valid API keys available."}` |
| 无可用密钥（向量接口） | `503 {"detail":"Service is still initializing (no API keys loaded), please retry shortly"}` |
| 未预期异常 | `500 {"detail":"Internal Server Error. Please retry later."}` |

## 测试

`internal/handlers/handlers_test.go` 用假 Runtime 覆盖：鉴权顺序、422 形状、
Gemini 路径解析（版本/动作/`models/` 前缀）、模型列表过滤与别名、向量接口无密钥分支。
