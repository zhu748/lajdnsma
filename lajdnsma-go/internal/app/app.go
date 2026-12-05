// Package app 是进程的装配层：把各包实例化、串联启动流程与后台任务，
// 对应 Python 侧 app/main.py 的 lifespan、模块级单例与 app/utils/maintenance.py 的调度。
package app

import (
	"context"
	"fmt"
	"math/rand"
	"os"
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
	Settings *config.Settings
	Keys     *keypool.Pool
	Cache    *cache.Manager
	Active   *active.Manager
	Sched    *maintenance.Scheduler

	// FirstValidKey 是启动探测找到的第一个可用密钥（可能为空）。
	FirstValidKey string
	// SkipKeyCheck 对应 SKIP_CHECK_API_KEY。
	SkipKeyCheck bool

	// probeInterval 是探测密钥之间的随机间隔上下界（测试可覆盖）。
	probeMin time.Duration
	probeMax time.Duration
}

// New 按 Python main.py 的模块级初始化顺序构造单例：
// load_settings → APIKeyManager → ResponseCacheManager → ActiveRequestsManager。
func New() *App {
	settings, _, err := config.LoadAll()
	if err != nil {
		logging.Warnf(context.Background(), fmt.Sprintf("加载持久化设置失败: %v", err))
	}
	a := &App{
		Settings:     settings,
		Keys:         keypool.New(),
		Cache:        cache.NewManager(settings.CacheExpiryTime, settings.MaxCacheEntries),
		Active:       active.NewManager(),
		SkipKeyCheck: strings.EqualFold(strings.TrimSpace(os.Getenv("SKIP_CHECK_API_KEY")), "true"),
		probeMin:     300 * time.Millisecond,
		probeMax:     800 * time.Millisecond,
	}
	appPool = a.Keys
	a.Keys.SetStats(stats.Default)
	return a
}

// StartBackground 启动周期任务（对应 schedule_cache_cleanup + maintenance 的定时作业）。
func (a *App) StartBackground(ctx context.Context) {
	a.Sched = maintenance.New(maintenance.Jobs{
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
			removed := logging.Default.PurgeExpired(a.Settings.LogRetentionHours)
			if removed > 0 {
				logging.Infof(context.Background(), fmt.Sprintf("清理过期日志 %d 条", removed))
			}
		},
	})
	a.Sched.Start(ctx)
}

// DailyReset 对应 maintenance.py 的每日 15:00 清理：重置统计、清空运行日志并持久化设置。
func DailyReset() {
	stats.Default.Reset()
	observability.Default.Reset()
	logging.Default.ClearAll("每日定时清理：运行日志已清空")
	config.Save()
	logging.Infof(context.Background(), "开始重置API调用统计数据")
	logging.Infof(context.Background(), "API调用统计数据已成功重置")
}

// ProbeKeys 复刻启动时的密钥探测：
//   - SKIP_CHECK_API_KEY=true：跳过探测，直接用第一个密钥并重置密钥栈；
//   - 否则顺序探测（间隔 0.3~0.8s），找到第一个有效密钥后停止，
//     剩余密钥交给 CheckRemainingKeys 在后台探测。
//
// 返回首个有效密钥与待后台探测的密钥列表。
// loadModelsFor 用启动阶段找到的密钥加载可用模型列表；失败只记录警告（与 main.py 一致）。
func (a *App) loadModelsFor(ctx context.Context, key string) {
	if err := a.LoadModels(ctx, key); err != nil {
		logging.Warnf(ctx, fmt.Sprintf("使用密钥 %s 加载可用模型失败｜错误详情：%v", redact.KeyHexID(key), err))
	}
}

