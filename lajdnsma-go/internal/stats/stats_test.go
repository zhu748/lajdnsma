package stats

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"lajdnsma-go/internal/redact"
)

func TestUpdateAccumulatesCounters(t *testing.T) {
	m := NewManager()
	m.Update("key-1", "gemini-2.5-pro", 100)
	m.Update("key-1", "gemini-2.5-flash", 50)
	m.Update("key-2", "gemini-2.5-pro", 0)
	m.Update("key-3", "gemini-2.5-pro", -5) // 负数 token 记 0，但调用仍计数

	if got := m.CallsLast24H(); got != 4 {
		t.Fatalf("CallsLast24H() = %d，期望 4", got)
	}
	if got := m.TokensLast24HTotal(); got != 150 {
		t.Fatalf("TokensLast24HTotal() = %d，期望 150", got)
	}
	if got := m.TokensLast24H(); got != 150 {
		t.Fatalf("TokensLast24H() = %d，期望 150", got)
	}
	cases := []struct {
		key, model string
		want       int64
	}{
		{"key-1", "", 2},
		{"key-1", "gemini-2.5-pro", 1},
		{"key-1", "gemini-2.5-flash", 1},
		{"key-1", "unknown-model", 0},
		{"key-2", "", 1},
		{"key-3", "", 1},
		{"missing", "", 0},
	}
	for _, tc := range cases {
		if got := m.Usage(tc.key, tc.model); got != tc.want {
			t.Errorf("Usage(%q, %q) = %d，期望 %d", tc.key, tc.model, got, tc.want)
		}
	}
	// Update 只写分钟桶，不写 outbound RPM 窗口；RPM 计数仅由 RecordOutbound 记录。
	if got := m.CallsLastMinuteForKey("key-1"); got != 0 {
		t.Fatalf("Update 不应写 RPM 窗口，CallsLastMinuteForKey(key-1) = %d", got)
	}
	if got := m.CallsLastMinuteForKey("missing"); got != 0 {
		t.Fatalf("CallsLastMinuteForKey(missing) = %d，期望 0", got)
	}
	if got := m.TokensLastMinute(); got != 150 {
		t.Fatalf("TokensLastMinute() = %d，期望 150", got)
	}
	if got := m.CallsLastMinute(); got != 4 {
		t.Fatalf("CallsLastMinute() = %d，期望 4", got)
	}
}

func TestRecordOutboundAndWindowTrim(t *testing.T) {
	m := NewManager()
	for i := 0; i < 3; i++ {
		m.RecordOutbound("key-1", "gemini-2.5-pro")
	}
	if got := m.CallsLastMinuteForKey("key-1"); got != 3 {
		t.Fatalf("CallsLastMinuteForKey = %d，期望 3", got)
	}
	// 注入一条过期记录，读取时应被裁剪掉。
	now := float64(time.Now().UnixMilli()) / 1000
	m.mu.Lock()
	m.rpm["key-2"] = []float64{now - 120, now}
	m.mu.Unlock()
	if got := m.CallsLastMinuteForKey("key-2"); got != 1 {
		t.Fatalf("过期记录应被裁剪，CallsLastMinuteForKey = %d，期望 1", got)
	}
}

func TestActivitySnapshotWindowsAndReset(t *testing.T) {
	m := NewManager()
	m.Update("key-1", "model", 10)
	now := time.Now()
	m.timeBuckets[minuteTS(now.Add(-15*time.Minute))] = &bucket{Calls: 2, Tokens: 20}
	m.timeBuckets[minuteTS(now.Add(-2*time.Hour))] = &bucket{Calls: 3, Tokens: 30}
	m.periodTotal = bucket{Calls: 6, Tokens: 60}

	snapshot := m.Activity(30)
	if snapshot.TotalCalls != 6 || snapshot.HourlyCalls != 3 || snapshot.MinuteCalls != 1 ||
		snapshot.TotalTokens != 60 || snapshot.HourlyTokens != 30 || snapshot.MinuteTokens != 10 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	if len(snapshot.CallsSeries) != 31 || len(snapshot.TokensSeries) != 31 {
		t.Fatalf("unexpected series lengths: %d, %d", len(snapshot.CallsSeries), len(snapshot.TokensSeries))
	}
	m.Reset()
	if reset := m.Activity(0); reset.TotalCalls != 0 || reset.HourlyTokens != 0 ||
		reset.CallsSeries[0].Value != 0 || reset.PeriodStartedAt.Before(snapshot.PeriodStartedAt) {
		t.Fatalf("snapshot after reset = %+v", reset)
	}
}

