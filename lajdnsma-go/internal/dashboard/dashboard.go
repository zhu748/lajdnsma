// Package dashboard 对应 app/api/dashboard/*：管理面板 API（/api 前缀）。
//
// 路由表见 Register，端点实现按 Python 子模块一一拆分：
//
//	runtime.py       -> dashboard.go（Handler / Deps / Register）
//	auth.py          -> auth.go
//	session.py       -> session.go
//	api_keys.py      -> api_keys.go
//	config_updates.py-> config_updates.go
//	model_mapping.py -> model_mapping.go
//	deploy.py +
//	utils/deploy_info.py -> deploy.go
//	debug.py         -> debug.go
//	stats.py         -> stats.go
//
// 所有写接口都要求 JSON body 里的 password 字段（RequireBodyPassword），GET
// 接口接受 Authorization: Bearer、?password= 或同源 HttpOnly 会话 Cookie。
package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/active"
	"lajdnsma-go/internal/cache"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/web"
)

// Prefix 是面板路由前缀，对应 Python 的 APIRouter(prefix="/api")。
// 路由的挂载决策集中在这一个常量上：Register 用它拼出全部路径，
// 调用方只需把 Handler 挂到同一个前缀下（internal/web 挂 "/api/"）。
const Prefix = "/api"

// Deps 是面板端点的运行时依赖，对应 init_dashboard_router 注入的全局引用。
type Deps struct {
	Keys   *keypool.Pool
	Cache  *cache.Manager
	Active *active.Manager
	// Models 返回可用模型列表；为 nil 时读取 gemini.GetAvailableModels()。
	Models func() []string
	// RefreshModels 刷新模型配置（Python: refresh_models_config_cache）；
	// 为 nil 时按失败处理（只写日志，不改变配置）。
	RefreshModels func(ctx context.Context, keys []string) error
	// RefreshVertexModels 刷新独立的 Vertex 模型目录。
	RefreshVertexModels func(context.Context) bool
	// PrepareCredentials 校验并规范化 Google 凭证 JSON
	// （Python: prepare_json_credentials）；为 nil 时 /update-config 的
	// google_credentials_json 返回 503（凭证管理器尚未初始化）。
	PrepareCredentials func(raw string) ([]map[string]any, error)

	// CredentialCount 返回 Vertex 凭证数量（Python: credential_manager.
	// get_total_credentials）；为 nil 时按 0 处理。
	CredentialCount func() int
	// ReplaceCredentials 用校验后的 JSON 凭证替换当前凭证
	// （Python: credential_manager.replace_json_string_credentials）；
	// 为 nil 时 /update-config 的 google_credentials_json 返回 503。
	ReplaceCredentials func(prepared []map[string]any) error
}

// Handler 是面板 API 的处理器集合。
type Handler struct {
	keyUpdateMu        sync.Mutex
	credentialUpdateMu sync.Mutex
	deps               Deps
	progress           *testProgress
	deploy             *deployInfo
	updates            map[string]configHandler
}

// New 创建面板 Handler。Keys 为 nil 时创建一个空池，避免端点 panic。
func New(deps Deps) *Handler {
	if deps.Keys == nil {
		deps.Keys = keypool.New()
	}
	h := &Handler{deps: deps, progress: newTestProgress(), deploy: defaultDeploy}
	h.updates = h.configHandlers()
	return h
}

// Register 把全部面板路由挂到 mux 上（方法 + 路径与 Python 完全一致）。
func (h *Handler) Register(mux *http.ServeMux) {
	post := func(path string, fn http.HandlerFunc) {
		mux.HandleFunc("POST "+Prefix+path, fn)
	}
	get := func(path string, fn http.HandlerFunc) {
		mux.HandleFunc("GET "+Prefix+path, fn)
	}

	// api_keys.py
	post("/test-api-keys", h.protected(h.handleTestAPIKeys))
	get("/test-api-keys/progress", h.tokenProtected(h.handleTestAPIKeysProgress))
	post("/clear-invalid-api-keys", h.protected(h.handleClearInvalidAPIKeys))
	post("/export-valid-api-keys", h.protected(h.handleExportValidAPIKeys))
	post("/api-key-detail", h.protected(h.handleAPIKeyDetail))
	post("/api-key-enable", h.protected(h.handleAPIKeyEnable))

	// config_updates.py
	post("/update-config", h.protected(h.handleUpdateConfig))

	// debug.py
	get("/debug/records", h.tokenProtected(h.handleDebugRecords))
	get("/debug/records/{request_id}/download", h.tokenProtected(h.handleDebugRecordDownload))
	get("/debug/download-all", h.tokenProtected(h.handleDebugDownloadAll))
	post("/debug/clear", h.protected(h.handleDebugClear))
	post("/debug/delete", h.protected(h.handleDebugDelete))

	// deploy.py
	get("/deploy-info", h.tokenProtected(h.handleDeployInfo))

	// model_mapping.py
	post("/update-responses-model-mapping", h.protected(h.handleUpdateResponsesModelMapping))
	post("/update-claude-model-mapping", h.protected(h.handleUpdateClaudeModelMapping))

	// session.py
	post("/auth/login", plain(h.handleLogin))
	post("/auth/logout", plain(h.handleLogout))
	get("/auth/session", plain(h.handleSession))

	// stats.py
	get("/dashboard-data", h.tokenProtected(h.handleDashboardData))
	post("/reset-stats", h.protected(h.handleResetStats))
	post("/clear-logs", h.protected(h.handleClearLogs))
	get("/runtime-data", h.tokenProtected(h.handleRuntimeData))
	get("/logs", h.tokenProtected(h.handleLogs))
}

