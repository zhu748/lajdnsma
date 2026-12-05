// Package keypool 对应 app/utils/api_key.py、api_key_selection.py 与 pvp.py：
// API 密钥解析、冷却/禁用登记、fill/polling 轮换、按批选择密钥、PVP 钉住。
package keypool

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/httpx"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/stats"
	"lajdnsma-go/internal/stealth"
	"lajdnsma-go/internal/upstreamerr"
)

const (
	ClassicKeyPattern    = `AIzaSy[a-zA-Z0-9_-]{33}`
	NewFormatKeyPattern  = `AQ\.[A-Za-z0-9_-]{20,}`
	MinKeyLength         = 20
	PermanentBlockTS     = float64(1 << 62)
	networkErrCooldownS  = 30.0
	BlockKeyPrefix       = "sha256:"
	PVPBackoffCapS       = 8.0
	DefaultPVPMaxRetries = 50
	MinFragmentLen       = 4
)

var (
	classicRe    = regexp.MustCompile(ClassicKeyPattern)
	newFormatRe  = regexp.MustCompile(NewFormatKeyPattern)
	tokenRe      = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	splitRe      = regexp.MustCompile(`[\s,;]+`)
	pvpWarnedMu  sync.Mutex
	pvpWarned    = map[string]bool{}
	pvpLastMu    sync.Mutex
	pvpLastKey   string
	pvpPinnedLog bool
)

// ParseAPIKeys 对应 _parse_api_keys：Pass1 切分 + Pass2 正则兜底，保序去重。
func ParseAPIKeys(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var candidates []string
	for _, tok := range splitRe.Split(raw, -1) {
		tok = strings.TrimSpace(tok)
		tok = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(tok), `"`), `"`)
		tok = strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(tok), "'"), "'")
		tok = strings.TrimSpace(tok)
		if len(tok) < MinKeyLength || !tokenRe.MatchString(tok) {
			continue
		}
		candidates = append(candidates, tok)
	}
	candidates = append(candidates, classicRe.FindAllString(raw, -1)...)
	candidates = append(candidates, newFormatRe.FindAllString(raw, -1)...)
	seen := map[string]bool{}
	out := make([]string, 0, len(candidates))
	for _, k := range candidates {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// Block 是一条 401/403 禁用登记。
type Block struct {
	Status int    `json:"status"`
	At     string `json:"at"`
	Reason string `json:"reason"`
}

// Pool 管理密钥列表、冷却表与禁用登记。
type Pool struct {
	mu         sync.Mutex
	keys       []string
	stack      []string
	pollNext   int
	cooldowns  map[string]float64
	blocks     map[string]Block
	blocksLoad bool
	failKinds  map[string]string
	onPersist  func()
	stats      *stats.Manager
	now        func() time.Time
}

// New 创建密钥池：来源为 settings.GEMINI_API_KEYS 与环境变量 GEMINI_API_KEYS_1..98。
func New() *Pool {
	s := config.Get()
	rawSources := []string{s.GeminiAPIKeys}
	for i := 1; i <= 98; i++ {
		if v := os.Getenv(fmt.Sprintf("GEMINI_API_KEYS_%d", i)); v != "" {
			rawSources = append(rawSources, v)
		}
	}
	var parsed []string
	for _, raw := range rawSources {
		parsed = append(parsed, ParseAPIKeys(raw)...)
	}
	keys := dedupe(parsed)
	if len(keys) == 0 {
		for _, src := range rawSources {
			if strings.TrimSpace(src) != "" {
				logging.Warnf(context.Background(), "GEMINI_API_KEYS 已配置内容但未能解析出任何密钥！请检查密钥格式（支持 AIzaSy... 经典格式与 AQ.... 新格式，多个密钥用英文逗号分隔）")
				break
			}
		}
	}
	p := &Pool{
		keys:      keys,
		cooldowns: map[string]float64{},
		blocks:    map[string]Block{},
		failKinds: map[string]string{},
		stats:     stats.Default,
		now:       time.Now,
	}
	p.resetStackLocked()
	return p
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, k := range in {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// SetStats 替换统计源（测试用）。
func (p *Pool) SetStats(m *stats.Manager) { p.stats = m }

// SetClock 替换时钟（测试用）。
func (p *Pool) SetClock(now func() time.Time) { p.now = now }

// SetPersister 设置禁用登记落盘回调。
func (p *Pool) SetPersister(fn func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.onPersist = fn
}

// Keys 返回密钥列表副本。
func (p *Pool) Keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...)
}

// SetKeys 替换密钥列表（面板更新密钥后调用）。
func (p *Pool) SetKeys(keys []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = dedupe(keys)
	p.resetStackLocked()
}

// AddKeys 将新密钥合并进当前池，保留并发加入的密钥。
func (p *Pool) AddKeys(keys ...string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	before := len(p.keys)
	p.keys = dedupe(append(p.keys, keys...))
	if len(p.keys) != before {
		p.resetStackLocked()
	}
	return len(p.keys) - before
}

// Len 返回密钥数量。
func (p *Pool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.keys)
}

