package debugcapture

// 对应 app/observability/debug_capture/collector.py 的模块级录制辅助函数
// （record_upstream_request / record_upstream_response_body / record_upstream_error /
// record_http_response_meta / record_http_response_error）以及 debug_capture_store 的访问入口。
// Python 依靠 contextvars 找到"当前请求的抓包 / 当前上游尝试"；Go 版本改为显式的
// (requestID, attemptID)，并通过 Collector 的进行中登记表定位 *Record。

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/logging"
	"lajdnsma-go/internal/redact"
)

// maxActiveRecords 是进行中抓包登记表的上限。Go 侧新增的防泄漏保护：
// 请求结束后必须调用 Finish（或直接调用 Record.FinalizeAndSave）移除登记。
const maxActiveRecords = 4096

// Collector 是调试抓包门面：登记进行中的 *Record，把按 (requestID, attemptID) 寻址的录制调用
// 转发给对应抓包，并暴露存储仓库（对应 Python 的 debug_capture_store）的查询、导出与清理能力。
// 零值不可用，请使用 NewCollector 或 Default。
type Collector struct {
	store  *Store
	mu     sync.Mutex
	active map[string]*Record
	order  []string
}

// NewCollector 创建使用独立 Store 的收集器：进行中登记表与索引彼此隔离，捕获目录仍来自全局配置。
func NewCollector() *Collector {
	return &Collector{store: NewStore(), active: map[string]*Record{}}
}

// Default 是进程级默认收集器（对应 Python 的 debug_capture_store 单例与各请求的 RequestDebugCapture）。
var Default = &Collector{store: DefaultStore, active: map[string]*Record{}}

// Store 返回收集器使用的存储仓库。
func (c *Collector) Store() *Store { return c.store }

// Enabled 对应 is_debug_mode_enabled：DEBUG_MODE 未开启时 Begin 返回 nil、录制调用全部为空操作。
func (c *Collector) Enabled() bool { return IsDebugModeEnabled() }

func (c *Collector) register(requestID string, rec *Record) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.active[requestID]; !exists {
		c.order = append(c.order, requestID)
		if len(c.order) > maxActiveRecords {
			oldest := c.order[0]
			c.order = c.order[1:]
			delete(c.active, oldest)
		}
	}
	c.active[requestID] = rec
}

func (c *Collector) forget(requestID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.active, requestID)
	for i, id := range c.order {
		if id == requestID {
			c.order = append(c.order[:i], c.order[i+1:]...)
			break
		}
	}
}

func (c *Collector) lookup(requestID string) *Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active[requestID]
}

// Begin 对应 RequestDebugCapture 的创建（仅在 DEBUG_MODE 开启时返回非 nil，否则返回 nil），
// 并登记为进行中的抓包。protocol 为空时与 Python 一致，摘要中的协议完全由 path 推断。
func (c *Collector) Begin(requestID, path, protocol string) *Record {
	rec := c.BeginRequest(requestID, "POST", path, "", nil)
	if rec != nil {
		rec.SetSourceProtocol(protocol)
	}
	return rec
}

// BeginRequest 是 Begin 的完整形式（对应 scope 中的 method / path / query_string / headers）。
func (c *Collector) BeginRequest(requestID, method, path, query string, headers map[string]string) *Record {
	if !c.Enabled() {
		return nil
	}
	rec := newRecordWithStore(c.store, requestID, method, path, query, headers)
	rec.owner = c
	c.register(requestID, rec)
	return rec
}

// Update 对进行中的抓包执行 fn（例如 EnsureAttempt / FinishAttempt / SetClientResponseStart /
// SetSnapshot）；抓包不存在（未开启 DEBUG_MODE 或已结束）时不执行。
func (c *Collector) Update(requestID string, fn func(*Record)) {
	if rec := c.lookup(requestID); rec != nil {
		fn(rec)
	}
}

