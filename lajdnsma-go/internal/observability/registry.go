package observability

import (
	"container/list"
	"maps"
	"os"
	"sync"
	"time"

	"lajdnsma-go/internal/core"
)

// 对应 app/utils/request_registry.py：进程内、有界的请求历史；运行中的 HTTP 请求绝不被驱逐。

// TimeSeriesPoint 对应 series 桶的快照点：timestamp 为分钟起点（毫秒）。
type TimeSeriesPoint struct {
	Timestamp int64 `json:"timestamp"`
	Calls     int64 `json:"calls"`
	Tokens    int64 `json:"tokens"`
	Failures  int64 `json:"failures"`
}

type seriesBucket struct {
	calls, tokens, failures int64
}

// Snapshot 对应 RequestRegistry.snapshot() 的返回字典（JSON 键名与 Python 一致）。
// Generation 不在 Python 的返回值中，仅供调用方判断统计周期，不序列化。
type Snapshot struct {
	InstanceID      string            `json:"instance_id"`
	Scope           string            `json:"scope"`
	PID             int               `json:"pid"`
	PeriodStartedAt string            `json:"period_started_at"`
	ActiveCount     int               `json:"active_count"`
	WaitingCount    int64             `json:"waiting_count"`
	StreamingCount  int64             `json:"streaming_count"`
	RetryingCount   int64             `json:"retrying_count"`
	CoalescedCount  int64             `json:"coalesced_count"`
	UpstreamActive  int64             `json:"upstream_active"`
	Counts          map[string]int64  `json:"counts"`
	Tokens          map[string]int64  `json:"tokens"`
	Requests        []map[string]any  `json:"requests"`
	Cursor          int64             `json:"cursor"`
	Gap             bool              `json:"gap"`
	HistoryReset    bool              `json:"history_reset,omitempty"`
	HistoryCapacity int               `json:"history_capacity"`
	TimeSeries      []TimeSeriesPoint `json:"time_series"`
	Generation      int64             `json:"-"`
}

// Registry 对应 RequestRegistry。锁序约定：先 Registry.mu 再 RequestReport.mu，反向持锁禁止。
type Registry struct {
	mu              sync.Mutex
	capacity        int
	instanceID      string
	active          map[string]*list.Element
	activeOrder     list.List // oldest request first
	upstreamReports map[string]*RequestReport
	recent          []map[string]any
	recentStart     int // index of the oldest retained record
	sequence        int64
	historyCleared  int64 // last completed sequence before the most recent clear
	periodStartedAt string
	generation      int64
	counts          map[string]int64
	tokens          map[string]int64
	series          map[int64]*seriesBucket
	seriesMinute    int64
}

// NewRegistry 对应 RequestRegistry(capacity=300)。
func NewRegistry(capacity int) *Registry {
	if capacity < 0 {
		capacity = 0
	}
	r := &Registry{
		capacity:        capacity,
		instanceID:      randomHex(12),
		active:          make(map[string]*list.Element),
		upstreamReports: map[string]*RequestReport{},
	}
	r.Reset()
	return r
}

// Default 对应模块级 request_registry = RequestRegistry()。
var Default = NewRegistry(300)

// InstanceID 返回当前实例标识。
func (r *Registry) InstanceID() string { return r.instanceID }

// Generation 返回当前统计周期代号（每次 Reset 递增）。
func (r *Registry) Generation() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.generation
}

// Sequence 返回最近一条已结束请求的序号。
func (r *Registry) Sequence() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sequence
}

// Reset 对应 reset()：重置周期起点、计数与时间序列；运行中的请求保留但不再计入新周期。
func (r *Registry) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.periodStartedAt = utcNow()
	r.generation++
	r.counts = map[string]int64{}
	r.tokens = map[string]int64{}
	r.series = map[int64]*seriesBucket{}
	r.seriesMinute = 0
}

// ClearHistory 对应 clear_history：清空已结束请求的历史记录（运行中的请求保留）。
func (r *Registry) ClearHistory() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.recent) > 0 {
		r.historyCleared = r.sequence
	}
	r.recent = nil
	r.recentStart = 0
}

// Start 对应 start(report)：登记运行中的请求，received 计数加一。
func (r *Registry) Start(report *RequestReport) {
	if report == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	report.registry = r
	report.generation = r.generation
	if element := r.active[report.requestID]; element != nil {
		element.Value = report
	} else {
		r.active[report.requestID] = r.activeOrder.PushBack(report)
	}
	r.counts["received"]++
}

// refreshUpstream tracks the current count even when attempt events overlap.
func (r *Registry) refreshUpstream(report *RequestReport) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if report.upstreamActiveCount() > 0 {
		r.upstreamReports[report.requestID] = report
	} else {
		delete(r.upstreamReports, report.requestID)
	}
}

