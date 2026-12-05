// Package ratelimit 对应 app/utils/rate_limiting.py 的 protect_from_abuse。
package ratelimit

import (
	"fmt"
	"sync"
	"time"
)

type entry struct {
	count     int
	startedAt time.Time
}

type Limiter struct {
	mu        sync.Mutex
	entries   map[string]*entry
	lastSweep time.Time
}

func New() *Limiter {
	return &Limiter{entries: map[string]*entry{}, lastSweep: time.Now()}
}

// ErrLimited 表示触发限流；Message 对应 Python 的 detail。
type ErrLimited struct {
	Message string
}

func (e *ErrLimited) Error() string { return e.Message }

// Check 返回 nil 或 *ErrLimited；host 为空时使用 "unknown"。
func (l *Limiter) Check(host, path string, maxPerMinute, maxPerDay int) error {
	if host == "" {
		host = "unknown"
	}
	now := time.Now()
	minuteKey := fmt.Sprintf("%s:%s:%d", host, path, now.Unix()/60)
	dayKey := fmt.Sprintf("%s:%s", host, now.UTC().Format("2006-01-02"))

	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) > 300*time.Second {
		l.sweepLocked(now)
	}
	if e := l.entries[minuteKey]; e != nil {
		if now.Sub(e.startedAt) >= 60*time.Second {
			e.count, e.startedAt = 0, now
		}
	} else {
		l.entries[minuteKey] = &entry{startedAt: now}
	}
	if e := l.entries[dayKey]; e != nil {
		if now.Sub(e.startedAt) >= 86400*time.Second {
			e.count, e.startedAt = 0, now
		}
	} else {
		l.entries[dayKey] = &entry{startedAt: now}
	}
	l.entries[minuteKey].count++
	l.entries[dayKey].count++
	if l.entries[minuteKey].count > maxPerMinute {
		return &ErrLimited{Message: "Too many requests per minute"}
	}
	if l.entries[dayKey].count > maxPerDay {
		return &ErrLimited{Message: "Too many requests per day from this IP"}
	}
	return nil
}

func (l *Limiter) sweepLocked(now time.Time) {
	for k, e := range l.entries {
		ttl := 90 * time.Second
		if len(k) > 0 && !isMinuteKey(k) {
			ttl = 86400*time.Second + 300*time.Second
		}
		if now.Sub(e.startedAt) > ttl {
			delete(l.entries, k)
		}
	}
	l.lastSweep = now
}

// isMinuteKey：分钟键形如 host:path:epoch，最后一段为纯数字。
func isMinuteKey(k string) bool {
	i := len(k)
	for i > 0 && k[i-1] >= '0' && k[i-1] <= '9' {
		i--
	}
	return i < len(k) && i > 0 && k[i-1] == ':'
}