func TestTimeSeriesShape(t *testing.T) {
	m := NewManager()
	m.Update("key-1", "gemini-2.5-pro", 100)
	m.Update("key-1", "gemini-2.5-pro", 50)

	before := time.Now().Format("15:04")
	calls, tokens := m.TimeSeries(5)
	after := time.Now().Format("15:04")

	// 与 Python get_time_series_data 一致：minutes+1 个点（含首尾）。
	if len(calls) != 6 {
		t.Fatalf("calls 序列长度 = %d，期望 6", len(calls))
	}
	if len(tokens) != 6 {
		t.Fatalf("tokens 序列长度 = %d，期望 6", len(tokens))
	}
	labelRe := regexp.MustCompile(`^\d{2}:\d{2}$`)
	var callSum, tokenSum int64
	for i := range calls {
		if !labelRe.MatchString(calls[i].Time) {
			t.Fatalf("第 %d 个时间标签 = %q，不符合 %%H:%%M", i, calls[i].Time)
		}
		if tokens[i].Time != calls[i].Time {
			t.Fatalf("第 %d 个标签不一致：calls=%q tokens=%q", i, calls[i].Time, tokens[i].Time)
		}
		callSum += calls[i].Value
		tokenSum += tokens[i].Value
	}
	if callSum != 2 {
		t.Fatalf("序列内调用总数 = %d，期望 2", callSum)
	}
	if tokenSum != 150 {
		t.Fatalf("序列内 token 总数 = %d，期望 150", tokenSum)
	}
	last := calls[len(calls)-1].Time
	if last != before && last != after {
		t.Fatalf("最后一个标签 = %q，期望 %q 或 %q", last, before, after)
	}

	if len(mustTimeSeries(t, m, 0)) != 1 {
		t.Fatal("TimeSeries(0) 应返回 1 个点")
	}
}

func mustTimeSeries(t *testing.T, m *Manager, minutes int) []Point {
	t.Helper()
	calls, _ := m.TimeSeries(minutes)
	return calls
}

func TestAPIKeyStats(t *testing.T) {
	m := NewManager()
	for i := 0; i < 5; i++ {
		m.Update("key-a", "gemini-2.5-pro", 10)
	}
	for i := 0; i < 2; i++ {
		m.Update("key-b", "gemini-2.5-flash", 7)
	}
	m.Update("key-c", "gemini-2.5-pro", 0)

	keys := []string{"key-c", "key-a", "key-b"}
	got := m.APIKeyStats(keys, 10)
	if len(got) != 3 {
		t.Fatalf("统计条数 = %d，期望 3", len(got))
	}
	// 按 usage_percent 降序：key-a 50% > key-b 20% > key-c 0%
	wantOrder := []struct {
		key          string
		calls, token int64
		percent      float64
	}{
		{"key-a", 5, 50, 50},
		{"key-b", 2, 14, 20},
		{"key-c", 1, 0, 10},
	}
	for i, want := range wantOrder {
		st := got[i]
		if st.APIKey != redact.KeyID(want.key) {
			t.Fatalf("第 %d 条 api_key = %q，期望 %q", i, st.APIKey, redact.KeyID(want.key))
		}
		if strings.Contains(st.APIKey, want.key) {
			t.Fatalf("api_key 不应包含明文：%q", st.APIKey)
		}
		if st.Calls24H != want.calls || st.TotalTokens != want.token {
			t.Fatalf("第 %d 条 calls/tokens = %d/%d，期望 %d/%d", i, st.Calls24H, st.TotalTokens, want.calls, want.token)
		}
		if st.Limit != 10 {
			t.Fatalf("第 %d 条 limit = %d，期望 10", i, st.Limit)
		}
		if st.UsagePercent != want.percent {
			t.Fatalf("第 %d 条 usage_percent = %v，期望 %v", i, st.UsagePercent, want.percent)
		}
	}
	if st := got[0]; st.ModelStats["gemini-2.5-pro"] != (ModelStat{Calls: 5, Tokens: 50}) {
		t.Fatalf("model_stats 异常：%#v", st.ModelStats)
	}

	// dailyLimit<=0 时 usage_percent 恒为 0，且保持输入顺序。
	zero := m.APIKeyStats([]string{"key-b", "key-a"}, 0)
	if zero[0].UsagePercent != 0 || zero[1].UsagePercent != 0 {
		t.Fatalf("dailyLimit=0 时 usage_percent 应为 0：%#v", zero)
	}
	if zero[0].APIKey != redact.KeyID("key-b") || zero[0].Limit != 0 {
		t.Fatalf("dailyLimit=0 时不应重排：%#v", zero)
	}
}

func TestAPIKeyStatsUsagePercentRounding(t *testing.T) {
	m := NewManager()
	m.Update("k", "m", 0) // 1 次调用
	got := m.APIKeyStats([]string{"k"}, 3)
	if len(got) != 1 {
		t.Fatalf("统计条数 = %d", len(got))
	}
	// 1/3 = 33.333...% → 保留两位小数 33.33
	if got[0].UsagePercent != 33.33 {
		t.Fatalf("usage_percent = %v，期望 33.33", got[0].UsagePercent)
	}
}

