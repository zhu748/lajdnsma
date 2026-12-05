// Package ratelimit 对应 app/utils/rate_limiting.py 的 protect_from_abuse。
package ratelimit

import (
	"sync"
	"time"
)

type entry struct {
	count     int
	period    int64
	startedAt time.Time
}

func (e entry) increment(now time.Time, period int64, duration time.Duration) entry {
	if e.period != period || e.count == 0 || now.Sub(e.startedAt) >= duration {
		return entry{count: 1, period: period, startedAt: now}
	}
	e.count++
	return e
}

type minuteScope struct {
	host, path string
}

type Limiter struct {
	mu        sync.Mutex
	minutes   map[minuteScope]entry
	days      map[string]entry
	lastSweep time.Time
}

func New() *Limiter {
	return &Limiter{
		minutes:   make(map[minuteScope]entry),
		days:      make(map[string]entry),
		lastSweep: time.Now(),
	}
}

// ErrLimited 表示触发限流；Message 对应 Python 的 detail。
type ErrLimited struct {
	Message string
}

func (e *ErrLimited) Error() string { return e.Message }

// Check 返回 nil 或 *ErrLimited；host 为空时使用 "unknown"。
func (l *Limiter) Check(host, path string, maxPerMinute, maxPerDay int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.checkLocked(time.Now(), host, path, maxPerMinute, maxPerDay)
}

func (l *Limiter) checkLocked(now time.Time, host, path string, maxPerMinute, maxPerDay int) error {
	if host == "" {
		host = "unknown"
	}
	if now.Sub(l.lastSweep) > 5*time.Minute {
		l.sweepLocked(now)
	}

	unix := now.Unix()
	scope := minuteScope{host: host, path: path}
	minute := l.minutes[scope].increment(now, unix/60, time.Minute)
	day := l.days[host].increment(now, unix/86400, 24*time.Hour)
	l.minutes[scope] = minute
	l.days[host] = day
	if minute.count > maxPerMinute {
		return &ErrLimited{Message: "Too many requests per minute"}
	}
	if day.count > maxPerDay {
		return &ErrLimited{Message: "Too many requests per day from this IP"}
	}
	return nil
}

func (l *Limiter) sweepLocked(now time.Time) {
	for scope, e := range l.minutes {
		if now.Sub(e.startedAt) > 90*time.Second {
			delete(l.minutes, scope)
		}
	}
	for host, e := range l.days {
		if now.Sub(e.startedAt) > 24*time.Hour+5*time.Minute {
			delete(l.days, host)
		}
	}
	l.lastSweep = now
}
