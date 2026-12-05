package handlers

import (
	"net/http"

	"lajdnsma-go/internal/embedding"
	"lajdnsma-go/internal/ratelimit"
	"lajdnsma-go/internal/web"
)

// Responses 处理 POST /v1/responses 与 /responses。
func (h *Handler) Responses(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	payload, ok := ReadJSONObject(w, r, BodyDict)
	if !ok {
		return
	}
	if !h.allowGeneration(w, r) {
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
	payload, ok := ReadJSONObject(w, r, BodyDict)
	if !ok {
		return
	}
	if !h.allowGeneration(w, r) {
		return
	}
	res, err := h.deps.Runtime.HandleClaudeMessagesRequest(r.Context(), payload, r)
	h.finish(w, res, err)
}

// Embeddings 处理 POST /v1/embeddings。
// 对应 embedding_routes.py：User-Agent → 密码 → 请求体校验（FastAPI 在进入处理函数前完成）→ 滥用保护 → 无密钥 503。
func (h *Handler) Embeddings(w http.ResponseWriter, r *http.Request) {
	h.embeddingGuarded(w, r, true, "An unexpected error occurred", func(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
		return ReadJSONObject(w, r, BodyModel)
	}, func(payload map[string]any) (any, error) {
		req, err := embedding.ParseEmbeddingRequest(payload)
		if err != nil {
			return nil, err
		}
		key, okKey := h.deps.Keys.GetAvailableKey()
		if !okKey {
			// embedding_handlers.py:19-23：get_available_key 拿不到密钥 → 401。
			return nil, &embedding.RequestError{StatusCode: http.StatusUnauthorized, Detail: "Unauthorized: No available API keys"}
		}
		client := embedding.NewClient(key)
		return client.CreateEmbeddings(r.Context(), req)
	})
}

// VectorQuery 处理 POST /api/vector/query。
func (h *Handler) VectorQuery(w http.ResponseWriter, r *http.Request) {
	h.embeddingGuarded(w, r, false, "An unexpected error occurred during vector query", readVectorBody, func(payload map[string]any) (any, error) {
		return embedding.HandleVectorQuery(r.Context(), payload, h.deps.Keys)
	})
}

// VectorInsert 处理 POST /api/vector/insert。
func (h *Handler) VectorInsert(w http.ResponseWriter, r *http.Request) {
	h.embeddingGuarded(w, r, false, "An unexpected error occurred during vector insert", readVectorBody, func(payload map[string]any) (any, error) {
		return embedding.HandleVectorInsert(r.Context(), payload, h.deps.Keys)
	})
}

// embeddingGuarded 是三个向量接口共用的前置校验与错误映射。
// bodyFirst 为 true 时请求体在滥用保护之前校验（/v1/embeddings 的请求体是 pydantic 模型），
// 否则在之后（向量接口在处理函数内手工解析请求体）。
func (h *Handler) embeddingGuarded(w http.ResponseWriter, r *http.Request, bodyFirst bool, serverErr string, readBody func(http.ResponseWriter, *http.Request) (map[string]any, bool), fn func(payload map[string]any) (any, error)) {
	if !h.authorizeAgentFirst(w, r) {
		return
	}
	rateLimit := func() bool {
		if err := h.checkRateLimit(r); err != nil {
			body, _ := jsonMarshal(map[string]any{"detail": map[string]string{"message": err.Error()}})
			WriteJSON(w, http.StatusTooManyRequests, "application/json", body)
			return false
		}
		return true
	}
	if !bodyFirst && !rateLimit() {
		return
	}
	payload, ok := readBody(w, r)
	if !ok {
		return
	}
	if bodyFirst && !rateLimit() {
		return
	}
	result, err := fn(payload)
	if err != nil {
		status, detail := embedding.ErrorBodyWith(err, serverErr)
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

// readVectorBody 对应向量接口里 `body = await request.json()` 的手工解析：
// 非法 JSON 与非对象分别返回 Python 的两条 400 文案。
func readVectorBody(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	body, ok := web.ReadBody(w, r)
	if !ok {
		return nil, false
	}
	decoded, ok := normalizeJSONEncoding(body)
	if !ok {
		WriteDetail(w, http.StatusBadRequest, "请求正文必须是有效的 JSON 对象")
		return nil, false
	}
	value, parseError := parseWireJSON(decoded)
	if parseError != nil {
		WriteDetail(w, http.StatusBadRequest, "请求正文必须是有效的 JSON 对象")
		return nil, false
	}
	payload, isObj := value.(map[string]any)
	if !isObj {
		WriteDetail(w, http.StatusBadRequest, "请求正文必须是 JSON 对象")
		return nil, false
	}
	return payload, true
}

func (h *Handler) checkRateLimit(r *http.Request) error {
	s := h.settings()
	// Python protect_from_abuse 的分钟桶按真实请求路径分桶
	//（rate_limiting.py:75 `f"{host}:{request.url.path}:{minute}"`），
	// 不按接口组合并。
	return h.deps.Limiter.Check(ratelimit.ClientIP(r, h.trustedProxies), r.URL.Path, s.MaxRequestsPerMinute, s.MaxRequestsPerDayPerIP)
}

func (h *Handler) allowGeneration(w http.ResponseWriter, r *http.Request) bool {
	if err := h.checkRateLimit(r); err != nil {
		body, _ := jsonMarshal(map[string]any{"detail": map[string]string{"message": err.Error()}})
		WriteJSON(w, http.StatusTooManyRequests, "application/json", body)
		return false
	}
	return true
}
