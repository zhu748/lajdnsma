// 对应 app/vertex/routes/models_api.py：Vertex 模型列表端点（含后缀变体展开）。

package vertex

import (
	"context"
	"fmt"
	"sort"
	"time"

	"lajdnsma-go/internal/core"
)

// ListModels 对应 routes.models_api.list_models：
// 列出当前可用 Vertex 模型及其协议/模式后缀变体。
func ListModels(ctx context.Context, m *Manager) (map[string]any, error) {
	credentialManager := m.credentialManagerForRequest(ctx)
	hasSACreds := credentialManager.GetTotalCredentials() > 0
	hasExpressKey := len(m.Config().resolveExpressAPIKeys()) > 0

	rawVertexModels := m.getVertexModels(ctx)
	rawExpressModels := m.getVertexExpressModels(ctx)

	allModelIDs := map[string]struct{}{}
	switch {
	case hasExpressKey && hasSACreds:
		for _, id := range rawVertexModels {
			allModelIDs[id] = struct{}{}
		}
		for _, id := range rawExpressModels {
			allModelIDs[id] = struct{}{}
		}
	case hasExpressKey:
		for _, id := range rawExpressModels {
			allModelIDs[id] = struct{}{}
		}
	case hasSACreds:
		for _, id := range rawVertexModels {
			allModelIDs[id] = struct{}{}
		}
	}

	sortedModelIDs := make([]string, 0, len(allModelIDs))
	for id := range allModelIDs {
		sortedModelIDs = append(sortedModelIDs, id)
	}
	sort.Strings(sortedModelIDs)

	dynamicModelsData := make([]map[string]any, 0, len(sortedModelIDs))
	seenIDs := map[string]struct{}{}
	currentTime := time.Now().Unix()

	appendModel := func(displayID, rootID string) {
		if displayID == "" {
			return
		}
		if _, seen := seenIDs[displayID]; seen {
			return
		}
		seenIDs[displayID] = struct{}{}
		dynamicModelsData = append(dynamicModelsData, map[string]any{
			"id":         displayID,
			"object":     "model",
			"created":    currentTime,
			"owned_by":   "google",
			"permission": []any{},
			"root":       rootID,
			"parent":     nil,
		})
	}

	addSuffixVariants := func(suffixes []string, baseModelWithoutPrefix, currentDisplayPrefix string, isExpressModel bool) {
		for _, suffix := range suffixes {
			suffixedModelPart := baseModelWithoutPrefix + suffix
			finalID := currentDisplayPrefix + suffixedModelPart
			if isExpressModel {
				finalID = expressPrefix + suffixedModelPart
			}
			if _, exists := allModelIDs[finalID]; !exists {
				appendModel(finalID, baseModelWithoutPrefix)
			}
		}
	}

	for _, originalModelID := range sortedModelIDs {
		currentDisplayPrefix := ""
		isExpressModel := len(originalModelID) >= len(expressPrefix) && originalModelID[:len(expressPrefix)] == expressPrefix
		baseModelWithoutPrefix := originalModelID
		if isExpressModel {
			baseModelWithoutPrefix = originalModelID[len(expressPrefix):]
		}

		if !isExpressModel && hasSACreds {
			if index := indexOfSubstring(originalModelID, experimentalMarker); index < 0 {
				currentDisplayPrefix = payPrefix
			}
		}

		baseDisplayID := currentDisplayPrefix + originalModelID
		if isExpressModel {
			baseDisplayID = originalModelID
		}
		appendModel(baseDisplayID, baseModelWithoutPrefix)

		if len(baseModelWithoutPrefix) < 10 || baseModelWithoutPrefix[:10] != "gemini-2.0" {
			addSuffixVariants(
				[]string{"-search", "-encrypt", "-encrypt-full", "-auto"},
				baseModelWithoutPrefix,
				currentDisplayPrefix,
				isExpressModel,
			)
		}

		if containsString(supportedFlashVariants, baseModelWithoutPrefix) {
			addSuffixVariants(
				[]string{"-nothinking", "-max"},
				baseModelWithoutPrefix,
				currentDisplayPrefix,
				isExpressModel,
			)
		}
	}

	// OpenAI Direct 变体仅依赖 SA 凭证，在主循环外一次性 O(N) 追加。
	if hasSACreds {
		for _, baseModelIDForOpenAI := range rawVertexModels {
			var displayModelID string
			if indexOfSubstring(baseModelIDForOpenAI, experimentalMarker) >= 0 {
				displayModelID = baseModelIDForOpenAI + openAIDirectSuffix
			} else {
				displayModelID = payPrefix + baseModelIDForOpenAI + openAIDirectSuffix
			}
			appendModel(displayModelID, baseModelIDForOpenAI)
		}
	}

	debugLog(ctx, fmt.Sprintf("构建 Vertex 模型列表完成，共 %d 项", len(dynamicModelsData)))
	sort.SliceStable(dynamicModelsData, func(i, j int) bool {
		return core.GetString(dynamicModelsData[i], "id") < core.GetString(dynamicModelsData[j], "id")
	})

	data := make([]any, 0, len(dynamicModelsData))
	for _, model := range dynamicModelsData {
		data = append(data, model)
	}
	return map[string]any{"object": "list", "data": data}, nil
}

// indexOfSubstring 返回子串位置（不存在返回 -1）。
func indexOfSubstring(text, sub string) int {
	if sub == "" {
		return 0
	}
	for index := 0; index+len(sub) <= len(text); index++ {
		if text[index:index+len(sub)] == sub {
			return index
		}
	}
	return -1
}
