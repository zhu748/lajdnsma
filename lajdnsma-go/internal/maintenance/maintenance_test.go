package maintenance

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestNextDaily(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	cases := []struct {
		name string
		now  time.Time
		hour int
		min  int
		want time.Time
	}{
		{"after today's slot", time.Date(2026, 12, 4, 16, 2, 0, 0, loc), 15, 0, time.Date(2026, 12, 5, 15, 0, 0, 0, loc)},
		{"before today's slot", time.Date(2026, 12, 4, 14, 59, 0, 0, loc), 15, 0, time.Date(2026, 12, 4, 15, 0, 0, 0, loc)},
		{"exactly at slot rolls to tomorrow", time.Date(2026, 12, 4, 15, 0, 0, 0, loc), 15, 0, time.Date(2026, 12, 5, 15, 0, 0, 0, loc)},
		{"one second before slot", time.Date(2026, 12, 4, 14, 59, 59, 0, loc), 15, 0, time.Date(2026, 12, 4, 15, 0, 0, 0, loc)},
		{"midnight crossing", time.Date(2026, 12, 4, 23, 30, 0, 0, loc), 0, 0, time.Date(2026, 12, 5, 0, 0, 0, 0, loc)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := nextDaily(tc.now, tc.hour, tc.min); !got.Equal(tc.want) {
				t.Fatalf("nextDaily(%v) = %v，期望 %v", tc.now, got, tc.want)
			}
		})
	}
}

func TestNextDailyAcrossDaylightSavingTransitions(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []time.Time{
		time.Date(2026, time.March, 7, 16, 0, 0, 0, loc),
		time.Date(2026, time.October, 31, 16, 0, 0, 0, loc),
	} {
		tomorrow := day.AddDate(0, 0, 1)
		want := time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), 15, 0, 0, 0, loc)
		if got := nextDaily(day, 15, 0); !got.Equal(want) {
			t.Errorf("next reset after %v = %v, want %v", day, got, want)
		}
	}
}

func TestCanceledSchedulerSkipsReadyJob(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	New(Jobs{}).run(ctx, "ready_job", func(context.Context) {
		t.Error("scheduler started a new job after cancellation")
	})
}

func fire(ch chan struct{}) func(context.Context) {
	return func(context.Context) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func TestSchedulerRunsEachConfiguredJob(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	names := []string{"cache", "active", "long", "stats", "logs"}
	chans := make(map[string]chan struct{}, len(names))
	for _, n := range names {
		chans[n] = make(chan struct{}, 1)
	}
	s := New(Jobs{
		CleanExpiredCache:    fire(chans["cache"]),
		CleanCompletedActive: fire(chans["active"]),
		CleanLongRunning:     fire(chans["long"]),
		StatsCleanup:         fire(chans["stats"]),
		PurgeExpiredLogs:     fire(chans["logs"]),
	})
	s.IntervalCache = 5 * time.Millisecond
	s.IntervalActive = 5 * time.Millisecond
	s.IntervalLong = 5 * time.Millisecond
	s.IntervalStats = 5 * time.Millisecond
	s.IntervalLogPurge = 5 * time.Millisecond
	s.Start(ctx)

	for _, n := range names {
		select {
		case <-chans[n]:
		case <-time.After(2 * time.Second):
			t.Fatalf("任务 %s 未在 2s 内触发", n)
		}
	}

	cancel()
	s.Wait()
}

func TestSchedulerFiresOnlyOnTicker(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ch := make(chan struct{}, 1)
	s := New(Jobs{CleanExpiredCache: fire(ch)})
	s.IntervalCache = time.Second // 远大于观察窗口：不应立即执行
	s.Start(ctx)

	select {
	case <-ch:
		t.Fatal("任务不应在启动时立即执行（Python 版同样等到首个 tick）")
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	s.Wait()
}

func TestSchedulerSkipsNilJobs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	s := New(Jobs{}) // 全部为 nil
	s.every(ctx, time.Millisecond, "nil_job", nil)
	s.daily(ctx, 15, 0, nil)

	done := make(chan struct{})
	go func() {
		s.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("nil 任务不应注册 goroutine")
	}
}

func TestSchedulerStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var runs int32
	s := New(Jobs{StatsCleanup: func(context.Context) { atomic.AddInt32(&runs, 1) }})
	s.IntervalStats = 5 * time.Millisecond
	s.Start(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&runs) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if atomic.LoadInt32(&runs) == 0 {
		t.Fatal("任务未运行")
	}
	cancel()
	done := make(chan struct{})
	go func() {
		s.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("取消后调度器未退出")
	}

	stopped := atomic.LoadInt32(&runs)
	time.Sleep(20 * time.Millisecond)
	if got := atomic.LoadInt32(&runs); got != stopped {
		t.Fatalf("取消后仍在运行：%d -> %d", stopped, got)
	}
}

