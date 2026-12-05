// api_keys.go 对应 app/api/dashboard/api_keys.py：密钥检测 / 进度 / 清理 /
// 导出 / 详情 / 启用端点与后台检测任务。
package dashboard

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// testProgressSnapshot 是 /test-api-keys/progress 的响应体，字段顺序与
// Python 的 api_key_test_progress 字典一致。
type testProgressSnapshot struct {
	IsRunning   bool `json:"is_running"`
	Completed   int  `json:"completed"`
	Total       int  `json:"total"`
	Valid       int  `json:"valid"`
	Invalid     int  `json:"invalid"`
	Unverified  int  `json:"unverified,omitempty"`
	IsCompleted bool `json:"is_completed"`
}

// testProgress 是跨端点共享的检测进度（Python 模块级可变字典）。
type testProgress struct {
	mu   sync.Mutex
	data testProgressSnapshot
}

func newTestProgress() *testProgress { return &testProgress{} }

// snapshot 返回进度副本。
func (p *testProgress) snapshot() testProgressSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.data
}

// update 在锁内修改进度。
func (p *testProgress) update(fn func(*testProgressSnapshot)) testProgressSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(&p.data)
	return p.data
}

// probeJitter 是两次探测之间的随机等待（Python: random.uniform(2.0, 6.0)）。
// 单测可替换以免真的等待。
var probeJitter = func() time.Duration {
	return time.Duration((2.0 + rand.Float64()*4.0) * float64(time.Second))
}

// runAPIKeyTest checks each known key, preserving its previous state when the
// upstream does not return a definitive answer.
func (h *Handler) runAPIKeyTest(keys []string) {
	p := h.progress
	ctx := context.Background()
	allKeys := dedupeStrings(append(keys, splitKeys(config.Get().InvalidAPIKeys)...))
	p.update(func(s *testProgressSnapshot) { s.Total = len(allKeys) })
	defer p.update(func(s *testProgressSnapshot) {
		s.IsRunning = false
		s.IsCompleted = true
	})

	var valid, rejected []string
	for index, key := range allKeys {
		if index > 0 {
			time.Sleep(probeJitter())
		}
		result := keypool.ProbeAPIKey(ctx, key)
		switch result {
		case keypool.ProbeValid:
			valid = append(valid, key)
			logging.Infof(ctx, fmt.Sprintf("API密钥 %s 有效", redact.KeyHexID(key)))
		case keypool.ProbeRejected:
			rejected = append(rejected, key)
			logging.Warnf(ctx, fmt.Sprintf("API密钥 %s 无效", redact.KeyHexID(key)))
		}
		p.update(func(s *testProgressSnapshot) {
			s.Completed++
			switch result {
			case keypool.ProbeValid:
				s.Valid++
			case keypool.ProbeRejected:
				s.Invalid++
			case keypool.ProbeUnverified:
				s.Unverified++
			}
		})
	}

	h.keyUpdateMu.Lock()
	currentInvalid := splitKeys(config.Get().InvalidAPIKeys)
	known := append(h.keys().Keys(), currentInvalid...)
	removedDuringTest := func(key string) bool { return !slices.Contains(known, key) }
	valid = slices.DeleteFunc(valid, removedDuringTest)
	rejected = slices.DeleteFunc(rejected, removedDuringTest)
	finalKeys := h.keys().ApplyProbeResults(valid, rejected)
	config.Update(func(s *config.Settings) {
		invalid := slices.DeleteFunc(splitKeys(s.InvalidAPIKeys), func(key string) bool {
			return slices.Contains(valid, key)
		})
		s.GeminiAPIKeys = strings.Join(finalKeys, ",")
		s.InvalidAPIKeys = strings.Join(dedupeStrings(append(invalid, rejected...)), ",")
	})
	// save_settings()：检测结果落盘（重启后仍然生效）。
	if err := config.Save(); err != nil {
		logging.Warnf(ctx, fmt.Sprintf("保存设置失败: %v", err))
	}
	// Python finally 段（api_keys.py:147-171）会清空冷却 / 禁用登记 /
	// 失败类别；Go 的探测语义是三态（ProbeUnverified），冷却与禁用登记
	// 只在拿到确定性结论时才变化——面板探测（models 列表）无法证伪
	// 生成接口的 401/403 或限流，因此保留既有状态（见 TestKeyDetection
	// PreservesUnverifiedState 与 docs/PARITY.md 的差异记录）。
	// 密钥栈仍按 Python 的 _reset_key_stack() 无条件重建。
	h.resetKeyStack()
	h.keyUpdateMu.Unlock()
	if len(gemini.GetAvailableModels()) == 0 && len(valid) > 0 {
		h.refreshAvailableModels(ctx, valid,
			"使用已验证的 API 密钥 key#{key_id} 获取可用模型列表",
			"成功获取可用模型列表，共 {count} 个模型",
			"",
			"获取可用模型列表时发生错误: {error}")
	}
	progress := p.snapshot()
	logging.Infof(ctx, fmt.Sprintf("API密钥检测完成。有效密钥: %d，无效密钥: %d",
		progress.Valid, progress.Invalid))
}

// keys 返回密钥池（New 已保证非 nil）。
func (h *Handler) keys() *keypool.Pool { return h.deps.Keys }

// handleTestAPIKeys 对应 POST /test-api-keys：后台串行检测全部密钥。
func (h *Handler) handleTestAPIKeys(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	h.progress.mu.Lock()
	if h.progress.data.IsRunning {
		h.progress.mu.Unlock()
		return httpError(http.StatusConflict, "已有API密钥检测正在进行中")
	}
	h.progress.data = testProgressSnapshot{IsRunning: true}
	h.progress.mu.Unlock()

	validKeys := h.keys().Keys()
	go h.runAPIKeyTest(validKeys)

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "API密钥检测已启动，将同时检测有效密钥和无效密钥",
	})
	return nil
}

