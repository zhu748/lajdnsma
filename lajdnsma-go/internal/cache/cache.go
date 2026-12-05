// Package cache 对应 app/utils/cache.py：响应缓存。
package cache

import (
	"fmt"
	"sync"
	"time"

	"lajdnsma-go/internal/logging"
)

type entry struct {
	key        string
	response   any
	expiry     time.Time
	prev, next *entry
	nextForKey *entry
}

type queue struct {
	head, tail *entry
}

// Manager 是响应缓存：同一 cache_key 可缓存多个响应（队列）。
type Manager struct {
	mu         sync.Mutex
	expiry     time.Duration
	maxEntries int
	items      map[string]queue
	oldest     *entry
	newest     *entry
	count      int
}

func NewManager(expirySeconds, maxEntries int) *Manager {
	return &Manager{
		expiry:     time.Duration(max(0, expirySeconds)) * time.Second,
		maxEntries: maxEntries,
		items:      make(map[string]queue),
	}
}

// GetAndRemove 取出并删除最早的未过期响应。
func (m *Manager) GetAndRemove(key string) (any, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for it := m.items[key].head; it != nil; it = it.nextForKey {
		m.remove(it)
		if now.Before(it.expiry) {
			return it.response, true
		}
	}
	return nil, false
}

// Store 追加一个响应；超过容量时驱逐最旧条目。
func (m *Manager) Store(key string, response any) {
	if m.maxEntries <= 0 || m.expiry == 0 {
		return
	}
	m.mu.Lock()
	it := &entry{key: key, response: response, expiry: time.Now().Add(m.expiry), prev: m.newest}
	if m.newest == nil {
		m.oldest = it
	} else {
		m.newest.next = it
	}
	m.newest = it
	q := m.items[key]
	if q.tail == nil {
		q.head = it
	} else {
		q.tail.nextForKey = it
	}
	q.tail = it
	m.items[key] = q
	m.count++
	removed := 0
	if m.count > m.maxEntries {
		target := min(m.maxEntries, max(10, m.maxEntries-10))
		removed = m.count - target
		for m.count > target {
			m.remove(m.oldest)
		}
	}
	count := m.count
	m.mu.Unlock()
	if removed > 0 {
		logging.Infof(nil, fmt.Sprintf("缓存容量驱逐：移除 %d 个最旧条目，当前 %d/%d", removed, count, m.maxEntries),
			"event", "cache_eviction", "removed", removed, "current", count, "max", m.maxEntries)
	}
}

// remove unlinks a key's head. The globally oldest entry is always such a head.
func (m *Manager) remove(it *entry) {
	q := m.items[it.key]
	if it.nextForKey == nil {
		delete(m.items, it.key)
	} else {
		q.head = it.nextForKey
		m.items[it.key] = q
	}
	if it.prev == nil {
		m.oldest = it.next
	} else {
		it.prev.next = it.next
	}
	if it.next == nil {
		m.newest = it.prev
	} else {
		it.next.prev = it.prev
	}
	m.count--
}

// CleanExpired 清理过期条目，返回清理数量。
func (m *Manager) CleanExpired() int {
	m.mu.Lock()
	now := time.Now()
	n := 0
	for m.oldest != nil && !now.Before(m.oldest.expiry) {
		m.remove(m.oldest)
		n++
	}
	m.mu.Unlock()
	if n > 0 {
		logging.Infof(nil, fmt.Sprintf("清理过期缓存 %d 项。", n), "event", "cache_expired", "removed", n)
	}
	return n
}

// Len 返回当前条目数。
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.count
}
