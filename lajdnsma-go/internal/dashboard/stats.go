// stats.go 对应 app/api/dashboard/stats.py：面板统计聚合端点
// （GET /dashboard-data、POST /reset-stats、POST /clear-logs、
// GET /runtime-data、GET /logs）。
package dashboard

import (
	"net/http"
	"sort"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/debugcapture"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/stats"
)

// summaryFields 对应 Python summary 分支的字段白名单。
var summaryFields = map[string]bool{
	"key_count": true, "disabled_key_count": true, "model_count": true,
	"available_models": true, "credentials_count": true,
	"last_24h_calls": true, "hourly_calls": true, "minute_calls": true,
	"last_24h_tokens": true, "hourly_tokens": true, "minute_tokens": true,
	"calls_time_series": true, "tokens_time_series": true, "api_key_stats": true,
	"enable_vertex": true, "cache_entries": true, "stats_period_started_at": true,
	"debug_mode": true, "debug_max_records": true, "debug_max_total_mb": true,
	"debug_capture_count": true, "debug_capture_bytes": true,
}

// keyStatMap 把 stats.KeyStat 转成面板期望的字典形状（便于附加禁用字段）。
func keyStatMap(entry stats.KeyStat) map[string]any {
	modelStats := make(map[string]any, len(entry.ModelStats))
	for model, stat := range entry.ModelStats {
		modelStats[model] = map[string]any{"calls": stat.Calls, "tokens": stat.Tokens}
	}
	return map[string]any{
		"api_key":       entry.APIKey,
		"calls_24h":     entry.Calls24H,
		"total_tokens":  entry.TotalTokens,
		"limit":         entry.Limit,
		"usage_percent": entry.UsagePercent,
		"model_stats":   modelStats,
	}
}

