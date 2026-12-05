package ratelimit

import (
	"errors"
	"testing"
	"time"
)

// withStableMinute 在同一个分钟桶内执行 fn。
// Check 以 time.Now() 计算分钟键，若 fn 执行期间跨过分钟边界，计数会被重置，
// 断言将不稳定；此时换一个全新 Limiter 重来（毫秒级操作，重试几乎不会发生）。
func withStableMinute(t *testing.T, fn func(l *Limiter)) {
	t.Helper()
	for attempt := 0; attempt < 10; attempt++ {
		start := time.Now().Unix() / 60
		l := New()
		fn(l)
		if time.Now().Unix()/60 == start {
			return
		}
	}
	t.Fatal("连续 10 次调用都跨过分钟边界，无法稳定断言")
}

// runCheck 对同一 (host, path) 连续调用 Check n 次并返回每次结果。
func runCheck(t *testing.T, host, path string, maxPerMinute, maxPerDay, n int) []error {
	t.Helper()
	var errs []error
	withStableMinute(t, func(l *Limiter) {
		errs = make([]error, 0, n)
		for i := 0; i < n; i++ {
			errs = append(errs, l.Check(host, path, maxPerMinute, maxPerDay))
		}
	})
	return errs
}

func requireLimited(t *testing.T, err error, want string) {
	t.Helper()
	var le *ErrLimited
	if !errors.As(err, &le) {
		t.Fatalf("期望 *ErrLimited，实际 %T: %v", err, err)
	}
	if le.Message != want {
		t.Fatalf("Message = %q，期望 %q", le.Message, want)
	}
	if le.Error() != want {
		t.Fatalf("Error() = %q，期望 %q", le.Error(), want)
	}
}

func TestMinuteLimitTriggersAtNthRequest(t *testing.T) {
	cases := []struct {
		name      string
		maxPerMin int
		maxPerDay int
	}{
		{"perMinute=1", 1, 1000},
		{"perMinute=3", 3, 1000},
		{"perMinute=5", 5, 1000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			errs := runCheck(t, "203.0.113.7", "/v1beta/models", tc.maxPerMin, tc.maxPerDay, tc.maxPerMin+2)
			for i := 0; i < tc.maxPerMin; i++ {
				if errs[i] != nil {
					t.Fatalf("第 %d 次调用不应被限流，实际 %v", i+1, errs[i])
				}
			}
			for i := tc.maxPerMin; i < len(errs); i++ {
				requireLimited(t, errs[i], "Too many requests per minute")
			}
		})
	}
}

func TestDayLimitTriggersIndependently(t *testing.T) {
	// 分钟额度足够大，只有日桶能触发限流。
	errs := runCheck(t, "198.51.100.9", "/v1/chat/completions", 1000, 2, 4)
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("前 2 次不应被限流：%v %v", errs[0], errs[1])
	}
	requireLimited(t, errs[2], "Too many requests per day from this IP")
	requireLimited(t, errs[3], "Too many requests per day from this IP")
}

func TestMinuteCheckPrecedesDayCheck(t *testing.T) {
	// 两个桶都自增后再判定，且分钟判定在前：日额度先耗尽时报日限流，
	// 之后连分钟额度也耗尽时改报分钟限流。
	errs := runCheck(t, "192.0.2.5", "/v1/responses", 5, 2, 6)
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("前 2 次不应被限流：%v %v", errs[0], errs[1])
	}
	for i := 2; i <= 4; i++ {
		requireLimited(t, errs[i], "Too many requests per day from this IP")
	}
	requireLimited(t, errs[5], "Too many requests per minute")
}

