package debugcapture

// 对应 app/observability/debug_capture/store.py：
// 调试抓包磁盘存储、元数据索引、配额淘汰与流式 ZIP 打包。

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"lajdnsma-go/internal/config"
)

// metaKeys 对应 _META_KEYS：索引与列表接口只携带这些元数据字段（顺序即 JSON 输出顺序）。
var metaKeys = []string{
	"request_id", "captured_at", "ended_at", "duration_ms", "method", "path", "protocol",
	"backend", "requested_model", "model", "request_type", "source", "status_code", "outcome",
	"finish_reason", "attempt_count", "max_output_tokens", "thinking_label", "search_enabled",
	"response_chars", "reasoning_chars", "tool_calls_count", "upstream_request_bytes", "size_bytes",
}

// Store 对应 DebugCaptureStore：磁盘持久化 + 轻量元数据索引的调试抓包仓库。
type Store struct {
	mu         sync.Mutex
	loadedDir  string
	activeDir  string
	records    []*Obj // 最新在前，仅存 _META_KEYS 元数据
	byID       map[string]*Obj
	totalBytes int64
}

// NewStore 创建一个空仓库；索引在首次访问时按当前配置的目录懒加载。
func NewStore() *Store {
	return &Store{byID: map[string]*Obj{}}
}

// DefaultStore 对应 Python 的 debug_capture_store 单例。
var DefaultStore = NewStore()

// IsDebugModeEnabled 对应 is_debug_mode_enabled。
func IsDebugModeEnabled() bool { return config.Get().DebugMode }

// MaxRecords 对应 _max_records：至少为 1。
func MaxRecords() int { return max(1, config.Get().DebugMaxRecords) }

// MaxTotalBytes 对应 _max_total_bytes：DEBUG_MAX_TOTAL_MB（至少 10 MB）换算为字节。
func MaxTotalBytes() int64 { return int64(max(10, config.Get().DebugMaxTotalMB)) * 1024 * 1024 }

// FallbackCaptureDir 对应 _fallback_capture_dir：系统临时目录下的 hajimi_debug_captures。
func FallbackCaptureDir() string { return filepath.Join(os.TempDir(), "hajimi_debug_captures") }

// GetCaptureDir 对应 get_capture_dir：DEBUG_CAPTURE_DIR → STORAGE_DIR/debug_captures（需 ENABLE_STORAGE）→ 临时目录。
func GetCaptureDir() string {
	s := config.Get()
	if configured := strings.TrimSpace(s.DebugCaptureDir); configured != "" {
		return configured
	}
	if s.EnableStorage {
		if storageDir := strings.TrimSpace(s.StorageDir); storageDir != "" {
			return filepath.Join(storageDir, "debug_captures")
		}
	}
	return FallbackCaptureDir()
}

func recordPath(directory, requestID string) string {
	return filepath.Join(directory, requestID+".json")
}

func indexPath(directory string) string { return filepath.Join(directory, "index.json") }

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// resolveDirLocked 对应 _resolve_dir_locked：配置目录变化时重新加载索引；create 时确保目录存在，
// 创建失败则回退到临时目录。
func (s *Store) resolveDirLocked(create bool) (string, error) {
	desired := GetCaptureDir()
	if s.loadedDir == "" || filepath.Clean(s.loadedDir) != filepath.Clean(desired) {
		s.loadedDir = desired
		target := desired
		if info, err := os.Stat(desired); (err == nil && !info.IsDir()) || (err != nil && !os.IsNotExist(err)) {
			target = FallbackCaptureDir()
		}
		s.loadDirectoryLocked(target)
	}
	target := s.activeDir
	if target == "" {
		target = desired
	}
	if create {
		if err := os.MkdirAll(target, 0o700); err != nil {
			fallback := FallbackCaptureDir()
			if err2 := os.MkdirAll(fallback, 0o700); err2 != nil {
				return "", err2
			}
			s.loadDirectoryLocked(fallback)
			target = fallback
		}
	}
	return target, nil
}

func (s *Store) loadDirectoryLocked(directory string) {
	s.activeDir = directory
	s.records = nil
	s.byID = make(map[string]*Obj)
	s.totalBytes = 0
	s.loadIndexLocked(directory)
}