func (a *App) ProbeKeys(ctx context.Context) (string, []string) {
	initialKeys := a.Keys.Keys()
	if len(initialKeys) == 0 {
		logging.Errorf(ctx, "启动时未能找到任何有效 API 密钥！")
		return "", nil
	}

	if a.SkipKeyCheck {
		logging.Infof(ctx, "跳过 API 密钥启动检查")
		a.Keys.SetKeys(initialKeys)
		a.Keys.ResetStack()
		a.loadModelsFor(ctx, initialKeys[0])
		return initialKeys[0], nil
	}

	var firstValid string
	var invalid []string
	var pending []string
	for index, key := range initialKeys {
		if index > 0 {
			sleepRandom(ctx, a.probeMin, a.probeMax)
		}
		if keypool.TestAPIKey(ctx, key) {
			logging.Infof(ctx, fmt.Sprintf("找到第一个有效密钥: %s", redact.KeyHexID(key)))
			firstValid = key
			a.Keys.SetKeys([]string{key})
			a.Keys.ResetStack()
			if index+1 < len(initialKeys) {
				pending = append([]string(nil), initialKeys[index+1:]...)
			}
			break
		}
		logging.Warnf(ctx, fmt.Sprintf("密钥 %s 无效", redact.KeyHexID(key)))
		invalid = append(invalid, key)
	}

	if firstValid == "" {
		logging.Errorf(ctx, "启动时未能找到任何有效 API 密钥！")
		return "", nil
	}

	a.loadModelsFor(ctx, firstValid)
	if len(invalid) > 0 {
		a.mergeInvalidKeys(invalid)
	}
	return firstValid, pending
}

// LoadModels 用给定密钥拉取可用模型列表并写入 gemini.AvailableModels（去掉 "models/" 前缀）。
func (a *App) LoadModels(ctx context.Context, key string) error {
	models, err := gemini.NewClientForKey(key).ListAvailableModels(ctx, key)
	if err != nil {
		return err
	}
	cleaned := make([]string, 0, len(models))
	for _, name := range models {
		cleaned = append(cleaned, strings.ReplaceAll(name, "models/", ""))
	}
	gemini.SetAvailableModels(cleaned)
	logging.Infof(ctx, fmt.Sprintf("使用密钥 %s 加载可用模型成功", redact.KeyHexID(key)))
	return nil
}

// CheckRemainingKeys 在后台探测剩余密钥（间隔 2~5s 抖动），把有效的加入密钥池。
func (a *App) CheckRemainingKeys(ctx context.Context, keys []string) {
	if len(keys) == 0 {
		return
	}
	logging.Infof(ctx, "开始在后台检查剩余 API Key 是否有效")
	valid := a.Keys.Keys()
	added := false
	var invalid []string
	for idx, key := range keys {
		if ctx.Err() != nil {
			return
		}
		if keypool.TestAPIKey(ctx, key) {
			if !contains(valid, key) {
				valid = append(valid, key)
				added = true
			}
		} else {
			invalid = append(invalid, key)
			logging.Warnf(ctx, fmt.Sprintf("API Key %s 无效", redact.KeyHexID(key)))
		}
		if idx < len(keys)-1 {
			sleepRandom(ctx, 2*time.Second, 5*time.Second)
		}
	}
	if added {
		a.Keys.SetKeys(valid)
		a.Keys.ResetStack()
	}
	a.mergeInvalidKeys(invalid)
	logging.Infof(ctx, fmt.Sprintf("密钥检查任务完成。当前总可用密钥数量: %d", a.Keys.Len()))
}

// mergeInvalidKeys 把新发现的无效密钥合并进 settings.INVALID_API_KEYS（只留在内存，不落盘明文）。
func (a *App) mergeInvalidKeys(keys []string) int {
	if len(keys) == 0 {
		return 0
	}
	current := map[string]bool{}
	for _, item := range strings.Split(a.Settings.InvalidAPIKeys, ",") {
		if item = strings.TrimSpace(item); item != "" {
			current[item] = true
		}
	}
	before := len(current)
	for _, key := range keys {
		current[key] = true
	}
	if len(current) == before {
		return 0
	}
	merged := make([]string, 0, len(current))
	for key := range current {
		merged = append(merged, key)
	}
	sortStrings(merged)
	config.Update(func(s *config.Settings) { s.InvalidAPIKeys = strings.Join(merged, ",") })
	a.Settings = config.Get()
	return len(merged)
}

func contains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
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
