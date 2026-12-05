package handlers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/ratelimit"
)

// streamBufPool 复用流式转发的读取缓冲：每条并发流原本都要独立分配 32 KiB，
// 高并发时纯属浪费（io.Pipe 的 Read 一次只返回一个写入片段，通常远小于该值）。
var streamBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, 32*1024)
		return &buf
	},
}

// Result 是处理器的统一返回：要么是完整响应体，要么是流式读取器。
type Result struct {
	StatusCode  int
	ContentType string
	Body        []byte
	Stream      io.ReadCloser
}

// Runtime 由 orchestrator 实现（编排层）。
type Runtime interface {
	// VerifyUserAgent 对应 route_runtime.verify_user_agent（白名单不匹配 → 403）。
	VerifyUserAgent(r *http.Request) bool
	HandleAistudioChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*Result, error)
	HandleVertexChat(ctx context.Context, req *core.Request, httpReq *http.Request) (*Result, error)
	HandleResponsesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*Result, error)
	HandleClaudeMessagesRequest(ctx context.Context, payload map[string]any, httpReq *http.Request) (*Result, error)
}

// Deps 是处理器依赖。
type Deps struct {
	Config           func() *config.Settings
	Keys             *keypool.Pool
	Runtime          Runtime
	ListVertexModels func(context.Context) (map[string]any, error)
	Limiter          *ratelimit.Limiter
}

// Handler 聚合全部 HTTP 处理器。
type Handler struct {
	deps           Deps
	trustedProxies []netip.Prefix
}

// New 构造处理器集合。
func New(deps Deps) *Handler {
	if deps.Limiter == nil {
		deps.Limiter = ratelimit.New()
	}
	h := &Handler{deps: deps}
	trusted, invalid := ratelimit.ParseTrustedProxies(h.settings().TrustedProxies)
	h.trustedProxies = trusted
	if len(invalid) > 0 {
		logging.Warnf(context.Background(), "TRUSTED_PROXIES 含有无效的 IP 地址或 CIDR，已忽略这些条目")
	}
	return h
}

func (h *Handler) settings() *config.Settings {
	if h.deps.Config == nil {
		return config.Get()
	}
	return h.deps.Config()
}

// authorize 对应 Python 的依赖链 custom_verify_password + verify_user_agent。
// 顺序与 FastAPI 依赖顺序一致：先密码，再 User-Agent。
func (h *Handler) authorize(w http.ResponseWriter, r *http.Request) bool {
	s := h.settings()
	if !verifyPassword(s, r) {
		WriteDetail(w, http.StatusUnauthorized, "Unauthorized: Invalid token")
		return false
	}
	if h.deps.Runtime != nil && !h.deps.Runtime.VerifyUserAgent(r) {
		WriteDetail(w, http.StatusForbidden, "Not allowed client")
		return false
	}
	return true
}

// authorizeAgentFirst 与 authorize 的校验项相同，但顺序相反：先 User-Agent 再密码，
// 对应 embedding_routes.py 中 Depends(verify_user_agent) 写在 Depends(custom_verify_password) 之前。
func (h *Handler) authorizeAgentFirst(w http.ResponseWriter, r *http.Request) bool {
	if h.deps.Runtime != nil && !h.deps.Runtime.VerifyUserAgent(r) {
		WriteDetail(w, http.StatusForbidden, "Not allowed client")
		return false
	}
	if !verifyPassword(h.settings(), r) {
		WriteDetail(w, http.StatusUnauthorized, "Unauthorized: Invalid token")
		return false
	}
	return true
}

// WriteResult copies streaming responses with a flush after each chunk.
func WriteResult(w http.ResponseWriter, res *Result) {
	if res == nil {
		WriteDetail(w, http.StatusInternalServerError, "Internal Server Error. Please retry later.")
		return
	}
	contentType := res.ContentType
	if contentType == "" {
		contentType = "application/json"
	}
	if res.Stream != nil {
		defer func() { _ = res.Stream.Close() }()
		w.Header().Set("Content-Type", contentType)
		if res.StatusCode != 0 {
			w.WriteHeader(res.StatusCode)
		}
		controller := http.NewResponseController(w)
		buf := streamBufPool.Get().(*[]byte)
		defer streamBufPool.Put(buf)
		for {
			n, err := res.Stream.Read(*buf)
			if n > 0 {
				if _, werr := w.Write((*buf)[:n]); werr != nil {
					return
				}
				if flushErr := controller.Flush(); flushErr != nil && !errors.Is(flushErr, http.ErrNotSupported) {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	status := res.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	if len(res.Body) > 0 {
		_, _ = w.Write(res.Body)
	}
}

// logUpstreamFailure 统一记录处理器内部错误。
func logUpstreamFailure(ctx context.Context, msg string) {
	logging.Errorf(ctx, msg)
}