// FinishWithSnapshot 对应 finalize_and_save(report_snapshot)：组装文档、写入存储并结束该抓包。
// 抓包不存在时返回 false；重复调用返回 false（首次已保存）。
func (c *Collector) FinishWithSnapshot(requestID string, snapshot map[string]any) bool {
	rec := c.lookup(requestID)
	if rec == nil {
		return false
	}
	return rec.FinalizeAndSave(snapshot)
}

// Finish 用 Update / SetSnapshot 预先设置的 RequestReport 快照收尾并落盘（未设置时按空快照处理）。
func (c *Collector) Finish(requestID string) {
	rec := c.lookup(requestID)
	if rec == nil {
		return
	}
	rec.mu.Lock()
	snapshot := rec.snapshot
	rec.mu.Unlock()
	rec.FinalizeAndSave(snapshot)
}

// RecordClientRequest 记录客户端请求头（脱敏后覆盖）与请求体字节（对应 append_client_request_bytes）。
func (c *Collector) RecordClientRequest(requestID string, headers map[string]string, body []byte) {
	c.Update(requestID, func(rec *Record) {
		if headers != nil {
			m := redact.SanitizeHeaders(headers)
			if m == nil {
				m = map[string]string{}
			}
			rec.mu.Lock()
			rec.clientHeaders = m
			rec.mu.Unlock()
		}
		if len(body) > 0 {
			rec.AppendClientRequestBytes(body)
		}
	})
}

// RecordUpstreamRequest 对应 record_upstream_request(method="POST", url, headers, body)：
// body 为发往上游的原始请求字节，按 JSON 解析后完整记录；method 为空时记录为 POST。
func (c *Collector) RecordUpstreamRequest(requestID, attemptID, url string, headers map[string]string, body []byte) {
	c.RecordUpstreamRequestWithMethod(requestID, attemptID, "", url, headers, body)
}

// RecordUpstreamRequestWithMethod 是 record_upstream_request 的完整形式（SDK 调用记录为 method="SDK"）。
func (c *Collector) RecordUpstreamRequestWithMethod(requestID, attemptID, method, url string, headers map[string]string, body []byte) {
	c.Update(requestID, func(rec *Record) {
		rec.RecordUpstreamRequest(attemptID, method, url, headers, body)
	})
}

// RecordUpstreamResponseMeta 对应 record_http_response_meta：记录上游响应状态码与响应头（脱敏）。
// status 为 0 表示未提供。
func (c *Collector) RecordUpstreamResponseMeta(requestID, attemptID string, status int, headers map[string]string) {
	c.Update(requestID, func(rec *Record) {
		rec.RecordUpstreamResponseMeta(attemptID, status, headers)
	})
}

// RecordUpstreamResponse 记录非流式上游响应：状态码、响应头与响应体字节（按 JSON 解析后完整记录）。
func (c *Collector) RecordUpstreamResponse(requestID, attemptID string, status int, headers map[string]string, body []byte) {
	c.Update(requestID, func(rec *Record) {
		rec.RecordUpstreamResponseMeta(attemptID, status, headers)
		if len(body) > 0 {
			rec.RecordUpstreamResponseBody(attemptID, body, false)
		}
	})
}

// RecordUpstreamChunk 对应 record_upstream_response_body(chunk, is_stream=True)：追加一帧流式分片。
func (c *Collector) RecordUpstreamChunk(requestID, attemptID string, chunk []byte) {
	if len(chunk) == 0 {
		return
	}
	c.Update(requestID, func(rec *Record) {
		rec.RecordUpstreamResponseBody(attemptID, chunk, true)
	})
}

// RecordUpstreamError 对应 record_upstream_error：记录上游错误的状态码、响应头、异常类型/信息与错误响应原文。
func (c *Collector) RecordUpstreamError(requestID, attemptID string, status int, headers map[string]string, errorType, errorMessage string, rawBody []byte) {
	c.Update(requestID, func(rec *Record) {
		rec.RecordUpstreamError(attemptID, status, headers, errorType, errorMessage, rawBody)
	})
}

