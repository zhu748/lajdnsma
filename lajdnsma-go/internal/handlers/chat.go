package handlers

import (
	"net/http"
	"strings"

	"lajdnsma-go/internal/auth"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
)

// verifyPassword 对应 app/utils/auth.py:custom_verify_password：
// 比较 x-api-key / x-goog-api-key / ?key / Bearer 与配置密码。
// 注意：PUBLIC_MODE 在 Python 侧只影响请求合并与保活（chat_orchestrator.py），
// 不豁免鉴权——这里同样不做豁免。
func verifyPassword(s *config.Settings, r *http.Request) bool {
	if s == nil {
		s = config.Get()
	}
	return auth.PasswordMatches(auth.APIKeyFromRequest(r), s.Password)
}

// ChatCompletions 处理 POST /v1/chat/completions 与 /chat/completions。
// ENABLE_VERTEX 打开时走 Vertex，否则走 AI Studio（与 chat_routes.py 一致）。
func (h *Handler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	req, ok := readChatRequest(w, r, BodyModel, parseOpenAIRequest)
	if !ok {
		return
	}
	if !h.allowGeneration(w, r) {
		return
	}
	s := h.settings()
	ctx := r.Context()
	var res *Result
	var err error
	if s.EnableVertex {
		res, err = h.deps.Runtime.HandleVertexChat(ctx, req, r)
	} else {
		res, err = h.deps.Runtime.HandleAistudioChat(ctx, req, r)
	}
	h.finish(w, res, err)
}

// AIStudioChat 处理 POST /aistudio/chat/completions。
func (h *Handler) AIStudioChat(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	req, ok := readChatRequest(w, r, BodyChatUnion, ParseChatRequest)
	if !ok {
		return
	}
	if !h.allowGeneration(w, r) {
		return
	}
	res, err := h.deps.Runtime.HandleAistudioChat(r.Context(), req, r)
	h.finish(w, res, err)
}

// VertexChat 处理 POST /vertex/chat/completions：强制走 Vertex。
func (h *Handler) VertexChat(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	req, ok := readChatRequest(w, r, BodyModel, parseOpenAIRequest)
	if !ok {
		return
	}
	if !h.allowGeneration(w, r) {
		return
	}
	res, err := h.deps.Runtime.HandleVertexChat(r.Context(), req, r)
	h.finish(w, res, err)
}

// ReadStandaloneVertexChat validates the dedicated Vertex request contract.
func ReadStandaloneVertexChat(w http.ResponseWriter, r *http.Request) (*core.Request, bool) {
	return readChatRequest(w, r, BodyModel, parseStandaloneVertexRequest)
}

func readChatRequest(w http.ResponseWriter, r *http.Request, shape BodyShape, parse func(map[string]any) (*core.Request, error)) (*core.Request, bool) {
	payload, ok := ReadJSONObject(w, r, shape)
	if !ok {
		return nil, false
	}
	req, err := parse(payload)
	if err == nil {
		return req, true
	}
	if validation, ok := err.(*ValidationErrors); ok {
		WriteValidation(w, validation)
	} else {
		WriteInternalError(w, err.Error())
	}
	return nil, false
}

// GeminiGenerate 处理 POST /{api_version}/models/{model}:{action} 与 /gemini/... 变体。
func (h *Handler) GeminiGenerate(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	payload, ok := ReadJSONObject(w, r, BodyModel)
	if !ok {
		return
	}
	if errs := validateGeminiPayload(payload, []any{"body"}); len(errs) != 0 {
		WriteValidation(w, &ValidationErrors{Detail: errs})
		return
	}
	apiVersion := r.PathValue("api_version")
	if !isGeminiAPIVersion(apiVersion) {
		WriteDetail(w, http.StatusBadRequest, "无效的 Gemini API 版本")
		return
	}
	raw := r.PathValue("model_and_responseType")
	model, action, ok := splitModelAction(raw)
	if !ok {
		WriteDetail(w, http.StatusBadRequest, "无效的请求路径")
		return
	}
	if !h.allowGeneration(w, r) {
		return
	}
	req := core.NewGeminiRequest(payload, model, action == "streamGenerateContent", apiVersion)
	res, err := h.deps.Runtime.HandleAistudioChat(r.Context(), req, r)
	h.finish(w, res, err)
}

// isGeminiAPIVersion 对应 protocol_routes.py 的版本白名单。
func isGeminiAPIVersion(v string) bool {
	switch v {
	case "v1", "v1beta", "v1alpha":
		return true
	}
	return false
}

// splitModelAction 拆分 "model:action"（protocol_routes.py:75-77）：
// Python 在首个冒号处 split(":", 1)，再用 removeprefix 剥 "models/"，
// 剥完为空或 action 不在白名单都拒绝（因此 "a:b:generateContent" 400）。
func splitModelAction(raw string) (model string, action string, ok bool) {
	i := strings.Index(raw, ":")
	if i < 0 {
		return "", "", false
	}
	model = strings.TrimPrefix(raw[:i], "models/")
	action = raw[i+1:]
	if model == "" || (action != "generateContent" && action != "streamGenerateContent") {
		return "", "", false
	}
	return model, action, true
}

func stripModelsPrefix(model string) string {
	return strings.TrimPrefix(model, "models/")
}

// finish 统一处理处理器返回与错误。
func (h *Handler) finish(w http.ResponseWriter, res *Result, err error) {
	if err != nil {
		if ve, isVE := err.(*ValidationErrors); isVE {
			WriteValidation(w, ve)
			return
		}
		WriteDetail(w, http.StatusInternalServerError, "Internal Server Error. Please retry later.")
		return
	}
	WriteResult(w, res)
}
