// Package active 对应 Python app/utils/request.py 的 ActiveRequestsManager：在途请求池（请求合并的底层存储）。
package active

import (
	"context"
	"strconv"
	"sync"
	"time"

	"lajdnsma-go/internal/logging"
)

// Task 表示一个在途处理任务；由编排层创建并通过 Add 登记。
type Task struct {
	Cancel    context.CancelFunc
	Done      <-chan struct{} // 任务结束时被关闭
	CreatedAt time.Time
	Finished  bool // Done 已关闭后置为 true（仅供快照展示）
	Cancelled bool
}

// NewTask 创建任务句柄；cancel 来自 context.WithCancel，done 在任务协程退出时 close。
func NewTask(cancel context.CancelFunc, done <-chan struct{}) *Task {
	return &Task{Cancel: cancel, Done: done, CreatedAt: time.Now()}
}

// IsDone 对应 task.done()。
func (t *Task) IsDone() bool {
	if t == nil {
		return true
	}
	select {
	case <-t.Done:
		return true
	default:
		return false
	}
}

// CancelTask 取消任务（幂等）。
func (t *Task) CancelTask() {
	if t != nil && t.Cancel != nil && !t.IsDone() {
		t.Cancel()
	}
}

// Manager 对应 ActiveRequestsManager。
type Manager struct {
	mu      sync.Mutex
	active  map[string]*Task
	order   []string
	maxSize int
}

// NewManager 创建管理器。
func NewManager() *Manager { return &Manager{active: map[string]*Task{}} }

// Add 对应 add：登记任务并记录创建时间。
func (m *Manager) Add(key string, t *Task) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = time.Now()
	}
	if _, exists := m.active[key]; !exists {
		m.order = append(m.order, key)
	}
	m.active[key] = t
}

// Get 对应 get。
func (m *Manager) Get(key string) *Task {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[key]
}

// Len 返回在途数量。
func (m *Manager) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.active)
}

// Keys 返回全部在途键（登记顺序）。
func (m *Manager) Keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.order))
	for _, k := range m.order {
		if _, ok := m.active[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// Remove 对应 remove：只清理当前任务，避免旧请求的收尾删除同键的新任务。
func (m *Manager) Remove(key string, expected *Task) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.active[key]
	if !ok || (expected != nil && cur != expected) {
		return false
	}
	delete(m.active, key)
	for i, k := range m.order {
		if k == key {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	return true
}

// CleanCompleted 对应 clean_completed：清理所有已完成或已取消的任务。
func (m *Manager) CleanCompleted() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for key, t := range m.active {
		if t.IsDone() {
			delete(m.active, key)
		}
	}
	m.compactOrderLocked()
}

// CleanLongRunning 对应 clean_long_running：取消运行超过 maxAge 的任务，返回取消数量。
func (m *Manager) CleanLongRunning(ctx context.Context, maxAge time.Duration) int {
	now := time.Now()
	m.mu.Lock()
	var cancelled int
	for _, t := range m.active {
		if !t.CreatedAt.IsZero() && t.CreatedAt.Before(now.Add(-maxAge)) && !t.IsDone() {
			t.Cancel()
			t.Cancelled = true
			cancelled++
		}
	}
	m.mu.Unlock()
	if cancelled > 0 {
		logging.Warnf(ctx, "取消长时间运行的任务: "+strconv.Itoa(cancelled)+"个", "cleanup", "long_running_tasks")
	}
	return cancelled
}

func (m *Manager) compactOrderLocked() {
	kept := m.order[:0]
	for _, k := range m.order {
		if _, ok := m.active[k]; ok {
			kept = append(kept, k)
		}
	}
	m.order = kept
}
