package cache

import (
	"testing"
	"time"
)

func TestStoreGetAndExpire(t *testing.T) {
	m := NewManager(1, 10)
	if _, ok := m.GetAndRemove("k"); ok {
		t.Fatal("empty cache should miss")
	}
	m.Store("k", "a")
	m.Store("k", "b")
	if v, _ := m.GetAndRemove("k"); v != "a" {
		t.Errorf("first = %v, want a", v)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, ok := m.GetAndRemove("k"); ok {
		t.Errorf("expired entry should not be returned")
	}
	if m.Len() != 0 {
		t.Errorf("len = %d", m.Len())
	}
}

func TestEviction(t *testing.T) {
	m := NewManager(3600, 15)
	for i := 0; i < 16; i++ {
		m.Store("k", i)
	}
	if m.Len() != 10 {
		t.Errorf("len after eviction = %d, want 10", m.Len())
	}
	if v, _ := m.GetAndRemove("k"); v != 6 {
		t.Errorf("oldest surviving = %v, want 6", v)
	}
}

func TestEvictionAfterRemovingInterleavedKey(t *testing.T) {
	m := NewManager(60, 3)
	m.Store("a", "a1")
	m.Store("b", "b1")
	m.Store("a", "a2")
	if got, ok := m.GetAndRemove("b"); !ok || got != "b1" {
		t.Fatalf("b = %v, %v", got, ok)
	}
	m.Store("c", "c1")
	m.Store("b", nil)
	if m.Len() != 3 {
		t.Fatalf("len = %d, want 3", m.Len())
	}
	if got, ok := m.GetAndRemove("a"); !ok || got != "a2" {
		t.Fatalf("remaining a = %v, %v", got, ok)
	}
	if got, ok := m.GetAndRemove("b"); !ok || got != nil {
		t.Fatalf("nil response = %v, %v", got, ok)
	}
	if got, ok := m.GetAndRemove("c"); !ok || got != "c1" {
		t.Fatalf("c = %v, %v", got, ok)
	}
}

type sizedPayload int64

func (s sizedPayload) CacheSizeBytes() int64 { return int64(s) }

func TestPayloadBudgetEvictsOldest(t *testing.T) {
	m := NewManager(60, 20)
	m.maxBytes = 12
	m.Store("a", sizedPayload(5))
	m.Store("b", sizedPayload(5))
	m.Store("a", sizedPayload(7))
	m.Store("oversize", sizedPayload(13))
	if m.Len() != 2 || m.bytes != 12 {
		t.Fatalf("retained %d entries weighing %d bytes", m.Len(), m.bytes)
	}
	if got, ok := m.GetAndRemove("a"); !ok || got != sizedPayload(7) {
		t.Fatalf("remaining a = %v, %v", got, ok)
	}
	if _, ok := m.GetAndRemove("oversize"); ok {
		t.Fatal("oversize entry was cached")
	}
	if m.bytes != 5 {
		t.Fatalf("retained bytes after consuming a = %d, want 5", m.bytes)
	}
}