func TestDifferentHostAndPathAreIndependent(t *testing.T) {
	var errs []error
	withStableMinute(t, func(l *Limiter) {
		errs = errs[:0]
		check := func(host, path string) { errs = append(errs, l.Check(host, path, 1, 10)) }
		check("10.0.0.1", "/a") // 0 首次通过
		check("10.0.0.1", "/a") // 1 同 host 同 path 触发分钟限流
		check("10.0.0.2", "/a") // 2 换 host 通过
		check("10.0.0.1", "/b") // 3 换 path 通过
		check("10.0.0.2", "/b") // 4 通过
	})
	if len(errs) != 5 {
		t.Fatalf("期望 5 条结果，实际 %d", len(errs))
	}
	for _, i := range []int{0, 2, 3, 4} {
		if errs[i] != nil {
			t.Fatalf("第 %d 次调用不应被限流，实际 %v", i+1, errs[i])
		}
	}
	requireLimited(t, errs[1], "Too many requests per minute")
}

func TestEmptyHostNormalizesToUnknown(t *testing.T) {
	var errs []error
	withStableMinute(t, func(l *Limiter) {
		errs = errs[:0]
		// 空 host 与显式 "unknown" 归一到同一个桶。
		errs = append(errs, l.Check("", "/x", 1, 10))
		errs = append(errs, l.Check("unknown", "/x", 1, 10))
		errs = append(errs, l.Check("10.1.1.1", "/x", 1, 10))
	})
	if errs[0] != nil {
		t.Fatalf("首次空 host 调用不应被限流：%v", errs[0])
	}
	requireLimited(t, errs[1], "Too many requests per minute")
	if errs[2] != nil {
		t.Fatalf("其它 host 不应受影响：%v", errs[2])
	}
}

func TestDayBucketIsPerHostNotPerPath(t *testing.T) {
	var errs []error
	withStableMinute(t, func(l *Limiter) {
		errs = errs[:0]
		// 日桶键是 host:date（不含 path），因此同一 host 的不同 path 共享日额度。
		errs = append(errs, l.Check("10.2.2.2", "/a", 1000, 2))
		errs = append(errs, l.Check("10.2.2.2", "/b", 1000, 2))
		errs = append(errs, l.Check("10.2.2.2", "/c", 1000, 2))
	})
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("前两次不应被限流：%v %v", errs[0], errs[1])
	}
	requireLimited(t, errs[2], "Too many requests per day from this IP")
}

func TestSweepDropsExpiredEntries(t *testing.T) {
	l := New()
	now := time.Now()
	// 构造两条过期条目：分钟键 TTL 90s，日键 TTL 86400+300s。
	l.entries["9.9.9.9:/old:123456"] = &entry{count: 5, startedAt: now.Add(-2 * time.Minute)}
	l.entries["9.9.9.9:2000-01-01"] = &entry{count: 5, startedAt: now.Add(-49 * time.Hour)}
	l.entries["9.9.9.9:2026-01-01"] = &entry{count: 5, startedAt: now.Add(-time.Minute)} // 未过期的日键
	l.lastSweep = now.Add(-time.Hour)

	if err := l.Check("1.1.1.1", "/x", 10, 10); err != nil {
		t.Fatalf("Check 返回错误：%v", err)
	}
	if _, ok := l.entries["9.9.9.9:/old:123456"]; ok {
		t.Fatal("过期的分钟键应被清理")
	}
	if _, ok := l.entries["9.9.9.9:2000-01-01"]; ok {
		t.Fatal("过期的日键应被清理")
	}
	if _, ok := l.entries["9.9.9.9:2026-01-01"]; !ok {
		t.Fatal("未过期的日键不应被清理")
	}
	if got := len(l.entries); got != 3 { // 1.1.1.1 的分钟键 + 日键 + 保留的日键
		t.Fatalf("清理后条目数 = %d，期望 3", got)
	}
}

func TestIsMinuteKey(t *testing.T) {
	cases := []struct {
		key  string
		want bool
	}{
		{"1.2.3.4:/v1/chat:28812345", true},
		{"1.2.3.4:/v1/chat:0", true},
		{"1.2.3.4:2026-12-04", false},
		{"host:path", false},
		{"", false},
		{":123", true},
	}
	for _, tc := range cases {
		if got := isMinuteKey(tc.key); got != tc.want {
			t.Errorf("isMinuteKey(%q) = %v，期望 %v", tc.key, got, tc.want)
		}
	}
}
