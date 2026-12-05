package active

import (
	"context"
	"testing"
	"time"
)

// newTestTask 构造一个可取消的任务：ctx 取消后关闭 done，模拟任务协程退出。
func newTestTask(t *testing.T) *Task {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	task := NewTask(cancel, done)
	go func() {
		<-ctx.Done()
		close(done)
	}()
	t.Cleanup(cancel)
	return task
}

func waitDone(t *testing.T, task *Task) {
	t.Helper()
	select {
	case <-task.Done:
	case <-time.After(2 * time.Second):
		t.Fatal("任务在 2s 内没有结束")
	}
}

func TestTaskLifecycle(t *testing.T) {
	task := newTestTask(t)
	if task.IsDone() {
		t.Fatal("新任务不应已完成")
	}
	if task.CreatedAt.IsZero() {
		t.Fatal("NewTask 应设置 CreatedAt")
	}
	task.CancelTask()
	waitDone(t, task)
	if !task.IsDone() {
		t.Fatal("取消后 IsDone 应为 true")
	}
	// 幂等：已完成后再取消不应 panic。
	task.CancelTask()
}

func TestNilTaskIsSafe(t *testing.T) {
	var task *Task
	if !task.IsDone() {
		t.Fatal("nil 任务应视为已完成")
	}
	task.CancelTask() // 不应 panic
}

func TestManagerAddGetRemove(t *testing.T) {
	m := NewManager()
	if m.Len() != 0 || len(m.Keys()) != 0 {
		t.Fatal("新管理器应为空")
	}
	t1, t2 := newTestTask(t), newTestTask(t)
	m.Add("a", t1)
	m.Add("b", t2)

	if got := m.Get("a"); got != t1 {
		t.Fatal("Get(a) 应返回登记的任务")
	}
	if got := m.Get("missing"); got != nil {
		t.Fatalf("Get(missing) = %v，期望 nil", got)
	}
	if m.Len() != 2 {
		t.Fatalf("Len = %d，期望 2", m.Len())
	}
	keys := m.Keys()
	if len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Fatalf("Keys = %v，期望 [a b]", keys)
	}

	// expected 不匹配时拒绝删除，避免旧请求删掉同键新任务。
	if m.Remove("a", t2) {
		t.Fatal("expected 不匹配时 Remove 应返回 false")
	}
	if m.Len() != 2 {
		t.Fatalf("删除失败后 Len = %d", m.Len())
	}
	if !m.Remove("a", t1) {
		t.Fatal("expected 匹配时 Remove 应返回 true")
	}
	if !m.Remove("b", nil) {
		t.Fatal("expected 为 nil 时应按 key 删除")
	}
	if m.Remove("b", nil) {
		t.Fatal("重复删除应返回 false")
	}
	if m.Len() != 0 {
		t.Fatalf("全部删除后 Len = %d", m.Len())
	}
}

func TestManagerAddSameKeyReplaces(t *testing.T) {
	m := NewManager()
	first, second := newTestTask(t), newTestTask(t)
	m.Add("k", first)
	m.Add("k", second)

	if m.Len() != 1 {
		t.Fatalf("Len = %d，期望 1", m.Len())
	}
	if got := m.Get("k"); got != second {
		t.Fatal("同键重复 Add 应替换为新任务")
	}
	if keys := m.Keys(); len(keys) != 1 {
		t.Fatalf("Keys = %v，期望只有 1 个键", keys)
	}
}

func TestCleanCompleted(t *testing.T) {
	m := NewManager()
	finished := newTestTask(t)
	running := newTestTask(t)
	m.Add("finished", finished)
	m.Add("running", running)

	finished.CancelTask()
	waitDone(t, finished)

	m.CleanCompleted()
	if m.Len() != 1 {
		t.Fatalf("清理后 Len = %d，期望 1", m.Len())
	}
	if got := m.Get("finished"); got != nil {
		t.Fatal("已完成任务应被清理")
	}
	if got := m.Get("running"); got != running {
		t.Fatal("未完成任务不应被清理")
	}
	if keys := m.Keys(); len(keys) != 1 || keys[0] != "running" {
		t.Fatalf("清理后 Keys = %v，期望 [running]", keys)
	}
}

func TestCleanLongRunning(t *testing.T) {
	m := NewManager()
	stale := newTestTask(t)
	stale.CreatedAt = time.Now().Add(-2 * time.Hour)
	fresh := newTestTask(t)
	m.Add("stale", stale)
	m.Add("fresh", fresh)

	if n := m.CleanLongRunning(context.Background(), time.Minute); n != 1 {
		t.Fatalf("取消数量 = %d，期望 1", n)
	}
	if !stale.Cancelled {
		t.Fatal("超时任务应标记 Cancelled")
	}
	waitDone(t, stale)
	if !stale.IsDone() {
		t.Fatal("超时任务应已结束")
	}
	if fresh.Cancelled || fresh.IsDone() {
		t.Fatal("新任务不应被取消")
	}
	if n := m.CleanLongRunning(context.Background(), time.Minute); n != 0 {
		t.Fatalf("第二次取消数量 = %d，期望 0", n)
	}
	if m.Len() != 2 {
		t.Fatalf("CleanLongRunning 不应移除条目，Len = %d", m.Len())
	}
}

func TestCleanLongRunningSkipsFinished(t *testing.T) {
	m := NewManager()
	done := newTestTask(t)
	done.CreatedAt = time.Now().Add(-3 * time.Hour)
	done.CancelTask()
	waitDone(t, done)
	m.Add("done", done)

	if n := m.CleanLongRunning(context.Background(), time.Minute); n != 0 {
		t.Fatalf("已完成任务不应被重复取消，实际 %d", n)
	}
}

func TestKeysKeepsRegistrationOrder(t *testing.T) {
	m := NewManager()
	m.Add("a", newTestTask(t))
	m.Add("b", newTestTask(t))
	m.Add("c", newTestTask(t))
	m.Remove("b", nil)
	m.Add("b", newTestTask(t))

	keys := m.Keys()
	want := []string{"a", "c", "b"}
	if len(keys) != len(want) {
		t.Fatalf("Keys = %v，期望 %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("Keys = %v，期望 %v", keys, want)
		}
	}
}
