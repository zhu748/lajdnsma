// Package stats 对应 app/utils/stats.py：调用计数、分钟桶、per-key RPM 滑动窗口。
package stats

import (
	"os"
	"sort"
	"strconv"
	"sync"
	"time"

	"lajdnsma-go/internal/redact"
)

const (
	rpmWindowSeconds    = 60.0
	rpmWindowMaxEntries = 120
	maxTrackedKeys      = 4096
)

type bucket struct {
	Calls  int64 `json:"calls"`
	Tokens int64 `json:"tokens"`
}

type Manager struct {
	mu             sync.Mutex
	apiKeyCounts   map[string]int64
	modelCounts    map[string]int64
	apiModelCounts map[string]map[string]int64
	apiKeyTokens   map[string]int64
	modelTokens    map[string]int64
	apiModelTokens map[string]map[string]int64
	timeBuckets    map[int64]*bucket
	periodTotal    bucket
	rpm            map[string][]float64
	generation     int64
	periodStarted  time.Time
	lastCleanup    time.Time
}

func NewManager() *Manager {
	return &Manager{
		apiKeyCounts:   map[string]int64{},
		modelCounts:    map[string]int64{},
		apiModelCounts: map[string]map[string]int64{},
		apiKeyTokens:   map[string]int64{},
		modelTokens:    map[string]int64{},
		apiModelTokens: map[string]map[string]int64{},
		timeBuckets:    map[int64]*bucket{},
		rpm:            map[string][]float64{},
		periodStarted:  time.Now(),
		lastCleanup:    time.Now(),
	}
}

// Default 是进程级统计管理器。
var Default = NewManager()

func minuteTS(t time.Time) int64 { return t.Unix() / 60 * 60 }

// MaxOutboundRPM 对应 MAX_OUTBOUND_RPM（默认 15）。
func MaxOutboundRPM() int {
	if v, err := strconv.Atoi(os.Getenv("MAX_OUTBOUND_RPM")); err == nil && v > 0 {
		return v
	}
	return 15
}

// OutboundRPMBackoffFraction 对应 OUTBOUND_RPM_BACKOFF_FRACTION（默认 0.8）。
func OutboundRPMBackoffFraction() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("OUTBOUND_RPM_BACKOFF_FRACTION"), 64); err == nil && v > 0 && v <= 1 {
		return v
	}
	return 0.8
}

// Update 对应 update_stats：记录一次完成的调用。
func (m *Manager) Update(apiKey, model string, tokens int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if tokens < 0 {
		tokens = 0
	}
	m.apiKeyCounts[apiKey]++
	m.modelCounts[model]++
	if m.apiModelCounts[apiKey] == nil {
		m.apiModelCounts[apiKey] = map[string]int64{}
	}
	m.apiModelCounts[apiKey][model]++
	m.apiKeyTokens[apiKey] += tokens
	m.modelTokens[model] += tokens
	if m.apiModelTokens[apiKey] == nil {
		m.apiModelTokens[apiKey] = map[string]int64{}
	}
	m.apiModelTokens[apiKey][model] += tokens
	ts := minuteTS(time.Now())
	b := m.timeBuckets[ts]
	if b == nil {
		b = &bucket{}
		m.timeBuckets[ts] = b
	}
	b.Calls++
	b.Tokens += tokens
	m.periodTotal.Calls++
	m.periodTotal.Tokens += tokens
}

// OutboundLimit describes why an outbound request could not be admitted.
type OutboundLimit uint8

const (
	OutboundAllowed OutboundLimit = iota
	OutboundMinuteLimit
	OutboundDailyLimit
	OutboundTrackingFull
)

// AdmitOutbound checks limits and records the admitted request under one lock.
func (m *Manager) AdmitOutbound(apiKey string, rpmLimit, dailyLimit int) OutboundLimit {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := float64(time.Now().UnixMilli()) / 1000
	window := trimRPMWindow(m.rpm[apiKey], now-rpmWindowSeconds)
	if len(window) >= rpmLimit {
		return OutboundMinuteLimit
	}
	if m.apiKeyCounts[apiKey] >= int64(dailyLimit) {
		return OutboundDailyLimit
	}
	if !m.recordOutboundLocked(apiKey, window, now, rpmLimit) {
		return OutboundTrackingFull
	}
	return OutboundAllowed
}

// RecordOutbound records an outbound request whose key was selected explicitly.
func (m *Manager) RecordOutbound(apiKey, _ string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := float64(time.Now().UnixMilli()) / 1000
	window := trimRPMWindow(m.rpm[apiKey], now-rpmWindowSeconds)
	m.recordOutboundLocked(apiKey, window, now, max(rpmWindowMaxEntries, MaxOutboundRPM()))
}

