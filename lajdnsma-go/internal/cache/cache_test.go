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

func TestHashFieldStable(t *testing.T) {
	h := NewHasher()
	h.HashField("model", "gemini-2.5-flash")
	h.HashField("opts", map[string]any{"temperature": 0.7, "top_p": 1.0})
	sum := h.SumHex()
	if len(sum) != 16 {
		t.Fatalf("sum len = %d", len(sum))
	}
	h2 := NewHasher()
	h2.HashField("model", "gemini-2.5-flash")
	h2.HashField("opts", map[string]any{"top_p": 1.0, "temperature": 0.7})
	if h2.SumHex() != sum {
		t.Errorf("map key order must not affect hash")
	}
	if string(CanonicalJSON(map[string]any{"b": 1, "a": "<x>"})) != `{"a":"<x>","b":1}` {
		t.Errorf("canonical json = %s", CanonicalJSON(map[string]any{"b": 1, "a": "<x>"}))
	}
}
