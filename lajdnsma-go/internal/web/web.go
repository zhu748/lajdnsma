// Package web 提供路由装配与全局中间件，对应 Python 侧 app/main.py 与 app/middleware.py。
//
// 路由处理函数由上层（orchestrator / dashboard）注入，本包只负责：
//   - 请求体大小限制（默认 50MB，对应 app/main.py MAX_REQUEST_BODY_BYTES）
//   - 响应头处理（移除 server/x-powered-by，写入 server: cloudflare）
//   - 可选 CORS（settings.ALLOWED_ORIGINS）
//   - /health、静态资源 /assets、控制台首页
//   - 未捕获异常统一 500
package web

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"
	"sync"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/upstreamerr"
)

// MaxRequestBodyBytes 对应 Python app/main.py 的 MAX_REQUEST_BODY_BYTES = 50MB。
const MaxRequestBodyBytes int64 = 50 * 1024 * 1024

// Routes 汇总各业务路由的处理函数；为 nil 的路由不会被注册。
type Routes struct {
	// 对话
	ChatCompletions    http.HandlerFunc // POST /v1/chat/completions, /chat/completions
	AIStudioChat       http.HandlerFunc // POST /aistudio/chat/completions
	VertexChat         http.HandlerFunc // POST /vertex/chat/completions
	Responses          http.HandlerFunc // POST /v1/responses, /responses
	ClaudeMessages     http.HandlerFunc // POST /messages 及其 /v1、/claude、/anthropic 变体
	GeminiGenerate     http.HandlerFunc // POST /{api_version}/models/{model:action} 与 /gemini/... 变体
	Models             http.HandlerFunc // GET /v1/models, /models, /aistudio/models, /vertex/models, claude 列表
	GeminiNativeModels http.HandlerFunc // GET /v1beta/models 等（透传上游）
	Embeddings         http.HandlerFunc // POST /v1/embeddings
	VectorQuery        http.HandlerFunc // POST /api/vector/query
	VectorInsert       http.HandlerFunc // POST /api/vector/insert
	VertexModels       http.HandlerFunc // GET /vertex/models

	// 控制台 API（前缀 /api）
	Dashboard http.Handler

	// 请求上报中间件（observability 包提供），可为 nil。
	ReportMiddleware func(http.Handler) http.Handler
}

// Options 路由装配参数。
type Options struct {
	// AllowedOrigins 对应 settings.ALLOWED_ORIGINS；为空则不启用 CORS。
	AllowedOrigins []string
	// DashboardURL 对应 settings.DASHBOARD_URL（不带斜杠，可为空 → "/"）。
	DashboardURL string
	// StaticDir 内置静态资源目录（含 index.html 与 assets/）；为空则使用内嵌 FS。
	StaticDir http.FileSystem
	// LogRetentionHours 透传给日志清理。
	LogRetentionHours float64
}