// sanitizeMeta 对应 _sanitize_meta：仅保留 _META_KEYS 中的字段（缺失为 None）。
func sanitizeMeta(meta *Obj) *Obj {
	out := NewObj()
	for _, key := range metaKeys {
		v, _ := meta.Get(key)
		out.Set(key, v)
	}
	return out
}

// loadIndexLocked 对应 _load_index_locked：读取 index.json，丢弃无效/重复/文件缺失的条目；解析失败视为空。
func (s *Store) loadIndexLocked(directory string) {
	raw, err := os.ReadFile(indexPath(directory))
	if err != nil {
		return
	}
	value, err := parseJSON(raw)
	if err != nil {
		return
	}
	items, ok := value.([]any)
	if !ok {
		return
	}
	loaded := []*Obj{}
	byID := map[string]*Obj{}
	for _, item := range items {
		obj := asObj(item)
		if obj == nil {
			continue
		}
		rid, ok := get(obj, "request_id").(string)
		if !ok || !IsValidRequestID(rid) {
			continue
		}
		if _, dup := byID[rid]; dup {
			continue
		}
		if !fileExists(recordPath(directory, rid)) {
			continue
		}
		clean := sanitizeMeta(obj)
		loaded = append(loaded, clean)
		byID[rid] = clean
		s.totalBytes += sizeBytesOf(clean)
	}
	s.records = loaded
	s.byID = byID
}

