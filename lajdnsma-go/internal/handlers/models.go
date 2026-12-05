package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/gemini"
)

// jsonMarshal 是 core.MarshalJSON 的简写（不转义 HTML，与 Python 一致）。
func jsonMarshal(v any) ([]byte, error) { return core.MarshalJSON(v) }

// Models 处理模型列表：GET /v1/models、/models、/aistudio/models、/vertex/models、
// /claude/v1/models、/anthropic/v1/models。
// 与 model_routes.py 一样按请求特征嗅探协议：Gemini 原生 → Claude → 默认（Vertex/AI Studio）。
func (h *Handler) Models(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	s := h.settings()
	switch r.URL.Path {
	case "/aistudio/models":
		writeModelList(w, BuildAistudioModelList(gemini.GetAvailableModels(), s.WhitelistModels, s.BlockedModels))
		return
	case "/vertex/models":
		h.vertexModels(w, r, false)
		return
	case "/claude/v1/models", "/anthropic/v1/models":
		if s.EnableVertex {
			h.vertexModels(w, r, true)
		} else {
			h.claudeModels(w, gemini.GetAvailableModels())
		}
		return
	}

	if isGeminiNativeModelRequest(r) {
		h.geminiNativeModels(w, r)
		return
	}
	claude := isClaudeModelRequest(r)
	if s.EnableVertex {
		h.vertexModels(w, r, claude)
		return
	}
	available := gemini.GetAvailableModels()
	if claude {
		h.claudeModels(w, available)
		return
	}
	writeModelList(w, BuildAistudioModelList(available, s.WhitelistModels, s.BlockedModels))
}

func (h *Handler) claudeModels(w http.ResponseWriter, available []string) {
	s := h.settings()
	writeModelList(w, buildClaudeModelList(available, s.WhitelistModels, s.BlockedModels, s.ClaudeModelAliases, s.ClaudeModelAliasesOrder, s.ClaudeDefaultModel))
}

func (h *Handler) vertexModels(w http.ResponseWriter, r *http.Request, claude bool) {
	if h.deps.ListVertexModels == nil {
		WriteDetail(w, http.StatusServiceUnavailable, "Vertex AI backend is not configured")
		return
	}
	models, err := h.deps.ListVertexModels(r.Context())
	if err != nil {
		// 上游失败 → 未处理异常 → app/main.py:253-266 全局兜底形状。
		WriteInternalError(w, fmt.Sprintf("列出 Vertex 模型失败: %v", err))
		return
	}
	if claude {
		h.claudeModels(w, extractModelNames(models))
		return
	}
	writeModelList(w, models)
}

// GeminiNativeModels 处理 GET /v1beta/models、/gemini/v1beta/models、/gemini/v1/models（透传上游）。
func (h *Handler) GeminiNativeModels(w http.ResponseWriter, r *http.Request) {
	if !h.authorize(w, r) {
		return
	}
	h.geminiNativeModels(w, r)
}

func (h *Handler) geminiNativeModels(w http.ResponseWriter, r *http.Request) {
	key, ok := h.deps.Keys.GetAvailableKey()
	if !ok {
		WriteDetail(w, http.StatusUnauthorized, "No valid API keys available.")
		return
	}
	query := r.URL.Query()
	payload, err := gemini.NewClientForKey(key).ListNativeModels(r.Context(), key, query.Get("pageSize"), query.Get("pageToken"))
	if err != nil {
		// 上游失败 → 未处理异常 → app/main.py:253-266 全局兜底形状。
		WriteInternalError(w, fmt.Sprintf("列出原生模型失败: %v", err))
		return
	}
	WriteJSON(w, http.StatusOK, "application/json", mustJSON(payload))
}

// isGeminiNativeModelRequest 对应 model_routes.py 的 Gemini 原生嗅探：
// x-goog-api-key 头、?key 查询参数、或路径以 /gemini/ 或 /v1beta/ 开头。
func isGeminiNativeModelRequest(r *http.Request) bool {
	if r.Header.Get("x-goog-api-key") != "" {
		return true
	}
	if r.URL.Query().Get("key") != "" {
		return true
	}
	path := r.URL.Path
	return strings.HasPrefix(path, "/gemini/") || strings.HasPrefix(path, "/v1beta/")
}

// isClaudeModelRequest 对应 Claude 嗅探：anthropic-version / x-api-key 头，或 /claude/、/anthropic/ 路径。
func isClaudeModelRequest(r *http.Request) bool {
	if r.Header.Get("anthropic-version") != "" || r.Header.Get("x-api-key") != "" {
		return true
	}
	path := r.URL.Path
	return strings.HasPrefix(path, "/claude/") || strings.HasPrefix(path, "/anthropic/")
}