func (m *Manager) recordOutboundLocked(apiKey string, window []float64, now float64, limit int) bool {
	if _, known := m.rpm[apiKey]; !known && len(m.rpm) >= maxTrackedKeys {
		m.cleanRPMWindowsLocked(now - rpmWindowSeconds)
		if len(m.rpm) >= maxTrackedKeys {
			return false
		}
	}
	if len(window) >= limit {
		window = window[len(window)-limit+1:]
	}
	m.rpm[apiKey] = append(window, now)
	return true
}

func (m *Manager) cleanRPMWindowsLocked(cutoff float64) {
	for key, window := range m.rpm {
		if len(window) == 0 || window[len(window)-1] < cutoff {
			delete(m.rpm, key)
		}
	}
}

func trimRPMWindow(window []float64, cutoff float64) []float64 {
	i := 0
	for i < len(window) && window[i] < cutoff {
		i++
	}
	return window[i:]
}

// CallsLastMinuteForKey 返回 key 最近 60 秒的发射次数。
func (m *Manager) CallsLastMinuteForKey(apiKey string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := float64(time.Now().UnixMilli()) / 1000
	window := trimRPMWindow(m.rpm[apiKey], now-rpmWindowSeconds)
	if len(window) > 0 {
		m.rpm[apiKey] = window
	} else {
		delete(m.rpm, apiKey)
	}
	return len(window)
}

// Usage 返回 key 自上次重置以来的调用次数（model 非空时为该模型的次数）。
func (m *Manager) Usage(apiKey string, model string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if model != "" {
		return m.apiModelCounts[apiKey][model]
	}
	return m.apiKeyCounts[apiKey]
}

// CallsLast24H 返回自上次每日重置以来的总调用次数。
func (m *Manager) CallsLast24H() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.periodTotal.Calls
}

func (m *Manager) sumBuckets(field string, cutoff int64) int64 {
	var n int64
	for ts, b := range m.timeBuckets {
		if ts < cutoff {
			continue
		}
		if field == "tokens" {
			n += b.Tokens
		} else {
			n += b.Calls
		}
	}
	return n
}

func (m *Manager) sumSince(field string, d time.Duration) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sumBuckets(field, minuteTS(time.Now().Add(-d)))
}

func (m *Manager) CallsLastHour() int64    { return m.sumSince("calls", time.Hour) }
func (m *Manager) CallsLastMinute() int64  { return m.sumSince("calls", time.Minute) }
func (m *Manager) TokensLast24H() int64    { return m.sumSince("tokens", 24*time.Hour) }
func (m *Manager) TokensLastHour() int64   { return m.sumSince("tokens", time.Hour) }
func (m *Manager) TokensLastMinute() int64 { return m.sumSince("tokens", time.Minute) }

// TokensLast24HTotal 返回自上次重置以来的 token 总量。
func (m *Manager) TokensLast24HTotal() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.periodTotal.Tokens
}

type Point struct {
	Time  string `json:"time"`
	Value int64  `json:"value"`
}

// Activity is a dashboard snapshot taken at a single point in the stats period.
type Activity struct {
	PeriodStartedAt time.Time
	TotalCalls      int64
	HourlyCalls     int64
	MinuteCalls     int64
	TotalTokens     int64
	HourlyTokens    int64
	MinuteTokens    int64
	CallsSeries     []Point
	TokensSeries    []Point
}

func (m *Manager) Activity(minutes int) Activity {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	current := minuteTS(now)
	hourCutoff := minuteTS(now.Add(-time.Hour))
	minuteCutoff := minuteTS(now.Add(-time.Minute))
	result := Activity{
		PeriodStartedAt: m.periodStarted,
		TotalCalls:      m.periodTotal.Calls, TotalTokens: m.periodTotal.Tokens,
	}
	for timestamp := hourCutoff; timestamp <= current; timestamp += 60 {
		if b := m.timeBuckets[timestamp]; b != nil {
			result.HourlyCalls += b.Calls
			result.HourlyTokens += b.Tokens
			if timestamp >= minuteCutoff {
				result.MinuteCalls += b.Calls
				result.MinuteTokens += b.Tokens
			}
		}
	}
	result.CallsSeries, result.TokensSeries = m.timeSeriesLocked(now, minutes)
	return result
}