// RecordHTTPResponseError 对应 record_http_response_error(response)：非 200 响应只记录状态码、响应头与原文。
func (c *Collector) RecordHTTPResponseError(requestID, attemptID string, status int, headers map[string]string, rawBody []byte) {
	c.RecordUpstreamError(requestID, attemptID, status, headers, "", "", rawBody)
}

// RecordError 把异常写到该请求最近一次上游尝试的 error 字段（对应 finish_attempt 的 error 参数，
// 形如 "TypeName: message"）；尚无上游尝试时写入 "{request_id}-upstream"（对应 _active_capture_and_attempt 的回退）。
func (c *Collector) RecordError(requestID string, err error) {
	c.Update(requestID, func(rec *Record) {
		rec.RecordAttemptError(rec.currentAttemptID(), err)
	})
}

// currentAttemptID 返回最近一次上游尝试的编号；没有尝试时使用 "{request_id}-upstream"。
func (r *Record) currentAttemptID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.attemptOrder); n > 0 {
		return r.attemptOrder[n-1]
	}
	return r.requestID + "-upstream"
}

// RecordAttemptError 对应 finish_attempt(record, error) 中 error 非 None 的效果：写入 "类型: 信息"。
func (r *Record) RecordAttemptError(attemptID string, err error) {
	if err == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saved {
		return
	}
	entry := r.getOrCreateAttemptLocked(attemptID)
	entry.Set("error", fmt.Sprintf("%s: %s", errorTypeName(err), err.Error()))
}

// ---- 存储访问入口（对应 debug_capture_store 的各方法） ----

// Save 对应 DebugCaptureStore.save(request_id, document, meta)。
func (c *Collector) Save(requestID string, document, meta any) bool {
	return c.store.Save(requestID, document, meta)
}

// LoadAll 触发目录解析/索引加载，并返回全部元数据（最新在前）。
func (c *Collector) LoadAll() []map[string]any { return c.List() }

// DeleteFromStore 逐条删除记录，返回删除条数。
func (c *Collector) DeleteFromStore(requestIDs []string) int {
	return c.store.DeleteFromStore(requestIDs)
}

// Delete 逐条删除记录，返回删除条数。
func (c *Collector) Delete(requestIDs []string) int { return c.store.DeleteFromStore(requestIDs) }

// List 返回仪表盘列表使用的元数据（最新在前）；完整统计信息见 ListMetadata。
func (c *Collector) List() []map[string]any {
	records, _ := c.store.ListMetadata()["records"].([]map[string]any)
	return records
}

// ListMetadata 对应 list_metadata：{enabled, count, total_bytes, max_records, max_total_mb, records}。
func (c *Collector) ListMetadata() map[string]any { return c.store.ListMetadata() }

// HasRecord 对应 has_record。
func (c *Collector) HasRecord(requestID string) bool { return c.store.HasRecord(requestID) }

// Count 对应 count。
func (c *Collector) Count() int { return c.store.Count() }

// TotalBytes 对应 total_bytes。
func (c *Collector) TotalBytes() int64 { return c.store.TotalBytes() }

// ApplyRetentionLimits 对应 apply_retention_limits。
func (c *Collector) ApplyRetentionLimits() int { return c.store.ApplyRetentionLimits() }

// GetRecordFile 对应 get_record_file：返回记录文件路径（供 FileResponse 式下载）与元数据拷贝。
func (c *Collector) GetRecordFile(requestID string) (string, map[string]any, bool) {
	return c.store.GetRecordFile(requestID)
}

// Get 读取并解析完整抓包文档（仅调试下载使用；在线接口只应返回 List 的元数据）。
func (c *Collector) Get(requestID string) (map[string]any, bool) {
	raw, ok := c.store.readRecord(requestID)
	if !ok {
		return nil, false
	}
	doc, err := parseJSON(raw)
	if err != nil {
		return nil, false
	}
	m, ok := toPlain(doc).(map[string]any)
	return m, ok
}