// BuildAistudioModelList 对应 build_aistudio_model_list：过滤黑名单与白名单，
// 输出 OpenAI 风格的 {"object":"list","data":[{id,object,created,owned_by}]}。
func BuildAistudioModelList(available, whitelist, blocked []string) map[string]any {
	models := filterModels(available, whitelist, blocked)
	data := make([]map[string]any, 0, len(models))
	for _, name := range models {
		data = append(data, map[string]any{
			"id":       name,
			"object":   "model",
			"created":  1678888888,
			"owned_by": "organization-owner",
		})
	}
	return map[string]any{"object": "list", "data": data}
}

// orderedAliasKeys 返回别名表的键：先按声明的键序（Python dict 插入序），
// 未覆盖到的键按字符串排序补在后面，保证输出顺序稳定。
func orderedAliasKeys(aliases map[string]any, order []string) []string {
	out := make([]string, 0, len(aliases))
	seen := make(map[string]struct{}, len(aliases))
	for _, alias := range order {
		if _, ok := aliases[alias]; !ok {
			continue
		}
		if _, dup := seen[alias]; dup {
			continue
		}
		seen[alias] = struct{}{}
		out = append(out, alias)
	}
	rest := make([]string, 0, len(aliases))
	for alias := range aliases {
		if _, dup := seen[alias]; dup {
			continue
		}
		rest = append(rest, alias)
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// buildClaudeModelList 对应 model_handlers.py:build_claude_model_list。
// 优先返回别名（不含通配符且目标在可用列表里）；没有别名时退回默认模型或完整列表。
func buildClaudeModelList(available, whitelist, blocked []string, aliases map[string]any, aliasOrder []string, defaultModel string) map[string]any {
	filtered := filterModels(available, whitelist, blocked)
	inFiltered := make(map[string]bool, len(filtered))
	for _, name := range filtered {
		inFiltered[name] = true
	}
	aliasModels := make([]string, 0, len(aliases))
	for _, alias := range orderedAliasKeys(aliases, aliasOrder) {
		if strings.Contains(alias, "*") {
			continue
		}
		target, _ := aliases[alias].(string)
		if target == "" || inFiltered[target] {
			aliasModels = append(aliasModels, alias)
		}
	}
	if defaultModel != "" && inFiltered[defaultModel] && len(aliasModels) == 0 {
		aliasModels = append(aliasModels, defaultModel)
	}
	modelIDs := aliasModels
	if len(modelIDs) == 0 {
		modelIDs = filtered
	}
	data := make([]map[string]any, 0, len(modelIDs))
	for _, model := range modelIDs {
		data = append(data, map[string]any{
			"type":         "model",
			"id":           model,
			"display_name": model,
			"created_at":   "2024-01-01T00:00:00Z",
		})
	}
	payload := map[string]any{
		"data":     data,
		"has_more": false,
		"first_id": nil,
		"last_id":  nil,
	}
	if len(modelIDs) > 0 {
		payload["first_id"] = modelIDs[0]
		payload["last_id"] = modelIDs[len(modelIDs)-1]
	}
	return payload
}

// filterModels 对应 model_handlers.py:filter_model_names：
// 白名单非空时只保留白名单成员，否则剔除黑名单成员；保持上游返回顺序。
func filterModels(available, whitelist, blocked []string) []string {
	blockedSet := toSet(blocked)
	whitelistSet := toSet(whitelist)
	seen := make(map[string]bool, len(available))
	out := make([]string, 0, len(available))
	for _, name := range available {
		if name == "" || seen[name] {
			continue
		}
		if len(whitelistSet) > 0 {
			if !whitelistSet[name] {
				continue
			}
		} else if blockedSet[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// toSet 把字符串列表转成集合（对应 Python 的 set 语义）。
func toSet(values []string) map[string]bool {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}

// extractModelNames 从 Vertex 的模型列表响应里取出模型名。
func extractModelNames(payload map[string]any) []string {
	raw := core.GetSlice(payload, "data")
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		entry, _ := item.(map[string]any)
		name := core.GetString(entry, "id")
		name = stripModelsPrefix(name)
		if name != "" {
			out = append(out, name)
		}
	}
	return out
}

func writeModelList(w http.ResponseWriter, payload map[string]any) {
	WriteJSON(w, http.StatusOK, "application/json", mustJSON(payload))
}

func mustJSON(v any) []byte {
	body, err := json.Marshal(v)
	if err != nil {
		return []byte("{}")
	}
	return body
}
