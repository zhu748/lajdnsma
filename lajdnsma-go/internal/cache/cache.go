// Package cache 对应 app/utils/cache.py：响应缓存。
package cache

import (
	"container/heap"
	"fmt"
	"sync"
	"time"

	"lajdnsma-go/internal/logging"
)

type item struct {
	response  any
	expiry    time.Time
	createdAt time.Time
	seq       int64
}

type evictionNode struct {
	createdAt time.Time
	seq       int64
	key       string
}

type evictionHeap []evictionNode

func (h evictionHeap) Len() int { return len(h) }
func (h evictionHeap) Less(i, j int) bool {
	if !h[i].createdAt.Equal(h[j].createdAt) {
		return h[i].createdAt.Before(h[j].createdAt)
	}
	return h[i].seq < h[j].seq
}
func (h evictionHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *evictionHeap) Push(x any)   { *h = append(*h, x.(evictionNode)) }
func (h *evictionHeap) Pop() any {
	old := *h
	n := len(old)
	x := old[n-1]
	old[n-1] = evictionNode{}
	*h = old[:n-1]
	return x
}

// Manager 是响应缓存：同一 cache_key 可缓存多个响应（队列）。
type Manager struct {
	mu         sync.Mutex
	expiry     time.Duration
	maxEntries int
	items      map[string][]*item
	cur        int
	h          evictionHeap
	seq        int64
}

func NewManager(expirySeconds, maxEntries int) *Manager {
	if expirySeconds < 0 {
		expirySeconds = 0
	}
	return &Manager{
		expiry:     time.Duration(expirySeconds) * time.Second,
		maxEntries: maxEntries,
		items:      map[string][]*item{},
	}
}

// GetAndRemove 取出并删除最早的未过期响应。
func (m *Manager) GetAndRemove(key string) (any, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer m.compactHeapLocked()
	now := time.Now()
	for {
		q := m.items[key]
		if len(q) == 0 {
			delete(m.items, key)
			return nil, false
		}
		it := q[0]
		q[0] = nil
		if len(q) == 1 {
			delete(m.items, key)
		} else {
			m.items[key] = q[1:]
		}
		m.cur--
		if now.Before(it.expiry) {
			return it.response, true
		}
	}
}

// Store 追加一个响应；超过容量时驱逐最旧条目。
func (m *Manager) Store(key string, response any) {
	if m.maxEntries <= 0 || m.expiry == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	m.seq++
	it := &item{response: response, expiry: now.Add(m.expiry), createdAt: now, seq: m.seq}
	m.items[key] = append(m.items[key], it)
	heap.Push(&m.h, evictionNode{createdAt: now, seq: it.seq, key: key})
	m.cur++
	if m.cur > m.maxEntries {
		m.cleanIfNeeded()
	}
}

func (m *Manager) cleanIfNeeded() {
	target := m.maxEntries - 10
	if target < 10 {
		target = 10
	}
	if target > m.maxEntries {
		target = m.maxEntries
	}
	if target < 0 {
		target = 0
	}
	remove := m.cur - target
	if remove <= 0 {
		return
	}
	removed, skipped := 0, 0
	for removed < remove && m.h.Len() > 0 {
		if m.evictOldest() {
			removed++
		} else {
			skipped++
		}
	}
	logging.Infof(nil, fmt.Sprintf("缓存容量驱逐：移除 %d 个最旧条目（跳过 %d 个失效堆节点），当前 %d/%d", removed, skipped, m.cur, m.maxEntries),
		"event", "cache_eviction", "removed", removed, "skipped", skipped, "current", m.cur, "max", m.maxEntries)
}

func (m *Manager) evictOldest() bool {
	for m.h.Len() > 0 {
		node := heap.Pop(&m.h).(evictionNode)
		q := m.items[node.key]
		for i, it := range q {
			if it.seq == node.seq {
				m.items[node.key] = append(q[:i:i], q[i+1:]...)
				if len(m.items[node.key]) == 0 {
					delete(m.items, node.key)
				}
				m.cur--
				return true
			}
		}
	}
	return false
}

// CompactHeapIfNeeded 在堆远大于实际条目时重建堆。
func (m *Manager) CompactHeapIfNeeded() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.compactHeapLocked()
}

func (m *Manager) compactHeapLocked() {
	if m.cur == 0 {
		clear(m.h)
		m.h = m.h[:0]
		return
	}
	limit := 2 * m.cur
	if limit < 64 {
		limit = 64
	}
	if len(m.h) <= limit {
		return
	}
	clear(m.h)
	m.h = m.h[:0]
	for key, q := range m.items {
		for _, it := range q {
			m.h = append(m.h, evictionNode{createdAt: it.createdAt, seq: it.seq, key: key})
		}
	}
	heap.Init(&m.h)
}

// CleanExpired 清理过期条目，返回清理数量。
func (m *Manager) CleanExpired() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	n := 0
	for key, q := range m.items {
		kept := q[:0]
		for _, it := range q {
			if now.Before(it.expiry) {
				kept = append(kept, it)
			} else {
				n++
				m.cur--
			}
		}
		clear(q[len(kept):])
		if len(kept) == 0 {
			delete(m.items, key)
		} else {
			m.items[key] = kept
		}
	}
	if n > 0 {
		logging.Infof(nil, fmt.Sprintf("清理过期缓存 %d 项。", n), "event", "cache_expired", "removed", n)
	}
	m.compactHeapLocked()
	return n
}

// Len 返回当前条目数。
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cur
}