// Strategy 返回当前轮换策略（fill / polling）。
func (p *Pool) Strategy() string {
	return strings.ToLower(strings.TrimSpace(config.Get().KeyRotationStrategy))
}

func (p *Pool) resetStackLocked() {
	stack := append([]string(nil), p.keys...)
	rand.Shuffle(len(stack), func(i, j int) { stack[i], stack[j] = stack[j], stack[i] })
	p.stack = stack
	p.pollNext = len(stack) - 1
}

// ResetStack 重新打乱密钥栈（对应 Python 的 key_manager._reset_key_stack()）：
// 启动探测、面板更新密钥、后台补入新密钥后都需要调用。
func (p *Pool) ResetStack() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resetStackLocked()
}

// ---- 冷却 ----

// MarkFailure 对应 mark_key_failure：按状态码施加冷却，返回冷却秒数。
func (p *Pool) MarkFailure(key string, status int, cooldown *float64, reason string) float64 {
	return p.MarkFailureCtx(context.Background(), key, status, cooldown, reason)
}

// MarkFailureCtx 是带日志上下文的 MarkFailure。
func (p *Pool) MarkFailureCtx(ctx context.Context, key string, status int, cooldown *float64, reason string) float64 {
	hexID := redact.KeyHexID(key)
	if status == 401 || status == 403 {
		cooldownDur := PermanentBlockTS - float64(p.now().Unix())
		p.RecordBlock(key, status, reason)
		logging.Warnf(ctx, hexID+" -> permanently blocked due to "+strconv.Itoa(status), "key", redact.KeyID(key), "status_code", status)
		return cooldownDur
	}
	var cd float64
	switch {
	case status == 429:
		cd = 60.0
		if cooldown != nil {
			cd = *cooldown
		}
	case status == 500 || status == 503:
		cd = 5.0
		if cooldown != nil {
			cd = *cooldown
		}
	case status == 0:
		cd = networkErrCooldownS
		if cooldown != nil {
			cd = *cooldown
		}
	default:
		if cooldown != nil && *cooldown > 0 {
			cd = *cooldown
		} else {
			return 0
		}
	}
	p.mu.Lock()
	now := float64(p.now().UnixNano()) / 1e9
	deadline := now + cd
	if previous, ok := p.cooldowns[key]; ok && previous > deadline {
		deadline = previous
		cd = previous - now
	}
	p.cooldowns[key] = deadline
	p.mu.Unlock()
	logging.Warnf(ctx, fmt.Sprintf("%s -> cooldown %.6fs due to %d", hexID, cd, status), "key", redact.KeyID(key), "status_code", status)
	return cd
}

// IsCooledDown 对应 is_key_cooled_down：禁用登记优先，其次冷却表。
func (p *Pool) IsCooledDown(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.isCooledDownLocked(key)
}

// ClearCooldown 清除单枚密钥冷却。
func (p *Pool) ClearCooldown(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.cooldowns, key)
}

// PeekCooldownRemaining 返回剩余冷却秒数（不清理过期条目）。
func (p *Pool) PeekCooldownRemaining(key string) float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	until, ok := p.cooldowns[key]
	if !ok {
		return 0
	}
	rem := until - float64(p.now().UnixNano())/1e9
	if rem < 0 {
		return 0
	}
	return rem
}

// ClearAllCooldowns 清空冷却表与禁用登记，返回清除的登记数。
func (p *Pool) ClearAllCooldowns() int { return p.clearBlocks(true) }

// ---- 禁用登记 ----