func TestResetClearsEverything(t *testing.T) {
	m := NewManager()
	start := m.PeriodStartedAt()
	m.Update("key-1", "gemini-2.5-pro", 100)
	m.RecordOutbound("key-1", "gemini-2.5-pro")
	time.Sleep(time.Millisecond)

	m.Reset()

	if got := m.CallsLast24H(); got != 0 {
		t.Fatalf("Reset 后 CallsLast24H = %d", got)
	}
	if got := m.TokensLast24HTotal(); got != 0 {
		t.Fatalf("Reset 后 TokensLast24HTotal = %d", got)
	}
	if got := m.Usage("key-1", ""); got != 0 {
		t.Fatalf("Reset 后 Usage = %d", got)
	}
	if got := m.CallsLastMinuteForKey("key-1"); got != 0 {
		t.Fatalf("Reset 后 CallsLastMinuteForKey = %d", got)
	}
	calls, tokens := m.TimeSeries(3)
	for i := range calls {
		if calls[i].Value != 0 || tokens[i].Value != 0 {
			t.Fatalf("Reset 后时间序列非零：%v / %v", calls[i], tokens[i])
		}
	}
	if !m.PeriodStartedAt().After(start) {
		t.Fatalf("Reset 后 PeriodStartedAt 未更新：%v -> %v", start, m.PeriodStartedAt())
	}
	if st := m.APIKeyStats([]string{"key-1"}, 10); st[0].Calls24H != 0 || st[0].TotalTokens != 0 {
		t.Fatalf("Reset 后 APIKeyStats 非零：%#v", st[0])
	}
}

func TestCleanupDropsOldBuckets(t *testing.T) {
	m := NewManager()
	now := time.Now()
	old := minuteTS(now.Add(-25 * time.Hour))
	recent := minuteTS(now)
	m.mu.Lock()
	m.timeBuckets[old] = &bucket{Calls: 9, Tokens: 9}
	m.timeBuckets[recent] = &bucket{Calls: 1, Tokens: 1}
	m.mu.Unlock()

	m.Cleanup()

	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.timeBuckets[old]; ok {
		t.Fatal("25 小时前的桶应被清理")
	}
	if _, ok := m.timeBuckets[recent]; !ok {
		t.Fatal("当前分钟的桶不应被清理")
	}
}

func TestOutboundRPMConfig(t *testing.T) {
	t.Setenv("MAX_OUTBOUND_RPM", "7")
	if got := MaxOutboundRPM(); got != 7 {
		t.Fatalf("MaxOutboundRPM() = %d，期望 7", got)
	}
	t.Setenv("MAX_OUTBOUND_RPM", "abc")
	if got := MaxOutboundRPM(); got != 15 {
		t.Fatalf("非法值应回退 15，实际 %d", got)
	}

	t.Setenv("OUTBOUND_RPM_BACKOFF_FRACTION", "0.5")
	if got := OutboundRPMBackoffFraction(); got != 0.5 {
		t.Fatalf("OutboundRPMBackoffFraction() = %v，期望 0.5", got)
	}
	for _, bad := range []string{"1.5", "0", "-0.1", "abc"} {
		t.Setenv("OUTBOUND_RPM_BACKOFF_FRACTION", bad)
		if got := OutboundRPMBackoffFraction(); got != 0.8 {
			t.Fatalf("非法值 %q 应回退 0.8，实际 %v", bad, got)
		}
	}
}

// TestRoundPy2MatchesCPython 期望值由 CPython 3.12 的 round(v, 2) 实测得到。
// 重点覆盖二进制无法精确表示的 tie 边界：先乘再四舍五入（math.Round(v*100)/100）
// 会在 2.675、1.005 这类值上与 CPython 分道扬镳。
func TestRoundPy2MatchesCPython(t *testing.T) {
	cases := []struct{ in, want float64 }{
		{0.125, 0.12}, {2.675, 2.67}, {12.345, 12.35}, {33.335, 33.34},
		{66.665, 66.67}, {0.005, 0.01}, {0.015, 0.01}, {0.025, 0.03},
		{99.995, 100}, {1.005, 1.0}, {1.015, 1.01}, {50.0, 50.0},
		{16.666666666666668, 16.67}, {33.33333333333333, 33.33},
		{0, 0}, {100, 100},
	}
	for _, tc := range cases {
		if got := roundPy2(tc.in); got != tc.want {
			t.Errorf("roundPy2(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestOutboundWindowTracksConfiguredLimitAbove120(t *testing.T) {
	m := NewManager()
	const limit = 150
	for i := range limit {
		if got := m.AdmitOutbound("key", limit, 1000); got != OutboundAllowed {
			t.Fatalf("request %d was refused with %v", i+1, got)
		}
	}
	if got := m.AdmitOutbound("key", limit, 1000); got != OutboundMinuteLimit {
		t.Fatalf("admission after %d requests returned %v", limit, got)
	}
	if got := m.CallsLastMinuteForKey("key"); got != limit {
		t.Fatalf("recorded %d requests, want %d", got, limit)
	}
}