// ---- 端点包装 ----

// bodyEndpoint 是已通过 RequireBodyPassword 的写接口。
type bodyEndpoint func(w http.ResponseWriter, r *http.Request, body map[string]any) error

// protected 包装写接口：先校验 body password，再执行端点。
func (h *Handler) protected(fn bodyEndpoint) http.HandlerFunc {
	return h.RequireBodyPassword(func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r, bodyFrom(r)); err != nil {
			writeAPIFailure(w, err)
		}
	})
}

// tokenProtected 包装 GET 接口：要求 Bearer / ?password= / 会话 Cookie。
func (h *Handler) tokenProtected(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h.requireDashboardToken(r); err != nil {
			writeAPIFailure(w, err)
			return
		}
		fn(w, r)
	}
}

// plain 包装无鉴权端点（/auth/*）。
func plain(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			writeAPIFailure(w, err)
		}
	}
}

// ---- 错误与响应 ----

// apiError 对应 FastAPI 的 HTTPException：响应体固定为 {"detail": ...}。
type apiError struct {
	status int
	detail any
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%v", e.detail)
}

// httpError 构造带字符串 detail 的 HTTPException。
func httpError(status int, detail string) *apiError {
	return &apiError{status: status, detail: detail}
}

// writeJSON 输出 JSON 响应（不转义 HTML，与 Python json.dumps 一致）。
func writeJSON(w http.ResponseWriter, status int, payload any) {
	b, err := core.MarshalJSON(payload)
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("Internal Server Error"))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// writeAPIFailure 把 error 渲染成 FastAPI 风格的错误响应。
// 未包装的普通错误按 Starlette 的未处理异常处理（500 纯文本）。
func writeAPIFailure(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeJSON(w, ae.status, map[string]any{"detail": ae.detail})
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	_, _ = w.Write([]byte("Internal Server Error"))
}

// validationItem 是 FastAPI RequestValidationError 的单项结构。
type validationItem struct {
	Type  string         `json:"type"`
	Loc   []any          `json:"loc"`
	Msg   string         `json:"msg"`
	Input any            `json:"input"`
	Ctx   map[string]any `json:"ctx,omitempty"`
}

// writeValidationError 输出 FastAPI 校验错误数组（422）。
func writeValidationError(w http.ResponseWriter, items ...validationItem) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": items})
}

// ---- 请求体 ----

type bodyContextKey struct{}

type bodyRawContextKey struct{}

// bodyFrom 取出 RequireBodyPassword 解析好的 JSON body。
func bodyFrom(r *http.Request) map[string]any {
	if v, ok := r.Context().Value(bodyContextKey{}).(map[string]any); ok {
		return v
	}
	return map[string]any{}
}

// withBody 把解析好的 JSON body 放进请求上下文。
func withBody(r *http.Request, body map[string]any, raw []byte) context.Context {
	ctx := context.WithValue(r.Context(), bodyContextKey{}, body)
	return context.WithValue(ctx, bodyRawContextKey{}, raw)
}

// bodyRaw 返回本次请求的原始 JSON 字节（readJSONObject 存入）；不存在时返回 nil。
// 别名表的键序有语义，而 map 不保序，只能回到原始 JSON 里取。
func bodyRaw(r *http.Request) []byte {
	raw, _ := r.Context().Value(bodyRawContextKey{}).([]byte)
	return raw
}

// bodyRawFromContext 从请求上下文里取原始 JSON 字节；configHandler 只拿到 ctx，
// 取键序时用它。不存在时返回 nil。
func bodyRawFromContext(ctx context.Context) []byte {
	raw, _ := ctx.Value(bodyRawContextKey{}).([]byte)
	return raw
}

// jsonFieldRaw 取原始 JSON 里某个顶层字段的原始片段；字段不存在或不是对象时返回 nil。
func jsonFieldRaw(raw []byte, name string) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil
	}
	return top[name]
}