func blockStorageKey(key string) string {
	if strings.HasPrefix(key, BlockKeyPrefix) {
		return key
	}
	return redact.SHA256Prefix(key)
}

func normalizeBlock(entry any) (Block, bool) {
	switch v := entry.(type) {
	case map[string]any:
		status := 0
		switch sv := v["status"].(type) {
		case float64:
			status = int(sv)
		case string:
			status, _ = strconv.Atoi(sv)
		}
		if status <= 0 {
			status = 403
		}
		at, _ := v["at"].(string)
		reason, _ := v["reason"].(string)
		return Block{Status: status, At: at, Reason: reason}, true
	case float64:
		status := int(v)
		if status <= 0 {
			status = 403
		}
		return Block{Status: status}, true
	}
	return Block{}, false
}

func (p *Pool) loadBlocksLocked() {
	if p.blocksLoad {
		return
	}
	p.blocksLoad = true
	raw := config.Get().DisabledAPIKeys
	if strings.TrimSpace(raw) == "" {
		return
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		logging.Warnf(context.Background(), "DISABLED_API_KEYS 不是合法 JSON，忽略既有禁用登记")
		return
	}
	if data == nil {
		logging.Warnf(context.Background(), "DISABLED_API_KEYS 结构异常（应为对象），忽略既有禁用登记")
		return
	}
	for rawKey, entry := range data {
		if rawKey == "" {
			continue
		}
		if b, ok := normalizeBlock(entry); ok {
			p.blocks[blockStorageKey(rawKey)] = b
		}
	}
	if len(p.blocks) > 0 {
		logging.Infof(context.Background(), fmt.Sprintf("已载入 %d 条 401/403 禁用登记（这些密钥不会参与轮换）", len(p.blocks)))
	}
}

// publishBlocksLocked updates the config snapshot in the order of pool changes.
func (p *Pool) publishBlocksLocked() func() {
	raw := ""
	if len(p.blocks) > 0 {
		b, err := json.Marshal(p.blocks)
		if err != nil {
			logging.Warnf(context.Background(), "序列化密钥禁用登记失败: "+err.Error())
			return nil
		}
		raw = string(b)
	}
	config.Update(func(s *config.Settings) { s.DisabledAPIKeys = raw })
	return p.onPersist
}

// RecordBlock 登记一枚被上游 401/403 拒绝的密钥。
func (p *Pool) RecordBlock(key string, status int, reason string) Block {
	if status == 0 {
		status = 403
	}
	reason = strings.TrimSpace(reason)
	if r := []rune(reason); len(r) > 400 {
		reason = string(r[:400])
	}
	p.mu.Lock()
	p.loadBlocksLocked()
	entry := Block{Status: status, At: p.now().Format("2006-01-02T15:04:05-07:00"), Reason: reason}
	p.blocks[blockStorageKey(key)] = entry
	persist := p.publishBlocksLocked()
	p.mu.Unlock()
	if persist != nil {
		persist()
	}
	return entry
}

// GetBlock 返回禁用登记。
func (p *Pool) GetBlock(key string) (Block, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadBlocksLocked()
	if b, ok := p.blocks[blockStorageKey(key)]; ok {
		return b, true
	}
	b, ok := p.blocks[key]
	return b, ok
}

// IsBlocked 该密钥是否因 401/403 被禁用。
func (p *Pool) IsBlocked(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadBlocksLocked()
	_, ok := p.blocks[blockStorageKey(key)]
	if !ok {
		_, ok = p.blocks[key]
	}
	return ok
}

// EnableKey clears the disable record and failure state for one key.
func (p *Pool) EnableKey(key string) bool {
	p.mu.Lock()
	p.loadBlocksLocked()
	delete(p.cooldowns, key)
	delete(p.failKinds, key)
	hashed := blockStorageKey(key)
	_, blocked := p.blocks[hashed]
	var persist func()
	if blocked {
		delete(p.blocks, hashed)
		persist = p.publishBlocksLocked()
	}
	p.mu.Unlock()
	if persist != nil {
		persist()
	}
	return blocked
}