// New 构造根 http.Handler。
func New(routes Routes, opts Options) http.Handler {
	mux := http.NewServeMux()

	register := func(pattern string, h http.HandlerFunc) {
		if h != nil {
			mux.HandleFunc(pattern, h)
		}
	}

	mux.HandleFunc("GET /health", Health)

	register("POST /v1/chat/completions", routes.ChatCompletions)
	register("POST /chat/completions", routes.ChatCompletions)
	register("POST /aistudio/chat/completions", routes.AIStudioChat)
	register("POST /vertex/chat/completions", routes.VertexChat)
	register("POST /v1/responses", routes.Responses)
	register("POST /responses", routes.Responses)
	for _, p := range []string{
		"POST /v1/messages", "POST /messages",
		"POST /claude/v1/messages", "POST /claude/messages",
		"POST /anthropic/v1/messages", "POST /anthropic/messages",
	} {
		register(p, routes.ClaudeMessages)
	}
	// Gemini 原生路径：Python 侧注册了 "/{api_version}/models/{model_and_responseType:path}"
	// 与 "/gemini/{api_version}/models/{model_and_responseType:path}" 两条路由，但 Go 1.22
	// ServeMux 判定二者互相重叠（无法区分谁更具体）会 panic，因此改用统一兜底分发并手工填充
	// 路径参数，对外可见的路由集合与 Python 完全一致。
	geminiGenerate := routes.GeminiGenerate
	register("POST /v1/embeddings", routes.Embeddings)
	register("POST /api/vector/query", routes.VectorQuery)
	register("POST /api/vector/insert", routes.VectorInsert)

	register("GET /v1/models", routes.Models)
	register("GET /models", routes.Models)
	register("GET /aistudio/models", routes.Models)
	register("GET /vertex/models", routes.Models)
	register("GET /claude/v1/models", routes.Models)
	register("GET /anthropic/v1/models", routes.Models)
	for _, p := range []string{"/v1beta/models", "/gemini/v1beta/models", "/gemini/v1/models"} {
		register("GET "+p, routes.GeminiNativeModels)
	}

	if routes.Dashboard != nil {
		mux.Handle("/api/", routes.Dashboard)
	}

	// 静态资源与控制台首页。
	static := &staticHandler{fs: opts.StaticDir}
	mux.Handle("GET /assets/", static)
	mux.Handle("HEAD /assets/", static)

	// 控制台首页：仅 dashboard_path 精确匹配（Python main.py:290-296），自定义路径时 "/" 返回 404。
	dashboardPath := "/" + strings.Trim(opts.DashboardURL, "/")
	registerGatewayDocs(mux, dashboardPath)

	// Go 1.22 ServeMux 不允许 "GET /" 与 "/api/" 等无方法前缀模式共存，
	// 因此控制台首页通过“无匹配时回退”的方式挂载：仅当路径精确等于 dashboard_path 时返回 index.html。
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		// Gemini 原生接口：两条路径形态在此统一分发（见上方说明）。
		if geminiGenerate != nil {
			if apiVersion, modelAndAction, ok := matchGeminiPath(r.URL.Path); ok {
				if r.Method != http.MethodPost {
					w.Header().Set("Allow", http.MethodPost)
					writeMethodNotAllowed(w)
					return
				}
				r.SetPathValue("api_version", apiVersion)
				r.SetPathValue("model_and_responseType", modelAndAction)
				geminiGenerate(w, r)
				return
			}
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == dashboardPath {
			serveDashboardIndex(static)(w, r)
			return
		}
		if len(r.URL.Path) > 1 && strings.HasSuffix(r.URL.Path, "/") {
			canonical := *r.URL
			canonical.Path = strings.TrimSuffix(canonical.Path, "/")
			canonical.RawPath = strings.TrimSuffix(canonical.RawPath, "/")
			candidate := new(http.Request)
			*candidate = *r
			candidate.URL = &canonical
			_, pattern := mux.Handler(candidate)
			isDashboard := canonical.Path == dashboardPath && (r.Method == http.MethodGet || r.Method == http.MethodHead)
			if pattern != "" || isDashboard {
				w.Header().Set("Location", canonical.RequestURI())
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
		}
		// 其余路径交给 mux，以保留 Go 标准的 405 语义（Allow 头）；
		// 404/405 的响应体改写为 FastAPI 的 JSON 形态。
		serveMuxError(w, r, mux)
	})
	return WithMiddleware(h, opts.AllowedOrigins, routes.ReportMiddleware)
}

// Health is the unauthenticated process health check used by the binary and container.
func Health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// JSONMux serves method-aware routes and formats router errors as JSON.
func JSONMux(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern != "" {
			mux.ServeHTTP(w, r)
			return
		}
		serveMuxError(w, r, mux)
	})
}

func serveMuxError(w http.ResponseWriter, r *http.Request, mux *http.ServeMux) {
	rec := newNotFoundRecorder()
	mux.ServeHTTP(rec, r)
	switch rec.status {
	case http.StatusNotFound:
		writeNotFound(w)
	case http.StatusMethodNotAllowed:
		w.Header().Set("Allow", rec.header.Get("Allow"))
		writeMethodNotAllowed(w)
	default:
		rec.flushTo(w)
	}
}

// WithMiddleware applies the shared body limit, response headers, CORS and reporting.
func WithMiddleware(h http.Handler, origins []string, report func(http.Handler) http.Handler) http.Handler {
	if report != nil {
		h = report(h)
	}
	if len(origins) > 0 {
		h = corsMiddleware(h, origins)
	}
	h = responseHeadersMiddleware(h)
	h = bodySizeLimitMiddleware(h, MaxRequestBodyBytes)
	return recoveryMiddleware(h)
}