// writeJSONAtomic 对应 _write_json_atomic：先写唯一临时文件再原子替换，临时文件残留时清理。
func writeJSONAtomic(target string, payload []byte) error {
	file, err := os.CreateTemp(filepath.Dir(target), ".capture-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(payload); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), target)
}

// persistIndexLocked 对应 _persist_index_locked：把元数据索引写回 index.json（失败忽略）。
func (s *Store) persistIndexLocked(directory string) {
	if err := writeJSONAtomic(indexPath(directory), []byte(pyDumps(objList(s.records), 2))); err != nil {
		// 对应 Python 的 except OSError: pass
		_ = err
	}
}

func sizeBytesOf(meta *Obj) int64 {
	if f, ok := isNumber(get(meta, "size_bytes")); ok {
		return int64(f)
	}
	return 0
}

// evictLocked 对应 _evict_locked：超过条数或总字节上限时从最旧开始删除（至少保留一条）。
func (s *Store) evictLocked(directory string) {
	limitCount := MaxRecords()
	limitBytes := MaxTotalBytes()
	for len(s.records) > 1 && (len(s.records) > limitCount || s.totalBytes > limitBytes) {
		last := len(s.records) - 1
		oldest := s.records[last]
		rid, _ := get(oldest, "request_id").(string)
		if err := os.Remove(recordPath(directory, rid)); err != nil && !os.IsNotExist(err) {
			return
		}
		s.records[last] = nil
		s.records = s.records[:last]
		delete(s.byID, rid)
		s.totalBytes -= sizeBytesOf(oldest)
	}
}

// Save 对应 save(request_id, document, meta)：写入完整 JSON 文档并更新索引，随后执行配额淘汰。
// meta 为 nil 时从 document["summary"] 推导。返回是否保存成功。
func (s *Store) Save(requestID string, document, meta any) bool {
	if !IsValidRequestID(requestID) {
		return false
	}
	doc := ToJSONable(document)
	payloadBytes := []byte(pyDumps(doc, 2))
	metaObj := asObj(meta)
	if metaObj == nil {
		metaObj = asObj(get(doc, "summary"))
	}
	if metaObj == nil {
		metaObj = NewObj()
	}
	cleanMeta := sanitizeMeta(metaObj)
	// request_id 以调用参数为准：索引/驱逐都依赖它，meta 缺失时不能留空。
	cleanMeta.Set("request_id", requestID)
	cleanMeta.Set("size_bytes", int64(len(payloadBytes)))
	if int64(len(payloadBytes)) > MaxTotalBytes() {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(true)
	if err != nil {
		return false
	}
	if err := writeJSONAtomic(recordPath(directory, requestID), payloadBytes); err != nil {
		return false
	}
	if previous := s.byID[requestID]; previous != nil {
		s.records = slices.DeleteFunc(s.records, func(item *Obj) bool { return item == previous })
		s.totalBytes -= sizeBytesOf(previous)
	}
	s.records = slices.Insert(s.records, 0, cleanMeta)
	s.byID[requestID] = cleanMeta
	s.totalBytes += int64(len(payloadBytes))
	s.evictLocked(directory)
	s.persistIndexLocked(directory)
	return true
}

// ApplyRetentionLimits 按当前 DEBUG_MAX_RECORDS / DEBUG_MAX_TOTAL_MB 立即淘汰超出上限的旧抓包，返回删除条数。
func (s *Store) ApplyRetentionLimits() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(false)
	if err != nil {
		return 0
	}
	before := len(s.records)
	if before == 0 {
		return 0
	}
	s.evictLocked(directory)
	removed := before - len(s.records)
	if removed > 0 && fileExists(directory) {
		s.persistIndexLocked(directory)
	}
	return removed
}

func (s *Store) Count() int {
	count, _ := s.Usage()
	return count
}

func (s *Store) TotalBytes() int64 {
	_, bytes := s.Usage()
	return bytes
}

// Usage reads the record count and disk size from the same index snapshot.
func (s *Store) Usage() (count int, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.resolveDirLocked(false)
	return len(s.records), s.totalBytes
}

// HasRecord 对应 has_record。
func (s *Store) HasRecord(requestID string) bool {
	if !IsValidRequestID(requestID) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(false)
	if err != nil {
		return false
	}
	if _, ok := s.byID[requestID]; !ok {
		return false
	}
	return fileExists(recordPath(directory, requestID))
}

func recordsToPlain(records []*Obj) []map[string]any {
	out := make([]map[string]any, 0, len(records))
	for _, r := range records {
		if m, ok := toPlain(r).(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// ListMetadata 对应 list_metadata：严格返回元数据列表，绝不附带请求体或模型回复正文。
func (s *Store) ListMetadata() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(false)
	if err != nil {
		directory = ""
	}
	removed := false
	s.records = slices.DeleteFunc(s.records, func(item *Obj) bool {
		rid, _ := get(item, "request_id").(string)
		if fileExists(recordPath(directory, rid)) {
			return false
		}
		delete(s.byID, rid)
		s.totalBytes -= sizeBytesOf(item)
		removed = true
		return true
	})
	if removed && directory != "" && fileExists(directory) {
		s.persistIndexLocked(directory)
	}
	return map[string]any{
		"enabled":      IsDebugModeEnabled(),
		"count":        len(s.records),
		"total_bytes":  s.totalBytes,
		"max_records":  MaxRecords(),
		"max_total_mb": MaxTotalBytes() / (1024 * 1024),
		"records":      recordsToPlain(s.records),
	}
}

// readRecordLocked 读取记录文件原始字节（不加锁版本供 Export 使用）。
func (s *Store) readRecord(requestID string) ([]byte, bool) {
	path, _, ok := s.GetRecordFile(requestID)
	if !ok {
		return nil, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return raw, true
}

// GetRecordFile 对应 get_record_file：返回记录文件路径与元数据拷贝。
func (s *Store) GetRecordFile(requestID string) (string, map[string]any, bool) {
	if !IsValidRequestID(requestID) {
		return "", nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(false)
	if err != nil {
		return "", nil, false
	}
	meta, ok := s.byID[requestID]
	if !ok {
		return "", nil, false
	}
	path := recordPath(directory, requestID)
	if !fileExists(path) {
		return "", nil, false
	}
	m, _ := toPlain(meta.Clone()).(map[string]any)
	return path, m, true
}

// DeleteRecord deletes one capture and updates the index.
func (s *Store) DeleteRecord(requestID string) (bool, error) {
	removed, err := s.deleteRecords([]string{requestID})
	return removed > 0, err
}

// DeleteFromStore removes records and persists their updated index once.
func (s *Store) DeleteFromStore(requestIDs []string) int {
	removed, _ := s.deleteRecords(requestIDs)
	return removed
}

func (s *Store) deleteRecords(requestIDs []string) (int, error) {
	if len(requestIDs) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(false)
	if err != nil {
		return 0, err
	}
	removed := 0
	var deleteErr error
	for _, rid := range requestIDs {
		if !IsValidRequestID(rid) {
			continue
		}
		err := os.Remove(recordPath(directory, rid))
		if err != nil && !os.IsNotExist(err) {
			if deleteErr == nil {
				deleteErr = err
			}
			continue
		}
		previous := s.byID[rid]
		if previous != nil {
			delete(s.byID, rid)
			s.totalBytes -= sizeBytesOf(previous)
		}
		if err == nil || previous != nil {
			removed++
		}
	}
	if removed > 0 {
		s.records = slices.DeleteFunc(s.records, func(item *Obj) bool {
			rid, _ := get(item, "request_id").(string)
			return s.byID[rid] == nil
		})
		if fileExists(directory) {
			s.persistIndexLocked(directory)
		}
	}
	return removed, deleteErr
}

// Clear 对应 clear：清空索引并删除目录下全部 .json / .tmp 文件，返回清理的记录条数。
func (s *Store) Clear() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(false)
	if err != nil {
		return 0
	}
	cleared := len(s.records)
	s.records = nil
	clear(s.byID)
	s.totalBytes = 0
	if !fileExists(directory) {
		return cleared
	}
	entries, _ := os.ReadDir(directory)
	for _, entry := range entries {
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".json" && ext != ".tmp" {
			continue
		}
		info, err := os.Stat(filepath.Join(directory, entry.Name()))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		_ = os.Remove(filepath.Join(directory, entry.Name()))
	}
	return cleared
}

type zipItem struct {
	idx  int
	meta *Obj
	path string
}

func (s *Store) zipItems() ([]zipItem, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	directory, err := s.resolveDirLocked(false)
	if err != nil {
		return nil, ""
	}
	var items []zipItem
	for idx, meta := range s.records {
		rid, _ := get(meta, "request_id").(string)
		path := recordPath(directory, rid)
		if fileExists(path) {
			items = append(items, zipItem{idx: idx + 1, meta: meta, path: path})
		}
	}
	return items, directory
}

func addZipBytes(zw *zip.Writer, name string, data []byte) error {
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()}
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func addZipFile(zw *zip.Writer, path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	h := &zip.FileHeader{Name: name, Method: zip.Deflate, Modified: info.ModTime()}
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

func writeZipEntries(zw *zip.Writer, items []zipItem, exportFormat string) error {
	manifest := make([]any, len(items))
	for i, it := range items {
		manifest[i] = it.meta
	}
	if err := addZipBytes(zw, "manifest.json", []byte(pyDumps(manifest, 2))); err != nil {
		return err
	}
	for _, it := range items {
		rid, _ := get(it.meta, "request_id").(string)
		modelSeg := SanitizeFilenameSegment(pyStr(orElse(get(it.meta, "model"), get(it.meta, "requested_model"), "")), "model")
		baseName := fmt.Sprintf("records/%04d_%s_%s", it.idx, modelSeg, rid)
		if exportFormat == "json" || exportFormat == "both" {
			if err := addZipFile(zw, it.path, baseName+".json"); err != nil {
				return err
			}
		}
		if exportFormat == "txt" || exportFormat == "both" {
			raw, err := os.ReadFile(it.path)
			if err != nil {
				return err
			}
			report, err := FormatRecordBytesAsTxt(raw)
			if err != nil {
				return err
			}
			if err := addZipBytes(zw, baseName+".txt", []byte(report)); err != nil {
				return err
			}
		}
	}
	return nil
}

// BuildZipArchive 对应 build_zip_archive(export_format=)：把当前全部抓包记录打包为临时 ZIP 文件
// （manifest.json + records/NNNN_模型_请求编号.json|txt），返回文件路径与记录条数；调用方负责删除临时文件。
func (s *Store) BuildZipArchive(exportFormat string) (string, int, error) {
	items, _ := s.zipItems()
	f, err := os.CreateTemp("", "hajimi-debug-export-*.zip")
	if err != nil {
		return "", 0, err
	}
	zipPath := f.Name()
	zw := zip.NewWriter(f)
	if err := writeZipEntries(zw, items, exportFormat); err != nil {
		_ = zw.Close()
		_ = f.Close()
		_ = os.Remove(zipPath)
		return "", 0, err
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		_ = os.Remove(zipPath)
		return "", 0, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(zipPath)
		return "", 0, err
	}
	return zipPath, len(items), nil
}
