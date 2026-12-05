// Package app 是进程的装配层：把各包实例化、串联启动流程与后台任务，
// 对应 Python 侧 app/main.py 的 lifespan、模块级单例与 app/utils/maintenance.py 的调度。
package app

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strings"
	"time"

	"lajdnsma-go/internal/active"
	"lajdnsma-go/internal/cache"
	"lajdnsma-go/internal/config"
	"lajdnsma-go/internal/gemini"
	"lajdnsma-go/internal/keypool"
	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/maintenance"
	"lajdnsma-go/internal/observability"
	"lajdnsma-go/internal/redact"
	"lajdnsma-go/internal/stats"
)

// App 持有进程级单例，供 HTTP 处理器与后台任务共享。
type App struct {
	Keys   *keypool.Pool
	Cache  *cache.Manager
	Active *active.Manager
	Sched  *maintenance.Scheduler

	// SkipKeyCheck 对应 SKIP_CHECK_API_KEY。
	SkipKeyCheck bool

	// probeInterval 是探测密钥之间的随机间隔上下界（测试可覆盖）。
	probeMin  time.Duration
	probeMax  time.Duration
	probeDone <-chan struct{}

	modelCatalogTTL time.Duration
}

// New 按 Python main.py 的模块级初始化顺序构造单例：
// load_settings → APIKeyManager → ResponseCacheManager → ActiveRequestsManager。
func New() *App {
	settings := loadSettings()
	a := &App{
		Keys:            keypool.New(),
		Cache:           cache.NewManager(settings.CacheExpiryTime, settings.MaxCacheEntries),
		Active:          active.NewManager(),
		SkipKeyCheck:    strings.EqualFold(strings.TrimSpace(os.Getenv("SKIP_CHECK_API_KEY")), "true"),
		probeMin:        300 * time.Millisecond,
		probeMax:        800 * time.Millisecond,
		modelCatalogTTL: 30 * time.Minute,
	}
	a.Keys.SetPersister(func() {
		if err := config.Save(); err != nil {
			logging.Warnf(context.Background(), fmt.Sprintf("保存密钥禁用登记失败: %v", err))
		}
	})
	return a
}

func loadSettings() *config.Settings {
	settings, _, err := config.LoadAll()
	if err != nil {
		config.Set(settings)
		logging.Warnf(context.Background(), fmt.Sprintf("加载持久化设置失败: %v", err))
	}
	return settings
}

// StartBackground 启动周期任务（对应 schedule_cache_cleanup + maintenance 的定时作业）。
func (a *App) StartBackground(ctx context.Context) {
	a.Sched = maintenance.New(maintenance.Jobs{
		RecoverModelCatalog: a.recoverModelCatalog,
		CleanExpiredCache: func(context.Context) {
			a.Cache.CleanExpired()
		},
		CleanCompletedActive: func(context.Context) {
			a.Active.CleanCompleted()
		},
		CleanLongRunning: func(ctx context.Context) {
			a.Active.CleanLongRunning(ctx, 620*time.Second)
		},
		StatsCleanup: func(context.Context) {
			stats.Default.MaybeCleanup(false)
		},
		DailyReset: func(context.Context) {
			DailyReset()
		},
		PurgeExpiredLogs: func(context.Context) {
			removed := logging.Default.PurgeExpired(config.Get().LogRetentionHours)
			if removed > 0 {
				logging.Infof(context.Background(), fmt.Sprintf("清理过期日志 %d 条", removed))
			}
		},
	})
	a.Sched.Start(ctx)
}

// StartDeferredKeyCheck starts the remaining startup probes.
func (a *App) StartDeferredKeyCheck(ctx context.Context, pending []string) {
	if len(pending) == 0 {
		return
	}
	done := make(chan struct{})
	a.probeDone = done
	go func() {
		defer close(done)
		a.CheckRemainingKeys(ctx, pending)
	}()
}