func writeMethodNotAllowed(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusMethodNotAllowed)
	_, _ = w.Write([]byte(`{"detail":"Method Not Allowed"}`))
}

// notFoundRecorder 暂存 mux 产生的 404 响应，便于把 Go 的纯文本 404 改写为 FastAPI 的 JSON 形态。
type notFoundRecorder struct {
	header http.Header
	status int
	buf    bytes.Buffer
}

func newNotFoundRecorder() *notFoundRecorder {
	return &notFoundRecorder{header: make(http.Header)}
}

func (r *notFoundRecorder) Header() http.Header { return r.header }

func (r *notFoundRecorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *notFoundRecorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.buf.Write(p)
}

// flushTo 把暂存的响应原样写回真实 ResponseWriter。
func (r *notFoundRecorder) flushTo(w http.ResponseWriter) {
	dst := w.Header()
	for k, vv := range r.header {
		dst[k] = append([]string(nil), vv...)
	}
	status := r.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(r.buf.Bytes())
}

// matchGeminiPath 匹配 Gemini 原生接口的两条路径形态：
// "/{api_version}/models/{model_and_responseType:path}" 与 "/gemini/..." 前缀变体。
func matchGeminiPath(p string) (apiVersion, modelAndAction string, ok bool) {
	if strings.HasPrefix(p, "/gemini/") {
		p = strings.TrimPrefix(p, "/gemini")
	}
	segs := strings.SplitN(strings.TrimPrefix(p, "/"), "/", 3)
	if len(segs) != 3 || segs[1] != "models" || segs[2] == "" {
		return "", "", false
	}
	return segs[0], segs[2], true
}

// writeNotFound 对应 FastAPI 默认的 404 响应体 {"detail":"Not Found"}。
func writeNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"detail":"Not Found"}`))
}

// ---- 中间件 ----

// bodySizeLimitMiddleware 对应 app/middleware.py BodySizeLimitMiddleware：
// 先检查 Content-Length，再对流式请求体计数。
func bodySizeLimitMiddleware(next http.Handler, limit int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > limit {
			writePayloadTooLarge(w)
			return
		}
		r.Body = &limitedBody{r: r.Body, n: limit}
		next.ServeHTTP(w, r)
	})
}

type limitedBody struct {
	r io.ReadCloser
	n int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if b.n < 0 {
		return 0, errBodyTooLarge
	}
	if b.n == 0 {
		// 恰好读满上限：对齐 Python（middleware.py 只在 received > max 时
		// 拒绝），还需读出额外数据才算超限；读不到数据则透传 EOF/底层错误。
		if len(p) == 0 {
			return 0, nil
		}
		n, err := b.r.Read(p[:1])
		if n > 0 {
			b.n = -1
			return 0, errBodyTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.n {
		p = p[:b.n]
	}
	n, err := b.r.Read(p)
	b.n -= int64(n)
	return n, err
}

func (b *limitedBody) Close() error { return b.r.Close() }

var errBodyTooLarge = fmt.Errorf("request body too large")

// limitedBody 达到上限后由 Read 返回 errBodyTooLarge；业务层读取请求体时需将其映射为 413。
// ReadBody 统一完成这一映射。
func ReadBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if err == errBodyTooLarge || strings.Contains(err.Error(), "request body too large") {
			writePayloadTooLarge(w)
			return nil, false
		}
		writeBadRequest(w, "Unable to parse request body.")
		return nil, false
	}
	return body, true
}

func writePayloadTooLarge(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusRequestEntityTooLarge)
	_, _ = w.Write([]byte(`{"error":{"message":"Request body too large.","type":"invalid_request_error"}}`))
}

func writeBadRequest(w http.ResponseWriter, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	b, _ := core.MarshalJSON(map[string]any{"error": map[string]any{"message": msg, "type": "invalid_request_error"}})
	_, _ = w.Write(b)
}

// responseHeadersMiddleware 对应 ResponseHeadersMiddleware。
func responseHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "cloudflare")
		w.Header().Del("X-Powered-By")
		next.ServeHTTP(w, r)
	})
}

// corsMiddleware 对应 fastapi CORSMiddleware（allow_origins=ALLOWED_ORIGINS,
// allow_methods=["GET","POST","OPTIONS"], expose_headers=["X-Request-Id"]）。
func corsMiddleware(next http.Handler, origins []string) http.Handler {
	allowed := make(map[string]bool, len(origins))
	allowAll := false
	for _, o := range origins {
		o = strings.TrimSpace(o)
		if o == "*" {
			allowAll = true
		}
		if o != "" {
			allowed[o] = true
		}
	}
	// Starlette CORSMiddleware 的预检行为（实测）：允许 → 200 “OK”（text/plain）
	// + Max-Age 600 + 回显请求头；不允许 → 400 “Disallowed CORS origin”。
	preflight := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Origin, Access-Control-Request-Method, Access-Control-Request-Headers, Access-Control-Request-Private-Network")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		origin := r.Header.Get("Origin")
		if origin == "" {
			// 无 Origin 的 OPTIONS 不是预检，交给后续路由（Starlette 直接放行）。
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK"))
			return
		}
		if !allowAll && !allowed[origin] {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Disallowed CORS origin"))
			return
		}
		if allowAll {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		} else {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if reqHeaders := r.Header.Get("Access-Control-Request-Headers"); reqHeaders != "" {
			w.Header().Set("Access-Control-Allow-Headers", reqHeaders)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			preflight(w, r)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && (allowAll || allowed[origin]) {
			if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Add("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-Id")
		}
		next.ServeHTTP(w, r)
	})
}

// recoveryMiddleware 对应 app/main.py:253-266 的全局 Exception handler：
// 500 平铺 ErrorResponse.model_dump()
// {"message":"Internal Server Error. Please retry later.","type":"internal_error","param":null,"code":null}。
func recoveryMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				// main.py:256-258：先 translate_error 再入日志（正文固定为通用 500）。
				logging.Errorf(r.Context(), fmt.Sprintf("未处理异常：%s", upstreamerr.Translate(fmt.Sprintf("%v", rec))))
				if rw, ok := w.(*responseRecorder); ok && rw.wroteHeader {
					// 流式响应已开始，无法再改写状态码。
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"Internal Server Error. Please retry later.","type":"internal_error","param":null,"code":null}`))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// responseRecorder 记录是否已写出响应头（供流式场景判断）。
type responseRecorder struct {
	http.ResponseWriter
	wroteHeader bool
}