// exportFilename 对应 debug.py 中的 f"debug-{model_seg}-{request_id}.{export_format}"。
func exportFilename(meta map[string]any, requestID, exportFormat string) string {
	model := meta["model"]
	if !truthy(model) {
		model = meta["requested_model"]
	}
	if model == nil {
		model = ""
	}
	return fmt.Sprintf("debug-%s-%s.%s", SanitizeFilenameSegment(pyStr(model), "model"), requestID, exportFormat)
}

// ExportText 对应 /api/debug/records/{request_id}/download?format=txt：
// 返回纯文本报告字节、下载文件名与是否找到记录。
func (c *Collector) ExportText(requestID string) ([]byte, string, bool) {
	_, meta, ok := c.store.GetRecordFile(requestID)
	if !ok {
		return nil, "", false
	}
	raw, ok := c.store.readRecord(requestID)
	if !ok {
		return nil, "", false
	}
	report, err := FormatRecordBytesAsTxt(raw)
	if err != nil {
		return nil, "", false
	}
	return []byte(report), exportFilename(meta, requestID, "txt"), true
}

// ExportJSON 对应 /api/debug/records/{request_id}/download?format=json：返回记录文件原始字节与下载文件名。
func (c *Collector) ExportJSON(requestID string) ([]byte, string, bool) {
	_, meta, ok := c.store.GetRecordFile(requestID)
	if !ok {
		return nil, "", false
	}
	raw, ok := c.store.readRecord(requestID)
	if !ok {
		return nil, "", false
	}
	return raw, exportFilename(meta, requestID, "json"), true
}

// BuildZipArchive 对应 build_zip_archive：打包为临时 ZIP 文件（推荐仪表盘下载使用，按文件流式写入），
// 返回文件路径、记录条数与错误；调用方发送完成后负责删除临时文件。
func (c *Collector) BuildZipArchive(exportFormat string) (string, int, error) {
	return c.store.BuildZipArchive(exportFormat)
}

// exportAllFilename 对应 f"hajimi-debug-captures-{datetime.now().strftime('%Y%m%d-%H%M%S')}.zip"。
func exportAllFilename() string {
	return "hajimi-debug-captures-" + time.Now().Format("20060102-150405") + ".zip"
}

// ExportAll 对应 /api/debug/download-all?format=json：把全部抓包（含 manifest.json）打包为 ZIP 字节，
// 返回 ZIP 内容与下载文件名。记录很多时请改用 BuildZipArchive 的临时文件版本。
func (c *Collector) ExportAll() ([]byte, string) {
	items, _ := c.store.zipItems()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if err := writeZipEntries(zw, items, "json"); err != nil {
		return nil, ""
	}
	if err := zw.Close(); err != nil {
		return nil, ""
	}
	return buf.Bytes(), exportAllFilename()
}

// Clear 清空全部抓包并记录日志：reason 非空时原样记录，为空时记录 Python 的默认文案
// "调试抓包记录已清空（共清理 N 条）"。返回清理的记录条数。
func (c *Collector) Clear(reason string) int {
	cleared := c.store.Clear()
	msg := reason
	if msg == "" {
		msg = fmt.Sprintf("调试抓包记录已清空（共清理 %d 条）", cleared)
	}
	logging.Infof(context.Background(), strings.TrimSpace(msg))
	return cleared
}

// ---- 作用于 DefaultStore 的包级函数 ----

// Save 对应 DebugCaptureStore.save（默认仓库）。
func Save(requestID string, document, meta any) bool {
	return DefaultStore.Save(requestID, document, meta)
}

// LoadAll 加载默认仓库的索引并返回全部元数据（最新在前）。
func LoadAll() []map[string]any { return recordsToPlain(allRecords(DefaultStore)) }

func allRecords(s *Store) []*Obj {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.resolveDirLocked(false)
	return append([]*Obj(nil), s.records...)
}

// DeleteFromStore 从默认仓库逐条删除记录，返回删除条数。
func DeleteFromStore(requestIDs []string) int { return DefaultStore.DeleteFromStore(requestIDs) }