// Finish 对应 finish(report, record)：登记结束记录并累计计数/时间序列。
// report 若属于旧统计周期（Start 之后发生过 Reset），仍进入历史但不计数。
func (r *Registry) Finish(report *RequestReport, record map[string]any) {
	if report == nil || record == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if element := r.active[report.requestID]; element != nil {
		delete(r.active, report.requestID)
		r.activeOrder.Remove(element)
	}
	r.sequence++
	record["sequence"] = r.sequence
	if len(r.recent) < r.capacity {
		r.recent = append(r.recent, record)
	} else if r.capacity > 0 {
		r.recent[r.recentStart] = record
		r.recentStart = (r.recentStart + 1) % r.capacity
	}
	if report.generation != r.generation {
		return
	}
	outcome := core.AsString(record["outcome"])
	source := core.AsString(record["source"])
	r.counts[outcome]++
	r.counts["completed"]++
	if source == "缓存" {
		r.counts["cache_hits"]++
	} else {
		r.counts["cache_hits"] += 0
	}
	usage := recordUsage(record["usage"])
	if usage["total_tokens"] != nil {
		r.counts["usage_known"]++
	} else {
		r.counts["usage_known"] += 0
	}
	minute := time.Now().Unix() / 60
	bucket := r.series[minute]
	if bucket == nil {
		bucket = &seriesBucket{}
		r.series[minute] = bucket
	}
	bucket.calls++
	if outcome != "成功" {
		bucket.failures++
	}
	if source == "上游" {
		for name, value := range usage {
			if iv, ok := intOrNone(value); ok {
				r.tokens[name] += int64(iv)
			}
		}
		if iv, ok := intOrNone(usage["total_tokens"]); ok {
			bucket.tokens += int64(iv)
		}
	}
	if minute != r.seriesMinute {
		r.seriesMinute = minute
		for key := range r.series {
			if key < minute-1440 {
				delete(r.series, key)
			}
		}
	}
}

// recordUsage 把 Finish 收到的 usage 统一为四键映射（接受 map 或 TokenUsage）。
func recordUsage(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case TokenUsage:
		return t.ToMap()
	case *TokenUsage:
		if t != nil {
			return t.ToMap()
		}
	}
	return map[string]any{}
}

// Snapshot 对应 snapshot(after=0)：运行中的请求（后开始者在前）与 sequence > after 的历史记录。
func (r *Registry) Snapshot(after int64) Snapshot {
	return r.SnapshotForInstance(after, "")
}

// SnapshotForInstance validates the history cursor against the instance that issued it.
func (r *Registry) SnapshotForInstance(after int64, instanceID string) Snapshot {
	r.mu.Lock()
	if after > r.sequence || (instanceID != "" && instanceID != r.instanceID) {
		after = 0
	}
	active := make([]*RequestReport, 0, r.activeOrder.Len())
	for element := r.activeOrder.Back(); element != nil; element = element.Prev() {
		active = append(active, element.Value.(*RequestReport))
	}
	upstreams := make([]*RequestReport, 0, len(r.upstreamReports))
	for _, rep := range r.upstreamReports {
		upstreams = append(upstreams, rep)
	}
	minute := time.Now().Unix() / 60
	points := make([]TimeSeriesPoint, 0, 31)
	for key := minute - 30; key <= minute; key++ {
		p := TimeSeriesPoint{Timestamp: key * 60000}
		if b := r.series[key]; b != nil {
			p.Calls, p.Tokens, p.Failures = b.calls, b.tokens, b.failures
		}
		points = append(points, p)
	}
	requests := make([]map[string]any, len(active), len(active)+len(r.recent))
	for i := len(r.recent) - 1; i >= 0; i-- {
		record := r.recent[(r.recentStart+i)%len(r.recent)]
		seq, _ := isPyInt(record["sequence"])
		if int64(seq) <= after {
			break
		}
		requests = append(requests, record)
	}
	gap := false
	if after != 0 && len(r.recent) > 0 {
		oldest, _ := isPyInt(r.recent[r.recentStart]["sequence"])
		gap = after < int64(oldest)-1
	}
	snapshot := Snapshot{
		InstanceID:      r.instanceID,
		Scope:           "当前进程",
		PID:             os.Getpid(),
		PeriodStartedAt: r.periodStartedAt,
		ActiveCount:     len(active),
		Counts:          maps.Clone(r.counts),
		Tokens:          maps.Clone(r.tokens),
		Requests:        requests,
		Cursor:          r.sequence,
		Gap:             gap,
		HistoryReset:    after != 0 && after <= r.historyCleared,
		HistoryCapacity: r.capacity,
		TimeSeries:      points,
		Generation:      r.generation,
	}
	r.mu.Unlock()

	// Copy request details without blocking registry updates from other requests.
	for i, report := range active {
		record := report.Snapshot()
		requests[i] = record
		switch record["stage"] {
		case "等待上游":
			snapshot.WaitingCount++
		case "正在输出":
			snapshot.StreamingCount++
		case "重试等待":
			snapshot.RetryingCount++
		case "合并等待":
			snapshot.CoalescedCount++
		}
	}
	for _, report := range upstreams {
		snapshot.UpstreamActive += int64(report.upstreamActiveCount())
	}
	return snapshot
}

// registryOrDefault 返回报告所属的注册表（未经 Start 登记时为 Default）。
func (r *RequestReport) registryOrDefault() *Registry {
	if r.registry != nil {
		return r.registry
	}
	return Default
}
