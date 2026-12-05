package handlers

import (
	"encoding/json"
	"net/http"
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
	path := r.URL.Path
	available := gemini.GetAvailableModels()
	whitelist := s.WhitelistModels
	blocked := s.BlockedModels

	switch {
	case path == "/aistudio/models":
		writeModelList(w, BuildAistudioModelList(available, whitelist, blocked))
		return
	case path == "/vertex/models":
		if h.deps.Vertex != nil && h.deps.Vertex.Enabled() {
			models, err := h.deps.Vertex.ListModels(r.Context())
			if err != nil {
				WriteDetail(w, http.StatusInternalServerError, "An unexpected error occurred. Please try again later.")
				return
			}
			WriteJSON(w, http.StatusOK, "application/json", mustJSON(models))
			return
		}
		writeModelList(w, BuildAistudioModelList(available, whitelist, blocked))
		return
	case path == "/claude/v1/models" || path == "/anthropic/v1/models":
		list := available
		if s.EnableVertex && h.deps.Vertex != nil {
			if models, err := h.deps.Vertex.ListModels(r.Context()); err == nil {
				if items := extractModelNames(models); len(items) > 0 {
					list = items
				}
			}
		}
		writeModelList(w, buildClaudeModelList(list, whitelist, blocked, s.ClaudeModelAliases, s.ClaudeDefaultModel))
		return
	}

	// /v1/models 与 /models：先嗅探 Gemini 原生，再嗅探 Claude，最后按配置。
	if isGeminiNativeModelRequest(r) {
		h.geminiNativeModels(w, r)
		return
	}
	if isClaudeModelRequest(r) {
		writeModelList(w, buildClaudeModelList(available, whitelist, blocked, s.ClaudeModelAliases, s.ClaudeDefaultModel))
		return
	}
	writeModelList(w, BuildAistudioModelList(available, whitelist, blocked))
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
	payload, err := gemini.NewClientForKey(key).ListNativeModels(r.Context(), key)
	if err != nil {
		WriteDetail(w, http.StatusInternalServerError, "An unexpected error occurred. Please try again later.")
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

// buildClaudeModelList 对应 model_handlers.py:build_claude_model_list。
// 优先返回别名（不含通配符且目标在可用列表里）；没有别名时退回默认模型或完整列表。
func buildClaudeModelList(available, whitelist, blocked []string, aliases map[string]any, defaultModel string) map[string]any {
	filtered := filterModels(available, whitelist, blocked)
	inFiltered := make(map[string]bool, len(filtered))
	for _, name := range filtered {
		inFiltered[name] = true
	}
	aliasModels := make([]string, 0, len(aliases))
	aliasKeys := make([]string, 0, len(aliases))
	for alias := range aliases {
		aliasKeys = append(aliasKeys, alias)
	}
	sortStrings(aliasKeys)
	for _, alias := range aliasKeys {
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

// sortStrings 是 sort.Strings 的本地包装（保持 import 精简）。
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

// extractModelNames 从 Vertex 的模型列表响应里取出模型名。
func extractModelNames(payload map[string]any) []string {
	raw, _ := payload["models"].([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		entry, _ := item.(map[string]any)
		name, _ := entry["name"].(string)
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
