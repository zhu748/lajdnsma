// Package maintenance 对应 Python app/utils/maintenance.py：后台周期任务。
//
// Python 使用 APScheduler；这里用标准库 time.Ticker + 定时 cron 触发实现同样的节奏：
//   - 每 1 分钟：清理过期响应缓存
//   - 每 30 秒：清理已完成的活动请求
//   - 每 5 分钟：取消长时间运行（620s）的任务；清理统计时间桶
//   - 每天 15:00（Asia/Shanghai）：重置 API 调用统计、清空日志、保存设置
//   - 每 30 分钟：清理过期日志
package maintenance

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/logging"
)

// Jobs 由上层注入的周期任务集合；为 nil 的任务不会注册。
type Jobs struct {
	RecoverModelCatalog  func(ctx context.Context)
	CleanExpiredCache    func(ctx context.Context)
	CleanCompletedActive func(ctx context.Context)
	CleanLongRunning     func(ctx context.Context)
	StatsCleanup         func(ctx context.Context)
	DailyReset           func(ctx context.Context)
	PurgeExpiredLogs     func(ctx context.Context)
}

// Location 返回定时任务使用的时区（环境变量 TZ，默认 Asia/Shanghai）。
func Location() *time.Location {
	name := "Asia/Shanghai"
	if tz := strings.TrimSpace(os.Getenv("TZ")); tz != "" {
		name = tz
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

// Scheduler 运行周期任务，直到 ctx 被取消。
type Scheduler struct {
	jobs Jobs
	loc  *time.Location
	wg   sync.WaitGroup
	once sync.Once
	done chan struct{}
	// 周期（导出仅为测试可改；生产使用 New 的默认值）。
	IntervalModels   time.Duration
	IntervalCache    time.Duration
	IntervalActive   time.Duration
	IntervalLong     time.Duration
	IntervalStats    time.Duration
	IntervalLogPurge time.Duration
}

// New 创建调度器（周期与 Python maintenance.py 一致）。
func New(jobs Jobs) *Scheduler {
	return &Scheduler{jobs: jobs, loc: Location(), done: make(chan struct{}),
		IntervalModels: time.Minute, IntervalCache: time.Minute, IntervalActive: 30 * time.Second, IntervalLong: 5 * time.Minute,
		IntervalStats: 5 * time.Minute, IntervalLogPurge: 30 * time.Minute,
	}
}

// Start 启动全部已配置的任务。
func (s *Scheduler) Start(ctx context.Context) {
	s.once.Do(func() {
		s.every(ctx, s.IntervalModels, "recover_model_catalog", s.jobs.RecoverModelCatalog)
		s.every(ctx, s.IntervalCache, "clean_expired_cache", s.jobs.CleanExpiredCache)
		s.every(ctx, s.IntervalActive, "clean_completed_active", s.jobs.CleanCompletedActive)
		s.every(ctx, s.IntervalLong, "clean_long_running", s.jobs.CleanLongRunning)
		s.every(ctx, s.IntervalStats, "stats_cleanup", s.jobs.StatsCleanup)
		s.every(ctx, s.IntervalLogPurge, "purge_expired_logs", s.jobs.PurgeExpiredLogs)
		s.daily(ctx, 15, 0, s.jobs.DailyReset)
		go func() {
			s.Wait()
			close(s.done)
		}()
	})
}

func (s *Scheduler) every(ctx context.Context, interval time.Duration, name string, fn func(context.Context)) {
	if fn == nil {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.run(ctx, name, fn)
			}
		}
	}()
}

// daily 在 loc 时区每天的 hour:minute 触发。
func (s *Scheduler) daily(ctx context.Context, hour, minute int, fn func(context.Context)) {
	if fn == nil {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			next := nextDaily(time.Now().In(s.loc), hour, minute)
			timer := time.NewTimer(time.Until(next))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				s.run(ctx, "daily_reset", fn)
			}
		}
	}()
}

func nextDaily(now time.Time, hour, minute int) time.Time {
	n := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
	if !n.After(now) {
		n = n.AddDate(0, 0, 1)
	}
	return n
}

func (s *Scheduler) run(ctx context.Context, name string, fn func(context.Context)) {
	if ctx.Err() != nil {
		return
	}
	defer func() {
		if rec := recover(); rec != nil {
			logging.Errorf(ctx, "后台任务执行失败", "task", name, "panic", rec)
		}
	}()
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	fn(runCtx)
}

// Wait 等待全部任务 goroutine 退出。
func (s *Scheduler) Wait() { s.wg.Wait() }

// Done 在启动过的任务全部退出时关闭。
func (s *Scheduler) Done() <-chan struct{} { return s.done }