// TimeSeries 返回最近 minutes 分钟的（调用, token）序列。
//
// 与 Python 版 get_time_series_data 保持一致：序列包含 minutes+1 个点
// （从 now-minutes 到 now，含首尾），下游前端按数组长度直接绘图。
func (m *Manager) TimeSeries(minutes int) (calls, tokens []Point) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.timeSeriesLocked(time.Now(), minutes)
}

func (m *Manager) timeSeriesLocked(now time.Time, minutes int) (calls, tokens []Point) {
	minutes = max(0, minutes)
	n := minutes + 1
	calls = make([]Point, 0, n)
	tokens = make([]Point, 0, n)
	for i := minutes; i >= 0; i-- {
		t := now.Add(-time.Duration(i) * time.Minute)
		ts := minuteTS(t)
		label := t.Format("15:04")
		b := m.timeBuckets[ts]
		if b == nil {
			calls = append(calls, Point{label, 0})
			tokens = append(tokens, Point{label, 0})
			continue
		}
		calls = append(calls, Point{label, b.Calls})
		tokens = append(tokens, Point{label, b.Tokens})
	}
	return
}

type ModelStat struct {
	Calls  int64 `json:"calls"`
	Tokens int64 `json:"tokens"`
}

type KeyStat struct {
	APIKey       string               `json:"api_key"`
	Calls24H     int64                `json:"calls_24h"`
	TotalTokens  int64                `json:"total_tokens"`
	Limit        int                  `json:"limit"`
	UsagePercent float64              `json:"usage_percent"`
	ModelStats   map[string]ModelStat `json:"model_stats"`
}

// roundPy2 等价于 Python 的 round(v, 2)：按十进制正确舍入、tie 取偶。
//
// 不能直接用 math.Round(v*100)/100 —— 那是「先乘再四舍五入」，在 2.675 这类
// 二进制无法精确表示的边界上会比 CPython 多进一位。strconv.FormatFloat 做的是
// 正确舍入的定点数转换（tie 取偶），与 CPython 的 _Py_dg_dtoa 结果逐位一致。
func roundPy2(v float64) float64 {
	f, err := strconv.ParseFloat(strconv.FormatFloat(v, 'f', 2, 64), 64)
	if err != nil {
		return v
	}
	return f
}

// APIKeyStats 汇总每个密钥的用量，按 usage_percent 降序。
func (m *Manager) APIKeyStats(keys []string, dailyLimit int) []KeyStat {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]KeyStat, 0, len(keys))
	for _, key := range keys {
		st := KeyStat{
			APIKey:      redact.KeyID(key),
			Calls24H:    m.apiKeyCounts[key],
			TotalTokens: m.apiKeyTokens[key],
			Limit:       dailyLimit,
			ModelStats:  map[string]ModelStat{},
		}
		for model, c := range m.apiModelCounts[key] {
			st.ModelStats[model] = ModelStat{Calls: c, Tokens: m.apiModelTokens[key][model]}
		}
		if dailyLimit > 0 {
			st.UsagePercent = roundPy2(float64(st.Calls24H) / float64(dailyLimit) * 100)
		}
		out = append(out, st)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UsagePercent > out[j].UsagePercent })
	return out
}

// Cleanup 删除 24 小时前的时间桶。
func (m *Manager) Cleanup() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	cutoff := minuteTS(now.Add(-24 * time.Hour))
	for ts := range m.timeBuckets {
		if ts < cutoff {
			delete(m.timeBuckets, ts)
		}
	}
	m.cleanRPMWindowsLocked(float64(now.UnixMilli())/1000 - rpmWindowSeconds)
	m.lastCleanup = now
}

// MaybeCleanup 每小时清理一次（force 强制）。
func (m *Manager) MaybeCleanup(force bool) {
	m.mu.Lock()
	due := time.Since(m.lastCleanup) > time.Hour
	m.mu.Unlock()
	if force || due {
		m.Cleanup()
	}
}

// PeriodStartedAt 返回当前统计周期的开始时间。
func (m *Manager) PeriodStartedAt() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.periodStarted
}

// Reset 清空全部统计（每日 15:00 定时任务）。
func (m *Manager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.generation++
	m.apiKeyCounts = map[string]int64{}
	m.modelCounts = map[string]int64{}
	m.apiModelCounts = map[string]map[string]int64{}
	m.apiKeyTokens = map[string]int64{}
	m.modelTokens = map[string]int64{}
	m.apiModelTokens = map[string]map[string]int64{}
	m.timeBuckets = map[int64]*bucket{}
	m.periodTotal = bucket{}
	m.rpm = map[string][]float64{}
	m.periodStarted = time.Now()
}
