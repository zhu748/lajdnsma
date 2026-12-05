package handlers

import (
	"net/http"

	"lajdnsma-go/internal/embedding"
)

// Responses 处理 POST /v1/responses 与 /responses。
func (h *Handler) Responses(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	payload, ok := ReadJSONObject(w, r)
	if !ok {
		return
	}
	res, err := h.deps.Runtime.HandleResponsesRequest(r.Context(), payload, r)
	h.finish(w, res, err)
}

// ClaudeMessages 处理 POST /v1/messages 及其 /claude、/anthropic 变体。
func (h *Handler) ClaudeMessages(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	payload, ok := ReadJSONObject(w, r)
	if !ok {
		return
	}
	res, err := h.deps.Runtime.HandleClaudeMessagesRequest(r.Context(), payload, r)
	h.finish(w, res, err)
}

// Embeddings 处理 POST /v1/embeddings。
// 对应 embedding_routes.py：密码 → User-Agent → 滥用保护 → 无密钥 503。
func (h *Handler) Embeddings(w http.ResponseWriter, r *http.Request) {
	h.embeddingGuarded(w, r, func(payload map[string]any) (any, error) {
		req, err := embedding.ParseEmbeddingRequest(payload)
		if err != nil {
			return nil, err
		}
		key, okKey := h.deps.Keys.GetAvailableKey()
		if !okKey {
			return nil, &embedding.RequestError{StatusCode: http.StatusServiceUnavailable, Detail: "Service is still initializing (no API keys loaded), please retry shortly"}
		}
		client := embedding.NewClient(key)
		return client.CreateEmbeddings(r.Context(), req)
	})
}

// VectorQuery 处理 POST /api/vector/query。
func (h *Handler) VectorQuery(w http.ResponseWriter, r *http.Request) {
	h.embeddingGuarded(w, r, func(payload map[string]any) (any, error) {
		return embedding.HandleVectorQuery(r.Context(), payload, h.deps.Keys)
	})
}

// VectorInsert 处理 POST /api/vector/insert。
func (h *Handler) VectorInsert(w http.ResponseWriter, r *http.Request) {
	h.embeddingGuarded(w, r, func(payload map[string]any) (any, error) {
		return embedding.HandleVectorInsert(r.Context(), payload, h.deps.Keys)
	})
}

// embeddingGuarded 是三个向量接口共用的前置校验与错误映射。
func (h *Handler) embeddingGuarded(w http.ResponseWriter, r *http.Request, fn func(payload map[string]any) (any, error)) {
	if !h.authorize(w, r) {
		return
	}
	s := h.settings()
	if err := h.deps.Limiter.Check(clientHost(r), r.URL.Path, s.MaxRequestsPerMinute, s.MaxRequestsPerDayPerIP); err != nil {
		WriteDetail(w, http.StatusTooManyRequests, err.Error())
		return
	}
	payload, ok := ReadJSONObject(w, r)
	if !ok {
		return
	}
	result, err := fn(payload)
	if err != nil {
		status, detail := embedding.ErrorBody(err)
		encoded, _ := jsonMarshal(detail)
		WriteJSON(w, status, "application/json", encoded)
		return
	}
	body, marshalErr := jsonMarshal(result)
	if marshalErr != nil {
		WriteDetail(w, http.StatusInternalServerError, "An unexpected error occurred. Please try again later.")
		return
	}
	WriteJSON(w, http.StatusOK, "application/json", body)
}

// clientHost 对应 Python request.client.host，缺省为 "unknown"。
func clientHost(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	host := r.RemoteAddr
	for i := len(host) - 1; i >= 0; i-- {
		if host[i] == ':' {
			host = host[:i]
			break
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}