func TestEveryDoesNotOverlap(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var running, maxRunning int32
	s := New(Jobs{CleanExpiredCache: func(context.Context) {
		cur := atomic.AddInt32(&running, 1)
		for {
			prev := atomic.LoadInt32(&maxRunning)
			if cur <= prev || atomic.CompareAndSwapInt32(&maxRunning, prev, cur) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		atomic.AddInt32(&running, -1)
	}})
	s.IntervalCache = 2 * time.Millisecond
	s.Start(ctx)
	time.Sleep(60 * time.Millisecond)
	cancel()
	s.Wait()

	if got := atomic.LoadInt32(&maxRunning); got > 1 {
		t.Fatalf("同一任务不应并发执行，最大并发 = %d", got)
	}
}

func TestRunProvidesDeadlineAndRecoversPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := New(Jobs{})

	s.run(ctx, "check_deadline", func(jobCtx context.Context) {
		deadline, ok := jobCtx.Deadline()
		if !ok {
			t.Error("任务 context 应带超时")
			return
		}
		if left := time.Until(deadline); left <= time.Minute || left > 2*time.Minute {
			t.Errorf("任务超时窗口 = %v，期望约 2 分钟", left)
		}
	})

	// panic 不应外泄。
	s.run(ctx, "panic_job", func(context.Context) { panic("boom") })
}

func TestRunPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := New(Jobs{})

	started := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		s.run(ctx, "wait_cancel", func(jobCtx context.Context) {
			close(started)
			<-jobCtx.Done()
			close(stopped)
		})
	}()
	<-started
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("父 context 取消后任务应收到 Done")
	}
}

func TestStartIsIdempotent(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var runs int32
	s := New(Jobs{CleanExpiredCache: func(context.Context) { atomic.AddInt32(&runs, 1) }})
	s.IntervalCache = 5 * time.Millisecond
	s.Start(ctx)
	s.Start(ctx) // 第二次调用应被 once 忽略

	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&runs) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if atomic.LoadInt32(&runs) == 0 {
		t.Fatal("任务未运行")
	}
	cancel()
	s.Wait()
}

func TestLocationDefaultsToAsiaShanghai(t *testing.T) {
	t.Setenv("TZ", "")
	loc := Location()
	if loc == nil {
		t.Fatal("Location 不应为 nil")
	}
	// 默认时区偏移应为 +8 小时（Asia/Shanghai 或 FixedZone 回退）。
	_, offset := time.Now().In(loc).Zone()
	if offset != 8*3600 {
		t.Fatalf("默认时区偏移 = %d，期望 28800", offset)
	}

	t.Setenv("TZ", "Not/AZone")
	_, offset = time.Now().In(Location()).Zone()
	if offset != 8*3600 {
		t.Fatalf("非法 TZ 应回退 +8，实际偏移 %d", offset)
	}

	t.Setenv("TZ", "UTC")
	if _, offset := time.Now().In(Location()).Zone(); offset != 0 {
		t.Fatalf("TZ=UTC 时偏移 = %d，期望 0", offset)
	}
}
