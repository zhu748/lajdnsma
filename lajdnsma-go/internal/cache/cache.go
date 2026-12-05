// Package cache 对应 app/utils/cache.py：响应缓存。
package cache

import (
	"fmt"
	"sync"
	"time"

	"lajdnsma-go/internal/logging"
)

// Bound the sum of upstream payload sizes, independently of the entry limit.
const maxCachePayloadBytes int64 = 64 << 20

type entry struct {
	key        string
	response   any
	size       int64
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
	maxBytes   int64
	items      map[string]queue
	oldest     *entry
	newest     *entry
	count      int
	bytes      int64
}

func NewManager(expirySeconds, maxEntries int) *Manager {
	return &Manager{
		expiry:     time.Duration(max(0, expirySeconds)) * time.Second,
		maxEntries: maxEntries,
		maxBytes:   maxCachePayloadBytes,
		items:      make(map[string]queue),
	}
}

// Enabled reports whether the cache can retain a response.
func (m *Manager) Enabled() bool { return m.maxEntries > 0 && m.expiry > 0 }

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

// Store 追加一个响应；超过条数或上游响应字节数时驱逐最旧条目。
func (m *Manager) Store(key string, response any) {
	if !m.Enabled() {
		return
	}
	var size int64
	if sized, ok := response.(interface{ CacheSizeBytes() int64 }); ok {
		size = max(0, sized.CacheSizeBytes())
	}
	if size > m.maxBytes {
		return
	}
	m.mu.Lock()
	it := &entry{key: key, response: response, size: size, expiry: time.Now().Add(m.expiry), prev: m.newest}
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
	m.bytes += size
	target := m.maxEntries
	if m.count > target {
		target = min(target, max(10, target-10))
	}
	removed := 0
	for m.count > target || m.bytes > m.maxBytes {
		m.remove(m.oldest)
		removed++
	}
	count, retainedBytes := m.count, m.bytes
	m.mu.Unlock()
	if removed > 0 {
		logging.Infof(nil, fmt.Sprintf("缓存容量驱逐：移除 %d 个最旧条目，当前 %d/%d", removed, count, m.maxEntries),
			"event", "cache_eviction", "removed", removed, "current", count, "max", m.maxEntries,
			"retained_bytes", retainedBytes, "max_bytes", m.maxBytes)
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
	m.bytes -= it.size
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