func (rw *responseRecorder) WriteHeader(code int) {
	rw.wroteHeader = true
	rw.ResponseWriter.WriteHeader(code)
}

func (rw *responseRecorder) Write(b []byte) (int, error) {
	rw.wroteHeader = true
	return rw.ResponseWriter.Write(b)
}

// Unwrap 支持 http.ResponseController（Flush Hijack 等）。
func (rw *responseRecorder) Unwrap() http.ResponseWriter { return rw.ResponseWriter }

// Wrap 记录响应是否已开始写出；业务层流式处理器应使用它包裹 w。
func Wrap(w http.ResponseWriter) *responseRecorder {
	return &responseRecorder{ResponseWriter: w}
}

// ---- 静态资源 ----

type staticHandler struct {
	fs   http.FileSystem
	once sync.Once
	h    http.Handler
}

func (s *staticHandler) handler() http.Handler {
	s.once.Do(func() {
		s.h = http.FileServer(s.fs)
	})
	return s.h
}

func (s *staticHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// http.FileServer 以 "/assets/..." 作为路径前缀，这里与 Python 的 StaticFiles 挂载点保持一致。
	s.handler().ServeHTTP(w, r)
}

func serveDashboardIndex(static *staticHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// 精确匹配控制台路径时返回 index.html（与 FastAPI 的 dashboard_path 路由一致）。
		f, err := static.fs.Open("index.html")
		if err != nil {
			writeNotFound(w)
			return
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil || stat.IsDir() {
			writeNotFound(w)
			return
		}
		rs, ok := f.(io.ReadSeeker)
		if !ok {
			data, _ := io.ReadAll(f)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(data)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		http.ServeContent(w, r, "index.html", stat.ModTime(), rs)
	}
}

// CleanPath 规范化静态资源路径，防止目录穿越。
func CleanPath(p string) string {
	p = path.Clean("/" + p)
	if strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}
