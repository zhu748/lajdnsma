# DASHBOARD —— 管理面板 API（`internal/dashboard`）

Python 侧 `app/api/dashboard/*` + `app/utils/deploy_info.py` 的 1:1 Go 移植。
路由、JSON 字段名、中文日志与错误文案均与 Python 逐字一致；路由前缀集中在
`dashboard.Prefix = "/api"` 一个常量里，`Register` 用它拼出全部路径。

## 文件映射

| Python | Go | 说明 |
| --- | --- | --- |
| `app/api/dashboard/runtime.py` | `internal/dashboard/dashboard.go` | `Handler` / `Deps` / `Register` / 错误与 JSON 工具 |
| `app/api/dashboard/auth.py` | `internal/dashboard/auth.go` | 会话签名令牌、Cookie 属性、`RequireBodyPassword` |
| `app/api/dashboard/session.py` | `internal/dashboard/session.go` | `/auth/login`、`/auth/logout`、`/auth/session` |
| `app/api/dashboard/api_keys.py` | `internal/dashboard/api_keys.go` | 密钥检测、进度、导出、清除、详情、启用 |
| `app/api/dashboard/config_updates.py` | `internal/dashboard/config_updates.go` | `CONFIG_HANDLERS` 注册表 + `/update-config` |
| `app/api/dashboard/model_mapping.py` | `internal/dashboard/model_mapping.go` | Responses / Claude 模型映射校验与更新 |
| `app/api/dashboard/debug.py` | `internal/dashboard/debug.go` | 抓包记录列表 / 单条下载 / 打包下载 / 清空 / 删除 |
| `app/api/dashboard/deploy.py` + `app/utils/deploy_info.py` | `internal/dashboard/deploy.go` | 部署信息、GitHub 上游比对、token 优先级 |
| `app/api/dashboard/stats.py` | `internal/dashboard/stats.go` | 面板聚合数据、重置统计、清空日志、运行中请求、日志 feed |
| `app/utils/logging.py`（`get_log_feed` / `clear_all_logs`） | 复用 `internal/logging` | `GetFeed` / `ClearAll` |
| `app/utils/stats.py`（`get_api_key_stats`） | 复用 `internal/stats` | `APIKeyStats` |
| `app/utils/api_key.py`（测试/清除助手） | 复用 `internal/keypool` | `TestAPIKey` / `ClearAllCooldowns` / `ClearAllBlocks` |
| `app/utils/deploy_info.py` | `internal/dashboard/deploy.go` | 同上（缓存、token、mask 全在 `deployInfo` 上） |

## 路由表（23 条，方法 + 路径与 FastAPI 一致）

| 方法 | 路径 | 鉴权 | Python 源 |
| --- | --- | --- | --- |
| POST | `/api/test-api-keys` | body password | api_keys.py |
| GET | `/api/test-api-keys/progress` | token | api_keys.py |
| POST | `/api/clear-invalid-api-keys` | body password | api_keys.py |
| POST | `/api/export-valid-api-keys` | body password | api_keys.py |
| POST | `/api/api-key-detail` | body password | api_keys.py |
| POST | `/api/api-key-enable` | body password | api_keys.py |
| POST | `/api/update-config` | body password | config_updates.py |
| GET | `/api/debug/records` | token | debug.py |
| GET | `/api/debug/records/{request_id}/download` | token | debug.py |
| GET | `/api/debug/download-all` | token | debug.py |
| POST | `/api/debug/clear` | body password | debug.py |
| POST | `/api/debug/delete` | body password | debug.py |
| GET | `/api/deploy-info` | token | deploy.py |
| POST | `/api/update-responses-model-mapping` | body password | model_mapping.py |
| POST | `/api/update-claude-model-mapping` | body password | model_mapping.py |
| POST | `/api/auth/login` | 无 | session.py |
| POST | `/api/auth/logout` | 无 | session.py |
| GET | `/api/auth/session` | 无 | session.py |
| GET | `/api/dashboard-data` | token | stats.py |
| POST | `/api/reset-stats` | body password | stats.py |
| POST | `/api/clear-logs` | body password | stats.py |
| GET | `/api/runtime-data` | token | stats.py |
| GET | `/api/logs` | token | stats.py |

鉴权语义（`auth.py`）：

- **token**：`Authorization: Bearer <管理密码或会话令牌>` → `?password=` → 会话 Cookie
  `hajimi_session`。缺失 401 `Authentication required`，无效 401 `Authentication failed`。
- **body password**：JSON body 的 `password` 字段；也接受 Bearer 头与同源 Cookie。
  缺失 400 `缺少密码参数`，错误 401 `密码错误`，Cookie 过期 401 `会话已过期，请重新登录`，
  跨站 403 `跨站请求已被拒绝`，非字符串 422 `密码参数类型错误：应为字符串`。
- 会话令牌格式 `hjs1.<expires_at>.<nonce16hex>.<hmac_sha256_hex>`，签名密钥 =
  `sha256("hajimi-dashboard-session-v1:" + WEB_PASSWORD)`；`remember=false` 时 12 小时，
  否则 `max(1, DASHBOARD_SESSION_TTL_DAYS or 30)` 天。

## 公共 API

```go
const Prefix = "/api"

type Deps struct {
    Keys    *keypool.Pool
    Cache   *cache.Manager
    Active  *active.Manager
    Models  func() []string                                  // nil → gemini.GetAvailableModels()
    RefreshModels func(ctx context.Context, keys []string) error // nil → 只记日志
    PrepareCredentials func(raw string) ([]map[string]any, error) // nil → 503
    ReplaceCredentials func(prepared []map[string]any) error      // nil → 503
    CredentialCount func() int                                    // nil → 0
}

func New(deps Deps) *Handler
func (h *Handler) Register(mux *http.ServeMux)
func (h *Handler) RequireBodyPassword(next http.HandlerFunc) http.HandlerFunc
```