// handleTestAPIKeysProgress 对应 GET /test-api-keys/progress。
func (h *Handler) handleTestAPIKeysProgress(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.progress.snapshot())
}

// handleClearInvalidAPIKeys 对应 POST /clear-invalid-api-keys。
func (h *Handler) handleClearInvalidAPIKeys(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	h.keyUpdateMu.Lock()
	defer h.keyUpdateMu.Unlock()
	invalidKeys := splitKeys(config.Get().InvalidAPIKeys)
	if len(invalidKeys) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "没有失效的API密钥需要清除",
		})
		return nil
	}
	config.Update(func(s *config.Settings) { s.InvalidAPIKeys = "" })
	logging.Infof(r.Context(), fmt.Sprintf("已清除 %d 个失效的API密钥", len(invalidKeys)))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "已成功清除 " + strconv.Itoa(len(invalidKeys)) + " 个失效的API密钥",
	})
	return nil
}

// handleExportValidAPIKeys 对应 POST /export-valid-api-keys（明文列表）。
func (h *Handler) handleExportValidAPIKeys(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	validKeys := h.keys().Keys()
	if len(validKeys) == 0 {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "success",
			"message": "当前没有有效的API密钥",
			"keys":    []string{},
		})
		return nil
	}
	logging.Infof(r.Context(), fmt.Sprintf("用户导出了 %d 个有效API密钥", len(validKeys)))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"message": "成功获取 " + strconv.Itoa(len(validKeys)) + " 个有效API密钥",
		"keys":    validKeys,
		"count":   len(validKeys),
	})
	return nil
}

// resolveKeyByID 按面板哈希标识（key#xxxxxx）在密钥池中定位真实密钥。
//
// 面板统计用十进制渲染 hash(key) & 0xFFFFFF，日志与 PVP 模式用十六进制；
// 两种写法都接受，纯数字后缀先按十进制匹配、再按十六进制兜底。
func (h *Handler) resolveKeyByID(keyID string) (string, bool) {
	suffix := strings.TrimSpace(keyID)
	if len(suffix) >= 4 && strings.EqualFold(suffix[:4], "key#") {
		suffix = strings.TrimSpace(suffix[4:])
	}
	suffix = strings.ToLower(suffix)
	if suffix == "" {
		return "", false
	}
	pool := h.keys().Keys()
	find := func(value uint32) (string, bool) {
		for _, key := range pool {
			if redact.KeyHash(key) == value {
				return key, true
			}
		}
		return "", false
	}
	// 面板生成的标识恒为十进制，优先按十进制精确匹配。
	if isDigits(suffix) {
		if value, err := strconv.ParseUint(suffix, 10, 32); err == nil {
			if matched, ok := find(uint32(value)); ok {
				return matched, true
			}
		}
	}
	hexText := suffix
	if strings.HasPrefix(hexText, "0x") || strings.HasPrefix(hexText, "0X") {
		hexText = hexText[2:]
	}
	if hexText == "" || !isHexDigits(hexText) {
		return "", false
	}
	value, err := strconv.ParseUint(hexText, 16, 32)
	if err != nil {
		return "", false
	}
	return find(uint32(value))
}

// handleAPIKeyDetail 对应 POST /api-key-detail：按哈希标识返回单个密钥明文。
func (h *Handler) handleAPIKeyDetail(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	keyID := keyIDFromBody(body)
	if keyID == "" {
		return httpError(http.StatusUnprocessableEntity, "缺少密钥标识 key_id")
	}
	matched, ok := h.resolveKeyByID(keyID)
	if !ok {
		return httpError(http.StatusNotFound, "未找到该密钥，可能已被移除或服务已重启，请刷新面板后重试")
	}
	logging.Infof(r.Context(), fmt.Sprintf("用户查看了单个密钥的明文（key_id=%s）", keyID))
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "success",
		"key_id": keyID,
		"key":    matched,
	})
	return nil
}

// handleAPIKeyEnable 对应 POST /api-key-enable：解除单枚密钥的 401/403 自动禁用。
func (h *Handler) handleAPIKeyEnable(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	keyID := keyIDFromBody(body)
	if keyID == "" {
		return httpError(http.StatusUnprocessableEntity, "缺少密钥标识 key_id")
	}
	matched, ok := h.resolveKeyByID(keyID)
	if !ok {
		return httpError(http.StatusNotFound, "未找到该密钥，可能已被移除或服务已重启，请刷新面板后重试")
	}
	wasDisabled := h.keys().EnableKey(matched)

	logging.Infof(r.Context(), fmt.Sprintf("用户启用了密钥 %s（此前被禁用=%s）",
		redact.KeyHexID(matched), pyBool(wasDisabled)))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":       "success",
		"key_id":       keyID,
		"was_disabled": wasDisabled,
	})
	return nil
}

// keyIDFromBody 复刻 Python 的 str(body.get("key_id") or "").strip()。
func keyIDFromBody(body map[string]any) string {
	raw := body["key_id"]
	if !pyTruthy(raw) {
		return ""
	}
	return strings.TrimSpace(pyStr(raw))
}

// splitKeys 按逗号切分并去掉空白项（Python: [k.strip() for k in raw.split(",") if k.strip()]）。
func splitKeys(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// dedupeStrings 按首次出现顺序去重。
func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// isDigits 判断是否全为 ASCII 数字。
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return false
		}
	}
	return true
}

// isHexDigits 判断是否全为 ASCII 十六进制数字。
func isHexDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		isDigit := ch >= '0' && ch <= '9'
		isLower := ch >= 'a' && ch <= 'f'
		isUpper := ch >= 'A' && ch <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}