// WaitBackground waits for the scheduler and startup probes within the shutdown deadline.
func (a *App) WaitBackground(ctx context.Context) error {
	var schedulerDone <-chan struct{}
	if a.Sched != nil {
		schedulerDone = a.Sched.Done()
	}
	for _, done := range []<-chan struct{}{schedulerDone, a.probeDone} {
		if done == nil {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// DailyReset 对应 maintenance.py 的每日 15:00 清理：重置统计、清空请求
// 记录与历史、清空运行日志并持久化设置。
func DailyReset() {
	logging.Infof(context.Background(), "开始重置API调用统计数据")
	stats.Default.Reset()
	observability.Default.Reset()
	observability.Default.ClearHistory()
	logging.Default.ClearAll("每日定时清理：运行日志已清空")
	logging.Infof(context.Background(), "API调用统计数据已成功重置")
	if err := config.Save(); err != nil {
		logging.Warnf(context.Background(), fmt.Sprintf("保存设置失败: %v", err))
	}
}

// recoverModelCatalog recovers failed discovery and refreshes stale snapshots.
func (a *App) recoverModelCatalog(ctx context.Context) {
	if gemini.ModelCatalogNeedsRefresh(a.modelCatalogTTL) {
		a.loadModelsFor(ctx, a.Keys.Keys()...)
	}
}

func (a *App) loadModelsFor(ctx context.Context, keys ...string) string {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	for _, key := range keys {
		if ctx.Err() != nil {
			break
		}
		if a.Keys.IsBlocked(key) {
			continue
		}
		if err := a.LoadModels(ctx, key); err != nil {
			logging.Warnf(ctx, fmt.Sprintf("使用密钥 %s 加载可用模型失败｜错误详情：%v", redact.KeyHexID(key), err))
			continue
		}
		return key
	}
	return ""
}

// ProbeKeys 返回首个可用密钥，以及等待后台探测的密钥列表。
func (a *App) ProbeKeys(ctx context.Context) (string, []string) {
	initialKeys := a.Keys.Keys()
	if len(initialKeys) == 0 {
		logging.Errorf(ctx, "启动时未能找到任何有效 API 密钥！")
		return "", nil
	}

	// Bound startup as a whole, including catalog pagination and probe spacing.
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if a.SkipKeyCheck {
		logging.Infof(ctx, "跳过 API 密钥启动检查")
		a.Keys.ResetStack()
		if key := a.loadModelsFor(probeCtx, initialKeys...); key != "" {
			return key, nil
		}
		return initialKeys[0], initialKeys
	}

	var firstValid string
	var invalid, unverified, pending []string
	for index, key := range initialKeys {
		if index > 0 {
			sleepRandom(probeCtx, a.probeMin, a.probeMax)
		}
		if probeCtx.Err() != nil {
			pending = initialKeys[index:]
			break
		}
		switch keypool.ProbeAPIKey(probeCtx, key) {
		case keypool.ProbeValid:
			logging.Infof(ctx, fmt.Sprintf("找到第一个有效密钥: %s", redact.KeyHexID(key)))
			firstValid = key
			pending = initialKeys[index+1:]
		case keypool.ProbeRejected:
			invalid = append(invalid, key)
		case keypool.ProbeUnverified:
			unverified = append(unverified, key)
		}
		if firstValid != "" {
			break
		}
	}
	a.mergeInvalidKeys(invalid)

	remaining := append(unverified, pending...)
	if firstValid != "" {
		a.Keys.SetKeys(append([]string{firstValid}, unverified...))
		if a.loadModelsFor(probeCtx, firstValid) == "" && !a.Keys.IsBlocked(firstValid) {
			remaining = append([]string{firstValid}, remaining...)
		}
		return firstValid, remaining
	}
	a.Keys.SetKeys(remaining)
	if len(remaining) > 0 {
		logging.Warnf(ctx, "启动时暂未确认可用密钥，将保留候选密钥并在后台复查")
	} else {
		logging.Errorf(ctx, "启动时未能找到任何有效 API 密钥！")
	}
	return "", remaining
}

// LoadModels 用给定密钥拉取可用模型列表并写入 gemini.AvailableModels（去掉 "models/" 前缀）。
func (a *App) LoadModels(ctx context.Context, key string) error {
	if err := gemini.NewClientForKey(key).RefreshModels(ctx, key); err != nil {
		return err
	}
	logging.Infof(ctx, fmt.Sprintf("使用密钥 %s 加载可用模型成功", redact.KeyHexID(key)))
	return nil
}

// CheckRemainingKeys checks deferred keys with spacing between probes.
func (a *App) CheckRemainingKeys(ctx context.Context, keys []string) {
	if len(keys) == 0 {
		return
	}
	if a.SkipKeyCheck {
		a.loadModelsFor(ctx, keys...)
		return
	}
	logging.Infof(ctx, "开始在后台检查剩余 API Key 是否有效")
	for idx, key := range keys {
		if idx > 0 {
			sleepRandom(ctx, 2*time.Second, 5*time.Second)
		}
		if ctx.Err() != nil {
			return
		}
		result := keypool.ProbeAPIKey(ctx, key)
		if ctx.Err() != nil {
			return
		}
		switch result {
		case keypool.ProbeValid:
			a.Keys.AddKeys(key)
			if len(gemini.GetAvailableModels()) == 0 {
				a.loadModelsFor(ctx, key)
			}
		case keypool.ProbeRejected:
			a.Keys.ApplyProbeResults(nil, []string{key})
			a.mergeInvalidKeys([]string{key})
		case keypool.ProbeUnverified:
			// A temporary upstream error leaves the key eligible for later requests.
			a.Keys.AddKeys(key)
		}
	}
	logging.Infof(ctx, fmt.Sprintf("密钥检查任务完成。当前密钥池数量: %d", a.Keys.Len()))
}

// mergeInvalidKeys 把新发现的无效密钥合并进 settings.INVALID_API_KEYS（只留在内存，不落盘明文）。
func (a *App) mergeInvalidKeys(keys []string) {
	if len(keys) == 0 {
		return
	}
	config.Update(func(s *config.Settings) {
		current := make(map[string]bool)
		for _, item := range strings.Split(s.InvalidAPIKeys, ",") {
			if item = strings.TrimSpace(item); item != "" {
				current[item] = true
			}
		}
		for _, key := range keys {
			current[key] = true
		}
		merged := make([]string, 0, len(current))
		for key := range current {
			merged = append(merged, key)
		}
		sort.Strings(merged)
		s.InvalidAPIKeys = strings.Join(merged, ",")
	})
}

// sleepRandom 睡眠 [min,max) 区间的随机时长，ctx 取消时立即返回。
func sleepRandom(ctx context.Context, min, max time.Duration) {
	if max <= min {
		return
	}
	d := min + time.Duration(rand.Int63n(int64(max-min)))
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}
