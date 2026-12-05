// 对应 app/vertex/main.py：独立 Vertex 子应用的 HTTP 入口。
// 主 app 也可以只调用 Manager 的公开方法（ChatCompletions / ListModels），
// 由上层自行挂载路由；本文件的 ServeHTTP 供需要独立部署形态时使用。

package vertex

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"lajdnsma-go/internal/core"
)

// Handler 返回挂载了 Vertex 三路入口的 http.Handler。
func (m *Manager) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", m.handleChatCompletions)
	mux.HandleFunc("/v1/models", m.handleListModels)
	mux.HandleFunc("/vertex/health", m.handleHealth)
	mux.HandleFunc("/vertex/status", m.handleStatus)
	mux.HandleFunc("/", m.handleRoot)
	return mux
}

// ServeHTTP 让 Manager 直接实现 http.Handler（等价于 app.include_router 的组合）。
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.Handler().ServeHTTP(w, r)
}

// writeResult 把 Result 写成 HTTP 响应（流式结果直接拷贝，关闭时释放）。
func writeResult(w http.ResponseWriter, result *Result) {
	if result == nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	contentType := result.ContentType
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(result.StatusCode)
	if result.Stream != nil {
		defer result.Stream.Close()
		_, _ = copyStream(w, result.Stream)
		return
	}
	_, _ = w.Write(result.Body)
}

// copyStream 把流内容拷贝到响应并即时 flush（SSE 需要逐帧下发）。
func copyStream(w http.ResponseWriter, stream interface{ Read([]byte) (int, error) }) (int64, error) {
	flusher, _ := w.(http.Flusher)
	buffer := make([]byte, 32*1024)
	var total int64
	for {
		read, err := stream.Read(buffer)
		if read > 0 {
			written, writeErr := w.Write(buffer[:read])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if err != nil {
			if err.Error() == "EOF" {
				return total, nil
			}
			return total, err
		}
	}
}

// handleChatCompletions 对应 chat_api.chat_completions 的 HTTP 层。
func (m *Manager) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte(`{"detail":"Method Not Allowed"}`))
		return
	}
	apiKey, err := apiKeyFromRequest(r)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"Unauthorized: Invalid token"}`))
		return
	}
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(mustJSON(map[string]any{"detail": err.Error()}))
		return
	}
	chatRequest := &core.ChatCompletionRequest{}
	if err := json.Unmarshal(body, chatRequest); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(mustJSON(map[string]any{"detail": err.Error()}))
		return
	}
	request := core.NewOpenAIRequest(chatRequest)
	result, err := m.ChatCompletions(ctx, r, request, apiKey)
	if err != nil {
		errorLog(ctx, fmt.Sprintf("请求处理失败：%s", err.Error()))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(mustJSON(createOpenAIErrorResponse(500, "Internal server error", "server_error")))
		return
	}
	writeResult(w, result)
}

// handleListModels 对应 models_api.list_models 的 HTTP 层。
// models_api.py:28：`api_key: str = Depends(get_api_key)`——与 chat 同一鉴权
// （auth.py:12-15：401 “Unauthorized: Invalid token”）。
func (m *Manager) handleListModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusMethodNotAllowed)
		_, _ = w.Write([]byte(`{"detail":"Method Not Allowed"}`))
		return
	}
	if _, err := apiKeyFromRequest(r); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"Unauthorized: Invalid token"}`))
		return
	}
	payload, err := ListModels(r.Context(), m)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(mustJSON(map[string]any{"error": err.Error()}))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(mustJSON(payload))
}

// handleHealth 对应 /vertex/health（HTTPBearer）。
// main.py:66-72：缺 Authorization 头/非 Bearer 方案 → 403
// “Not authenticated”；Bearer 令牌校验失败 → 401 “Invalid API key”。
func (m *Manager) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	token, err := apiKeyFromRequest(r)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"detail":"Not authenticated"}`))
		return
	}
	if !validateAPIKey(token) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"Invalid API key"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// handleStatus 对应 /vertex/status（公开的最小状态端点）。
func (m *Manager) handleStatus(w http.ResponseWriter, r *http.Request) {
	infoLog(r.Context(), "收到服务状态检查请求")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"online"}`))
}

// handleRoot 对应 GET / → {"status": "ok"}。
func (m *Manager) handleRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// Startup 对应 startup_event：初始化凭证并记录结果日志。
func (m *Manager) Startup(ctx context.Context) {
	if err := m.Init(ctx); err != nil {
		if err == ErrNoCredentials {
			errorLog(ctx, "备用 Vertex 客户端初始化失败，后续请求可能不可用")
			return
		}
		errorLog(ctx, fmt.Sprintf("启动时初始化Vertex AI服务出错: %s", err.Error()))
		return
	}
	infoLog(ctx, "Vertex 凭证与模型配置初始化检查成功")
}

// apiKeyFromRequest 对应 HTTPBearer + 手动校验头部的两种写法。
func apiKeyFromRequest(r *http.Request) (string, error) {
	header := r.Header.Get("Authorization")
	if header == "" {
		return "", fmt.Errorf("missing bearer token")
	}
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", fmt.Errorf("invalid authorization header")
	}
	return strings.TrimSpace(token), nil
}

// mustJSON 序列化为字节（失败时返回空对象，避免 panic）。
func mustJSON(payload any) []byte {
	body, err := json.Marshal(payload)
	if err != nil {
		return []byte(`{}`)
	}
	return body
}
