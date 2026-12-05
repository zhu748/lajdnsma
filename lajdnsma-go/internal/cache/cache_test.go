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
