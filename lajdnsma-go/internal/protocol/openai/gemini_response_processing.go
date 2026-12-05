// 对应 app/utils/gemini_response_processing.py：Gemini 响应收尾——安全设置选择、空响应判定、缓存与统计。
//
// 缓存与统计通过接口注入（CacheStore / RecordStatsFunc），本包不直接依赖全局的缓存管理器与统计器。
package openai

import (
	"context"
	"strings"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/core"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// CacheStore 是 finalize_gemini_response 需要的缓存写入能力（*cache.Manager 满足该接口）。
// 存入的值是 *core.GeminiResponse（与 Python 缓存 GeminiResponseWrapper 一致）。
type CacheStore interface {
	Store(key string, v any)
}

// RecordStatsFunc 对应 update_api_call_stats：按 API key 与模型累计 token 用量。
type RecordStatsFunc func(apiKey, model string, tokens int64)

// SelectSafetySettings 对应 select_safety_settings(model, safety_settings, safety_settings_g2)：
// 根据 SAFETY_MODE 返回应当附加到请求的 safety_settings。
//
// Honours SAFETY_MODE from app.config.safety:
//
//	"default"    -> returns nil  (don't send the field at all)
//	"permissive" -> returns 4-class OFF + CIVIC_INTEGRITY=BLOCK_ONLY_HIGH
//	"off_all"    -> returns legacy 5-class all-OFF list
//
// Important: in "default" mode we return nil even if callers passed
// non-empty legacy lists — the whole point of default mode is "do not
// send safetySettings", and falling back to the caller-supplied list
// would defeat the anti-fingerprint purpose.
//
// standard / g2 参数对应调用方的 SAFETY_SETTINGS / SAFETY_SETTINGS_G2，仅为签名兼容保留；
// 与 Python 一致，default 模式下绝不回退到它们。
func SelectSafetySettings(model string, standard, g2 []config.SafetySetting) []config.SafetySetting {
	isG2 := strings.Contains(model, "gemini-2")
	chosenStandard, chosenG2 := config.SafetySettings()
	if isG2 {
		if chosenG2 != nil {
			return chosenG2
		}
		return nil
	}
	if chosenStandard != nil {
		return chosenStandard
	}
	// In default mode, always return nil — do NOT fall back to the
	// caller-supplied SAFETY_SETTINGS/SAFETY_SETTINGS_G2 lists, because
	// those are the legacy "all-OFF" lists which are exactly what we're
	// trying to avoid sending.
	return nil
}

// FinalizeGeminiResponse 对应 finalize_gemini_response(response_content, *, api_key, request_type,
// model, response_cache_manager, cache_key, update_stats=True)：返回 ("empty", nil) 或 ("success", rc)。
// 缓存只是可选加速层：写入失败不会丢弃已完成的响应。
func FinalizeGeminiResponse(ctx context.Context, rc *core.GeminiResponse, apiKey, requestType, model string, cache CacheStore, cacheKey string, recordStats RecordStatsFunc) (string, *core.GeminiResponse) {
	return FinalizeGeminiResponseWithOptions(ctx, rc, apiKey, requestType, model, cache, cacheKey, recordStats, FinalizeOptions{})
}

type FinalizeOptions struct {
	NativeOutput bool
	SkipStats    bool
}

// FinalizeGeminiResponseWithOptions accounts for protocol-specific output.
func FinalizeGeminiResponseWithOptions(ctx context.Context, rc *core.GeminiResponse, apiKey, requestType, model string, cache CacheStore, cacheKey string, recordStats RecordStatsFunc, opts FinalizeOptions) (string, *core.GeminiResponse) {
	if rc != nil {
		rc.SetModel(model)
	}
	keyID := redact.KeyID(apiKey)

	if IsEmptyGeminiResponse(rc) && !(opts.NativeOutput && rc.HasNativeOutput()) {
		logging.Warnf(ctx, keyID+" 返回空响应",
			"key", keyID,
			"request_type", requestType,
			"model", model,
		)
		return "empty", nil
	}

	if !storeResponseCache(cache, cacheKey, rc) {
		// 缓存是可选加速层，写入失败不能丢弃已完成响应并重复调用上游。
		logging.Warnf(ctx, "响应缓存写入失败，继续返回已完成的响应", "model", model)
	}

	if !opts.SkipStats && recordStats != nil && apiKey != "" && model != "" {
		recordStats(apiKey, model, int64(intOrZero(rc.TotalTokenCount())))
	}

	return "success", rc
}

// IsEmptyGeminiResponse 对应 app/utils/empty_response.py 的 is_empty_gemini_response(rc)。
func IsEmptyGeminiResponse(rc *core.GeminiResponse) bool {
	return rc == nil || rc.IsEmpty()
}

// storeResponseCache 对应 try/except 包裹的 await response_cache_manager.store(...)：panic 视为写入失败。
func storeResponseCache(cache CacheStore, cacheKey string, rc *core.GeminiResponse) (ok bool) {
	if cache == nil {
		return false
	}
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	cache.Store(cacheKey, rc)
	return true
}