// ApplyProbeResults updates only keys for which the probe reached a verdict.
func (p *Pool) ApplyProbeResults(valid, rejected []string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	active := slices.DeleteFunc(slices.Clone(p.keys), func(key string) bool {
		return slices.Contains(rejected, key)
	})
	active = dedupe(append(active, valid...))
	if !slices.Equal(active, p.keys) {
		p.keys = active
		p.resetStackLocked()
	}
	return slices.Clone(p.keys)
}

// ClearAllBlocks 清空全部禁用登记，返回条数。
func (p *Pool) ClearAllBlocks() int { return p.clearBlocks(false) }

func (p *Pool) clearBlocks(cooldowns bool) int {
	p.mu.Lock()
	if cooldowns {
		clear(p.cooldowns)
	}
	p.loadBlocksLocked()
	n := len(p.blocks)
	var persist func()
	if n > 0 {
		clear(p.blocks)
		persist = p.publishBlocksLocked()
	}
	p.mu.Unlock()
	if persist != nil {
		persist()
	}
	return n
}

// Blocks 返回全部禁用登记（存储键 → 登记）。
func (p *Pool) Blocks() map[string]Block {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.loadBlocksLocked()
	out := make(map[string]Block, len(p.blocks))
	for k, v := range p.blocks {
		out[k] = v
	}
	return out
}

// ---- 失败类别 ----

// RecordFailureKind 记录 key 最近一次失败类别（quota / dead / transient）。
func (p *Pool) RecordFailureKind(key, kind string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failKinds[key] = kind
}

// FailureKind 返回 key 最近一次失败类别，默认 transient。
func (p *Pool) FailureKind(key string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if k, ok := p.failKinds[key]; ok && k != "" {
		return k
	}
	return "transient"
}

// ShouldRetrySameKey 最近失败是否为暂时性（允许同 key 重试）。
func (p *Pool) ShouldRetrySameKey(key string) bool { return p.FailureKind(key) == "transient" }

// ClearFailureKinds 清空全部失败类别记录（对应 error_handling.reset_key_failure_kinds）。
// 密钥重测通过后，陈旧的 dead/quota 标记不应继续影响 PVP 的同 key 重试决策。
func (p *Pool) ClearFailureKinds() {
	p.mu.Lock()
	p.failKinds = map[string]string{}
	p.mu.Unlock()
}

// HandleUpstreamError 组合 upstreamerr.Handle 与本池。
func (p *Pool) HandleUpstreamError(ctx context.Context, err error, key string) string {
	return upstreamerr.Handle(ctx, err, key, p)
}

var _ upstreamerr.FailureSink = (*Pool)(nil)

// ---- 取密钥 ----

// GetAvailableKey returns a key for model listing or embedding requests.
func (p *Pool) GetAvailableKey() (string, bool) {
	if pinned, ok := p.ResolvePVPKey(false); ok {
		if p.PinnedKeyAvailable(pinned) {
			return pinned, true
		}
		return "", false
	}
	s := config.Get()
	p.mu.Lock()
	defer p.mu.Unlock()
	polling := strings.EqualFold(strings.TrimSpace(s.KeyRotationStrategy), "polling")
	keys := p.selectKeysLocked(1, polling, func(key string) bool {
		if p.isCooledDownLocked(key) {
			return false
		}
		return polling || p.stats == nil || p.stats.Usage(key, "") < int64(s.APIKeyDailyLimit)
	})
	if len(keys) == 0 {
		p.logNoKeys("没有可用的API密钥（冷却中或达日额度上限）！")
		return "", false
	}
	return keys[0], true
}

// selectKeysLocked visits each candidate once. In fill mode the first eligible
// key stays sticky, even when additional keys are selected for the same batch.
func (p *Pool) selectKeysLocked(limit int, polling bool, eligible func(string) bool) []string {
	selected := make([]string, 0, min(limit, len(p.stack)))
	sticky := -1
	for offset := 0; offset < len(p.stack) && len(selected) < limit; offset++ {
		idx := len(p.stack) - 1 - offset
		if polling {
			if p.pollNext < 0 {
				p.pollNext = len(p.stack) - 1
			}
			idx = p.pollNext
			p.pollNext--
		}
		key := p.stack[idx]
		if !eligible(key) {
			continue
		}
		if len(selected) == 0 {
			sticky = idx
		}
		selected = append(selected, key)
	}
	if !polling && sticky >= 0 {
		key := p.stack[sticky]
		copy(p.stack[sticky:], p.stack[sticky+1:])
		p.stack[len(p.stack)-1] = key
	}
	return selected
}