// handleDashboardData 对应 GET /dashboard-data?summary=false。
func (h *Handler) handleDashboardData(w http.ResponseWriter, r *http.Request) {
	summary, ok := queryBool(w, r, "summary", false)
	if !ok {
		return
	}
	settings := config.Get()

	// 先清理过期数据，确保统计数据是最新的（maybe_cleanup 内部按小时节流）。
	stats.Default.MaybeCleanup(false)
	if h.deps.Active != nil {
		h.deps.Active.CleanCompleted()
	}

	now := time.Now()
	callsSeries, tokensSeries := stats.Default.TimeSeries(30)
	models := h.availableModels()

	keys := h.keys().Keys()
	rawKeyStats := stats.Default.APIKeyStats(keys, settings.APIKeyDailyLimit)

	// 401/403 自动禁用登记：统计条目只有 key# 哈希标识，按同一 hash 口径合并。
	blockMap := map[string]keypool.Block{}
	for _, apiKey := range keys {
		if block, found := h.keys().GetBlock(apiKey); found {
			blockMap[redact.KeyID(apiKey)] = block
		}
	}
	keyStats := make([]any, 0, len(rawKeyStats))
	for _, entry := range rawKeyStats {
		item := keyStatMap(entry)
		block, blocked := blockMap[pyStrOr(item["api_key"], "")]
		item["disabled"] = blocked
		if blocked {
			item["disabled_status"] = block.Status
			item["disabled_at"] = block.At
			item["disabled_reason"] = block.Reason
		} else {
			item["disabled_status"] = nil
			item["disabled_at"] = nil
			item["disabled_reason"] = nil
		}
		keyStats = append(keyStats, item)
	}

	recentLogs := []any{}
	if !summary {
		recentLogs = recentLogEntries(500)
	}

	activeCount, activeDone := 0, 0
	if h.deps.Active != nil {
		activeCount = h.deps.Active.Len()
		for _, key := range h.deps.Active.Keys() {
			if task := h.deps.Active.Get(key); task != nil && task.IsDone() {
				activeDone++
			}
		}
	}
	cacheEntries := 0
	if h.deps.Cache != nil {
		cacheEntries = h.deps.Cache.Len()
	}
	credentialsCount := 0
	if h.deps.CredentialCount != nil {
		credentialsCount = h.deps.CredentialCount()
	}
	captureCount, captureBytes := 0, int64(0)
	if debugcapture.DefaultStore != nil {
		captureCount = debugcapture.DefaultStore.Count()
		captureBytes = debugcapture.DefaultStore.TotalBytes()
	}

	data := map[string]any{
		"monitor":                        nil,
		"stats_period_started_at":        pyNaiveISO(stats.Default.PeriodStartedAt()),
		"key_count":                      len(keys),
		"disabled_key_count":             len(blockMap),
		"model_count":                    len(models),
		"available_models":               models,
		"responses_default_model":        settings.ResponsesDefaultModel,
		"responses_model_aliases":        settings.ResponsesModelAliases,
		"claude_default_model":           settings.ClaudeDefaultModel,
		"claude_model_aliases":           settings.ClaudeModelAliases,
		"retry_count":                    settings.MaxRetryNum,
		"credentials_count":              credentialsCount,
		"last_24h_calls":                 stats.Default.CallsLast24H(),
		"hourly_calls":                   stats.Default.CallsLastHour(),
		"minute_calls":                   stats.Default.CallsLastMinute(),
		"last_24h_tokens":                stats.Default.TokensLast24H(),
		"hourly_tokens":                  stats.Default.TokensLastHour(),
		"minute_tokens":                  stats.Default.TokensLastMinute(),
		"calls_time_series":              callsSeries,
		"tokens_time_series":             tokensSeries,
		"current_time":                   now.Format("15:04:05"),
		"logs":                           recentLogs,
		"api_key_stats":                  keyStats,
		"max_requests_per_minute":        settings.MaxRequestsPerMinute,
		"max_requests_per_day_per_ip":    settings.MaxRequestsPerDayPerIP,
		"fake_streaming":                 settings.FakeStreaming,
		"fake_streaming_interval":        settings.FakeStreamingInterval,
		"random_string":                  settings.RandomString,
		"random_string_length":           settings.RandomStringLength,
		"search_mode":                    settings.Search.SearchMode,
		"search_prompt":                  settings.Search.SearchPrompt,
		"enable_thinking":                settings.EnableThinking,
		"max_thinking":                   settings.MaxThinking,
		"max_thinking_model_levels":      settings.MaxThinkingModelLevels,
		"cache_entries":                  cacheEntries,
		"cache_expiry_time":              settings.CacheExpiryTime,
		"max_cache_entries":              settings.MaxCacheEntries,
		"active_count":                   activeCount,
		"active_done":                    activeDone,
		"active_pending":                 activeCount - activeDone,
		"concurrent_requests":            settings.ConcurrentRequests,
		"increase_concurrent_on_failure": settings.IncreaseConcurrentOnFailure,
		"max_concurrent_requests":        settings.MaxConcurrentRequests,
		"key_rotation_strategy":          settings.KeyRotationStrategy,
		"enable_vertex":                  settings.EnableVertex,
		"enable_vertex_express":          settings.EnableVertexExpress,
		"vertex_express_api_key":         settings.VertexExpressAPIKey != "",
		"google_credentials_json":        settings.GoogleCredentialsJSON != "",
		"max_retry_num":                  settings.MaxRetryNum,
		"max_empty_responses":            settings.MaxEmptyResponses,
		"pvp_mode":                       settings.PvpMode,
		"pvp_key":                        keypool.SanitizePVPSelector(settings.PvpKey),
		"pvp_max_retries":                settings.PvpMaxRetries,
		"debug_mode":                     settings.DebugMode,
		"debug_max_records":              settings.DebugMaxRecords,
		"debug_max_total_mb":             settings.DebugMaxTotalMB,
		"debug_capture_count":            captureCount,
		"debug_capture_bytes":            captureBytes,
	}

	if summary {
		filtered := make(map[string]any, len(summaryFields))
		for key, value := range data {
			if summaryFields[key] {
				filtered[key] = value
			}
		}
		writeJSON(w, http.StatusOK, filtered)
		return
	}
	if !summary {
		// 非 summary 时才附带运行中请求快照。
		data["monitor"] = observability.Default.Snapshot(0)
	}
	writeJSON(w, http.StatusOK, data)
}

// recentLogEntries 返回最近 limit 条日志（按 timestamp + created_ns 排序）。
func recentLogEntries(limit int) []any {
	entries := logging.Default.Snapshot()
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].Timestamp != entries[j].Timestamp {
			return entries[i].Timestamp < entries[j].Timestamp
		}
		return entries[i].CreatedNS < entries[j].CreatedNS
	})
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	out := make([]any, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry)
	}
	return out
}

// handleResetStats 对应 POST /reset-stats。
func (h *Handler) handleResetStats(w http.ResponseWriter, r *http.Request, _ map[string]any) error {
	stats.Default.Reset()
	observability.Default.Reset()
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "API调用统计数据已重置",
	})
	return nil
}

// handleClearLogs 对应 POST /clear-logs。
func (h *Handler) handleClearLogs(w http.ResponseWriter, r *http.Request, _ map[string]any) error {
	logging.Default.ClearAll("面板手动清空：运行日志已清空")
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "运行日志已清空",
	})
	return nil
}

// handleRuntimeData 对应 GET /runtime-data?after=0。
func (h *Handler) handleRuntimeData(w http.ResponseWriter, r *http.Request) {
	zero := int64(0)
	after, ok := queryInt(w, r, "after", 0, &zero)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, observability.Default.Snapshot(int64(after)))
}

// handleLogs 对应 GET /logs?after=0。
func (h *Handler) handleLogs(w http.ResponseWriter, r *http.Request) {
	zero := int64(0)
	after, ok := queryInt(w, r, "after", 0, &zero)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, logging.Default.GetFeed(int64(after), config.Get().LogRetentionHours))
}