// readJSONObject 解析请求体为 JSON 对象；失败时已写出 FastAPI 形状的 422。
// Python 对应 FastAPI 对 `body: dict` 的校验。
func readJSONObject(w http.ResponseWriter, r *http.Request) (map[string]any, []byte, bool) {
	raw, ok := web.ReadBody(w, r)
	if !ok {
		return nil, nil, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		writeValidationError(w, validationItem{
			Type: "missing", Loc: []any{"body"}, Msg: "Field required", Input: nil,
		})
		return nil, nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		writeValidationError(w, validationItem{
			Type: "json_invalid", Loc: []any{"body", 0}, Msg: "JSON decode error",
			Input: map[string]any{}, Ctx: map[string]any{"error": err.Error()},
		})
		return nil, nil, false
	}
	object, ok := value.(map[string]any)
	if !ok {
		writeValidationError(w, validationItem{
			Type: "dict_type", Loc: []any{"body"},
			Msg: "Input should be a valid dictionary", Input: value,
		})
		return nil, nil, false
	}
	return object, raw, true
}

// ---- 查询参数（FastAPI Query 校验形状）----

// queryInt 解析整型查询参数，越界/格式错误时写出 FastAPI 形状的 422。
func queryInt(w http.ResponseWriter, r *http.Request, name string, def int64, min *int64) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		writeValidationError(w, validationItem{
			Type: "int_parsing", Loc: []any{"query", name},
			Msg: "Input should be a valid integer, unable to parse string as an integer", Input: raw,
		})
		return 0, false
	}
	if min != nil && value < *min {
		writeValidationError(w, validationItem{
			Type: "greater_than_equal", Loc: []any{"query", name},
			Msg:   fmt.Sprintf("Input should be greater than or equal to %d", *min),
			Input: raw, Ctx: map[string]any{"ge": *min},
		})
		return 0, false
	}
	return value, true
}

// queryBool 解析布尔查询参数（pydantic 的宽松布尔解析）。
func queryBool(w http.ResponseWriter, r *http.Request, name string, def bool) (bool, bool) {
	raw, present := r.URL.Query()[name]
	if !present || len(raw) == 0 || raw[0] == "" {
		return def, true
	}
	value := strings.ToLower(strings.TrimSpace(raw[0]))
	switch value {
	case "true", "1", "yes", "on", "t", "y":
		return true, true
	case "false", "0", "no", "off", "f", "n":
		return false, true
	}
	writeValidationError(w, validationItem{
		Type: "bool_parsing", Loc: []any{"query", name},
		Msg: "Input should be a valid boolean, unable to interpret input", Input: raw[0],
	})
	return false, false
}

// queryLiteral 校验枚举查询参数（Python: Literal[...]）。
func queryLiteral(w http.ResponseWriter, r *http.Request, name, def string, allowed []string) (string, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	for _, candidate := range allowed {
		if raw == candidate {
			return raw, true
		}
	}
	quoted := make([]string, 0, len(allowed))
	for _, candidate := range allowed {
		quoted = append(quoted, "'"+candidate+"'")
	}
	expected := strings.Join(quoted, " or ")
	if len(quoted) > 2 {
		expected = strings.Join(quoted[:len(quoted)-1], ", ") + " or " + quoted[len(quoted)-1]
	}
	writeValidationError(w, validationItem{
		Type: "literal_error", Loc: []any{"query", name},
		Msg: "Input should be " + expected, Input: raw,
		Ctx: map[string]any{"expected": expected},
	})
	return "", false
}

// ---- Python 值格式化 ----

// pyBool 渲染 Python 的 bool 字面量（日志里的 {value} 插值）。
func pyBool(v bool) string {
	if v {
		return "True"
	}
	return "False"
}

// pyFloat 渲染 Python 的 float repr（整数值补 ".0"，指数形式保持一致）。
func pyFloat(v float64) string {
	switch {
	case math.IsNaN(v):
		return "nan"
	case math.IsInf(v, 1):
		return "inf"
	case math.IsInf(v, -1):
		return "-inf"
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eEnN") {
		s += ".0"
	}
	return s
}

// pyTruthy 复刻 Python 的布尔求值（空串、0、空容器、None 为假）。
func pyTruthy(v any) bool {
	switch typed := v.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case json.Number:
		f, err := typed.Float64()
		return err == nil && f != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

// pyStr 近似 Python 的 str(value)。
func pyStr(v any) string {
	switch typed := v.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case bool:
		return pyBool(typed)
	case float64:
		return pyFloat(typed)
	case json.Number:
		return typed.String()
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	}
	return fmt.Sprintf("%v", v)
}

// pyISO 渲染带时区的 ISO 8601 时间（Python datetime.isoformat()）。
func pyISO(t time.Time) string {
	local := t
	layout := "2006-01-02T15:04:05"
	if local.Nanosecond() != 0 {
		layout += ".000000"
	}
	return local.Format(layout + "-07:00")
}

// formatMessage 复刻 Python str.format 的命名占位符替换。
func formatMessage(template string, pairs ...string) string {
	replacer := make([]string, 0, len(pairs))
	for i := 0; i+1 < len(pairs); i += 2 {
		replacer = append(replacer, "{"+pairs[i]+"}", pairs[i+1])
	}
	return strings.NewReplacer(replacer...).Replace(template)
}