func (p *Pool) logNoKeys(msg string) {
	if len(p.keys) == 0 {
		logging.Errorf(context.Background(), "没有配置任何 API 密钥！")
	}
	logging.Errorf(context.Background(), msg)
}

// isCooledDownLocked 复用冷却/禁用判断（不重复加锁）。
func (p *Pool) isCooledDownLocked(key string) bool {
	p.loadBlocksLocked()
	if _, ok := p.blocks[blockStorageKey(key)]; ok {
		return true
	}
	if _, ok := p.blocks[key]; ok {
		return true
	}
	until, ok := p.cooldowns[key]
	if !ok {
		return false
	}
	if float64(p.now().UnixNano())/1e9 < until {
		return true
	}
	delete(p.cooldowns, key)
	return false
}

// ShowAllKeys 打印密钥数量与哈希。
func (p *Pool) ShowAllKeys() {
	p.mu.Lock()
	keys := append([]string(nil), p.keys...)
	p.mu.Unlock()
	logging.Infof(context.Background(), fmt.Sprintf("当前可用API key个数: %d (rotation strategy: %s)", len(keys), p.Strategy()))
	for i, k := range keys {
		logging.Infof(context.Background(), fmt.Sprintf("API Key#%d: hash=%s", i, strings.TrimPrefix(redact.KeyHexID(k), "key#")))
	}
}

type ProbeResult uint8

const (
	ProbeUnverified ProbeResult = iota
	ProbeValid
	ProbeRejected
)

// ProbeAPIKey tests access to the models endpoint with a bounded timeout.
func ProbeAPIKey(ctx context.Context, key string) ProbeResult {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	headers := stealth.KeyProbeHeaders()
	headers["x-goog-api-key"] = key
	req, err := httpx.NewJSONRequest(ctx, "GET", strings.TrimRight(gemini.BaseURL, "/")+"/v1beta/models", nil, headers)
	if err != nil {
		logging.Warnf(ctx, redact.KeyHexID(key)+" 探测失败（网络异常）: "+errName(err), "key", redact.KeyID(key))
		return ProbeUnverified
	}
	resp, err := httpx.Do(ctx, req, 15*time.Second)
	if err != nil {
		logging.Warnf(ctx, redact.KeyHexID(key)+" 探测失败（网络异常）: "+errName(err), "key", redact.KeyID(key))
		return ProbeUnverified
	}
	var invalidKey bool
	if resp.StatusCode == http.StatusBadRequest {
		body, err := httpx.ReadAllLimit(resp, 64<<10)
		invalidKey = err == nil && hasInvalidKeyReason(body)
	} else {
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return ProbeValid
	case invalidKey, resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		logging.Infof(ctx, fmt.Sprintf("%s 探测失败: HTTP %d（密钥无效或无权限）", redact.KeyHexID(key), resp.StatusCode), "key", redact.KeyID(key), "status_code", resp.StatusCode)
		return ProbeRejected
	default:
		logging.Warnf(ctx, fmt.Sprintf("%s 探测暂未确认: HTTP %d", redact.KeyHexID(key), resp.StatusCode), "key", redact.KeyID(key), "status_code", resp.StatusCode)
		return ProbeUnverified
	}
}