`Deps` 的前 5 个字段是任务书要求的稳定契约；后 3 个是 Go 侧缺少 vertex 包时的可选扩展
（`PrepareCredentials` / `ReplaceCredentials` / `CredentialCount`），不接线时
`/update-config` 的 `google_credentials_json` 分支返回 503 `凭证管理器尚未初始化`，
与 Python 里 `credential_manager is None` 的行为一致。

## 需要的接线（宿主侧）

1. **挂载路由**（`internal/web`）：

   ```go
   mux := http.NewServeMux()
   dash := dashboard.New(dashboard.Deps{
       Keys: pool, Cache: responseCache, Active: activeMgr,
       Models: func() []string { return gemini.GetAvailableModels() },
       RefreshModels: refreshModelsConfigCache, // Python: refresh_models_config_cache
   })
   dash.Register(mux)
   // web.Routes.Dashboard 挂在 "/api/"：
   routes.Dashboard = mux
   ```

   `internal/web` 已经把 `Routes.Dashboard` 注册到 `mux.Handle("/api/", …)`，
   面板路由本身不能再带 `/api` 前缀重复拼接 —— 直接传 `Register` 用的 mux 即可。

2. **共享实例**：
   - `Deps.Keys` 必须是处理请求用的同一个 `*keypool.Pool`（否则密钥启停、检测结果不可见）。
   - `Deps.Cache` / `Deps.Active` 必须是响应缓存与运行中请求管理器实例。
   - `logging.Default`、`stats.Default`、`observability.Default`、`debugcapture.DefaultStore`
     是包级单例，面板直接读取，无需注入；但 `keypool.Pool.SetStats(stats.Default)`
     必须已调用，`/dashboard-data` 的调用计数才有数据。
3. **Vertex 凭证**（可选）：把 `vertex` 包（待移植）的
   `prepare_json_credentials` / `replace_json_string_credentials` / `get_total_credentials`
   分别接到 `Deps.PrepareCredentials` / `ReplaceCredentials` / `CredentialCount`。
4. **刷新模型配置**：`Deps.RefreshModels` 对应 `refresh_models_config_cache()`，
   用于 `vertex_express_api_key` 与 `search_mode` 分支。
5. **配置持久化**：面板写配置后调用 `config.Save()`（已内含在 `/update-config` 的
   通用分支里）。Responses 和 Claude 模型映射通过 `config.UpdateAndSave` 在持久化成功后发布。`ENABLE_STORAGE=false` 时，配置只在内存中更新。
6. **日志保留**：`/logs` 用 `config.Get().LogRetentionHours` 计算 `retention_hours`。

## 与 Python 的已知差异（均已在代码注释标注）

1. **密钥标识**：Python 的 `format_key_id` 依赖进程内加盐的 `hash()`，重启即变；Go 用
   `redact.KeyID`（FNV-1a & 0xFFFFFF）稳定复现，面板刷新/重启后标识不变。
   `_resolve_key_by_id` 同时接受十进制与十六进制，两种口径都能命中。
2. **`gemini_api_keys` 合并顺序**：Python 用 `list(set(current + new))`（顺序随哈希随机），
   Go 用插入顺序去重，结果确定且等价。
3. **整型解析范围**：Python 是大整数，Go 限定在 int32 范围内（超出按"应为整数"拒绝）。
4. **Vertex 侧写**：`fake_streaming` / `fake_streaming_interval` 的 `app_config.update_config`
   在 Go 里即 `config.Update`，日志文案保持一致（"已同步更新Vertex中的…"）。
5. **密钥检测**。`/test-api-keys/progress` 的 `unverified` 统计暂未确认的密钥。这些密钥保留原状态。模型列表探测与生成请求的冷却和禁用状态各自独立。`/api-key-enable` 只清除指定密钥的失败状态。
6. **日志合并**：Python 面板合并 `log_manager` 与 `vertex_log_manager` 两路日志，
   Go 目前只有一路 `logging.Default`。
7. **ZIP 打包**：`/debug/download-all` 交给 `debugcapture.Store.BuildZipArchive`，
   Go 侧直接返回文件流（无 Python 的 BackgroundTask 删除临时文件）。

## 测试

`internal/dashboard/*_test.go`（表驱动，纯逻辑 + httptest，无外网）：

| 文件 | 覆盖 |
| --- | --- |
| `dashboard_test.go` | 路由挂载、`RequireBodyPassword` 全分支、Python 值渲染助手 |
| `config_updates_test.go` | `/update-config` 分发与全部中文校验文案、凭证桩、token 清除 |
| `deploy_test.go` | GitHub 桩（identical/behind/404/403/401/500）、60s 缓存 + 10s 最小间隔、token 优先级、mask、文件落盘 0600 |
| `session_test.go` | TTL、令牌签发/校验/过期、Cookie 属性、登录/登出/探测、跨站拒绝 |
| `model_mapping_test.go` | 映射校验 7 例、Responses/Claude 端点 |
| `api_keys_test.go` | 密钥标识解析、详情、启用、导出、清除、检测冲突、debug 入参校验 |
| `stats_test.go` | `/logs` 分页与 gap、summary 白名单、全量字段、`/runtime-data`、重置与清空 |

运行：

```bash
export PATH=$PATH:/usr/local/go/bin
cd lajdnsma-go && gofmt -w internal/dashboard && go build ./internal/dashboard/ \
  && go vet ./internal/dashboard/ && go test ./internal/dashboard/
```