func hasInvalidKeyReason(body []byte) bool {
	var response struct {
		Error struct {
			Details []struct {
				Type   string `json:"@type"`
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &response) != nil {
		return false
	}
	for _, detail := range response.Error.Details {
		if detail.Type == "type.googleapis.com/google.rpc.ErrorInfo" && detail.Reason == "API_KEY_INVALID" {
			return true
		}
	}
	return false
}

func errName(err error) string {
	if err == nil {
		return ""
	}
	name := fmt.Sprintf("%T", err)
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	return name
}

// ---- 选择密钥（api_key_selection.py） ----

// OutboundRPMThreshold 对应 rpm_threshold = max(1, int(MAX_OUTBOUND_RPM * OUTBOUND_RPM_BACKOFF_FRACTION))。
func OutboundRPMThreshold() int {
	maxRPM := stats.MaxOutboundRPM()
	frac := stats.OutboundRPMBackoffFraction()
	t := int(float64(maxRPM) * frac)
	if t < 1 {
		t = 1
	}
	return t
}

// SelectValidKeys selects a normal rotation batch, giving affinity retries
// priority. A retry loop owns its pinned-key decision separately.
func (p *Pool) SelectValidKeys(ctx context.Context, batchNum int, requestType, model string, preferred []string) []string {
	if batchNum <= 0 || ctx.Err() != nil {
		return nil
	}
	s := config.Get()
	rpmThreshold := OutboundRPMThreshold()
	p.mu.Lock()
	defer p.mu.Unlock()
	var selected []string
	for _, key := range preferred {
		if slices.Contains(selected, key) || !slices.Contains(p.keys, key) {
			continue
		}
		if p.admitKeyLocked(ctx, key, requestType, model, rpmThreshold, s.APIKeyDailyLimit) {
			logging.Infof(ctx, "密钥亲和重试", "event", "key_decision", "decision", "reuse",
				"reason", "暂时性故障或空响应，继续使用原密钥", "request_type", requestType, "model", model, "key", redact.KeyID(key))
			selected = append(selected, key)
			if len(selected) == batchNum {
				return selected
			}
		}
	}

	polling := strings.EqualFold(strings.TrimSpace(s.KeyRotationStrategy), "polling")
	want := batchNum - len(selected)
	if !polling && want > 1 {
		// Fill 模式下 Python 的 get_available_key 每次只返回粘住的栈顶
		//（api_key.py:420-436），select 循环第二次取到同一 key 即 break
		//（api_key_selection.py:244-246），因此每批除亲和重试外只补 1 个
		// 新密钥——这是有意的反风控设计（per-key RPM 更像单一真实用户）。
		want = 1
	}
	additional := p.selectKeysLocked(want, polling, func(key string) bool {
		if slices.Contains(selected, key) || !p.admitKeyLocked(ctx, key, requestType, model, rpmThreshold, s.APIKeyDailyLimit) {
			return false
		}
		logging.Infof(ctx, "", "event", "key_decision", "decision", "select", "reason", "按当前轮换策略选取可用密钥",
			"request_type", requestType, "model", model, "key", redact.KeyID(key))
		return true
	})
	selected = append(selected, additional...)
	if len(selected) == 0 {
		logging.Warnf(ctx, "无可用密钥：均处于冷却中，或已达每分钟/每日限额", "request_type", requestType, "model", model)
	}
	return selected
}

func (p *Pool) admitKeyLocked(ctx context.Context, key, requestType, model string, rpmThreshold, dailyLimit int) bool {
	reason := ""
	if p.isCooledDownLocked(key) {
		reason = "密钥处于冷却或已禁用"
	} else if p.stats != nil {
		switch p.stats.AdmitOutbound(key, rpmThreshold, dailyLimit) {
		case stats.OutboundMinuteLimit:
			reason = "达到 RPM 阈值"
		case stats.OutboundDailyLimit:
			reason = "达到每日限额"
		case stats.OutboundTrackingFull:
			reason = "RPM 统计容量已满"
		}
	}
	if reason == "" {
		return true
	}
	logging.Infof(ctx, "", "event", "key_decision", "decision", "skip", "reason", reason,
		"request_type", requestType, "model", model, "key", redact.KeyID(key))
	return false
}

// ---- PVP（pvp.py） ----

// IsPVPEnabled 对应 is_pvp_enabled。
func IsPVPEnabled() bool {
	s := config.Get()
	return s.PvpMode && s.PvpKey != ""
}

// PVPMaxRetries 对应 get_pvp_max_retries。
func PVPMaxRetries() int {
	n := config.Get().PvpMaxRetries
	if n < 1 {
		return DefaultPVPMaxRetries
	}
	return n
}

// SanitizePVPSelector 对应 sanitize_pvp_selector：完整密钥只保留末 6 位。
func SanitizePVPSelector(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) < 20 || strings.Contains(raw, "#") {
		return raw
	}
	return raw[len(raw)-6:]
}

// ResolvePVPKey 对应 resolve_pvp_key。
func (p *Pool) ResolvePVPKey(force bool) (string, bool) {
	if !force && !IsPVPEnabled() {
		return "", false
	}
	p.mu.Lock()
	pool := append([]string(nil), p.keys...)
	p.mu.Unlock()
	selector := config.Get().PvpKey
	key, reason := "", ""
	switch {
	case containsString(pool, selector):
		key = selector
	case strings.HasPrefix(selector, "#"):
		idx, err := strconv.Atoi(selector[1:])
		switch {
		case err != nil:
			reason = "序号格式无效"
		case idx < 0 || idx >= len(pool):
			reason = fmt.Sprintf("序号 %d 超出密钥池范围（0..%d）", idx, len(pool)-1)
		default:
			key = pool[idx]
		}
	case isDigits(selector):
		idx, _ := strconv.Atoi(selector)
		if idx < 0 || idx >= len(pool) {
			reason = fmt.Sprintf("序号 %d 超出密钥池范围（0..%d）", idx, len(pool)-1)
		} else {
			key = pool[idx]
		}
	case strings.Contains(selector, "#"):
		parts := strings.SplitN(selector, "#", 2)
		hexValue, hexErr := strconv.ParseUint(parts[1], 16, 24)
		decimalValue, decimalErr := strconv.ParseUint(parts[1], 10, 24)
		preferHex := len(parts[1]) == 6 || !isDigits(parts[1])
		for _, k := range pool {
			hash := uint64(redact.KeyHash(k) & 0xFFFFFF)
			// 面板使用 6 位十六进制，也兼容旧的十进制日志标识。
			if preferHex && hexErr == nil && hash == hexValue {
				key = k
				break
			}
			if key == "" && decimalErr == nil && hash == decimalValue {
				key = k
			}
		}
		reason = "哈希标识在当前密钥池中不存在"
	case len(selector) >= MinFragmentLen:
		var matches []string
		for _, k := range pool {
			if strings.Contains(k, selector) {
				matches = append(matches, k)
			}
		}
		switch len(matches) {
		case 1:
			key = matches[0]
		case 0:
			reason = "片段未匹配到任何密钥"
		default:
			reason = fmt.Sprintf("片段匹配到 %d 个密钥，需要更长的片段", len(matches))
		}
	default:
		reason = "片段过短（至少 4 位）"
	}
	if len(pool) == 0 {
		reason = "密钥池为空"
	}
	if key == "" {
		pvpWarnedMu.Lock()
		if !pvpWarned[selector] {
			pvpWarned[selector] = true
			logging.Warnf(context.Background(), fmt.Sprintf("PVP 模式：选择器未匹配到密钥（%s），回退到正常轮换策略，匹配后将自动钉住", reason), "request_type", "pvp")
		}
		pvpWarnedMu.Unlock()
		return "", false
	}
	pvpLastMu.Lock()
	changed := pvpLastKey != key || !pvpPinnedLog
	pvpLastKey = key
	pvpPinnedLog = true
	pvpLastMu.Unlock()
	pvpWarnedMu.Lock()
	delete(pvpWarned, selector)
	pvpWarnedMu.Unlock()
	if changed {
		logging.Infof(context.Background(), fmt.Sprintf("PVP 模式已激活：钉住 %s 持续重试（最大 %d 次）", redact.KeyHexID(key), PVPMaxRetries()), "request_type", "pvp")
	}
	return key, true
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// PinnedKeyAvailable checks membership and permanent denial without applying
// the normal rotation cooldown or quota to an explicitly pinned key.
func (p *Pool) PinnedKeyAvailable(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pinnedKeyAvailableLocked(key)
}

// AdmitPinnedOutbound checks the selected key again and records its dispatch.
func (p *Pool) AdmitPinnedOutbound(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.pinnedKeyAvailableLocked(key) {
		return false
	}
	if p.stats != nil {
		p.stats.RecordOutbound(key, "")
	}
	return true
}

func (p *Pool) pinnedKeyAvailableLocked(key string) bool {
	p.loadBlocksLocked()
	_, blocked := p.blocks[blockStorageKey(key)]
	return slices.Contains(p.keys, key) && !blocked && p.failKinds[key] != "dead"
}

// ResetPVPState 清除钉住/告警状态（密钥池更新后调用）。
func ResetPVPState() {
	pvpWarnedMu.Lock()
	pvpWarned = map[string]bool{}
	pvpWarnedMu.Unlock()
	pvpLastMu.Lock()
	pvpLastKey = ""
	pvpPinnedLog = false
	pvpLastMu.Unlock()
}
