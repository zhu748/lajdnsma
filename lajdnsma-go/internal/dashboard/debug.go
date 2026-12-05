// debug.go 对应 app/api/dashboard/debug.py：调试抓包管理端点
// （元数据列表 / 单条下载 / 打包下载 / 清理删除）。
//
// 注意：与 Python 一致，本模块刻意不提供任何在线预览/查看详情端点；列表接口
// 仅返回元数据，完整上游请求与模型回复正文只能经由带 attachment 头的下载接口导出。
package dashboard

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"lajdnsma-go/internal/debugcapture"
	"lajdnsma-go/internal/logging"
)

// attachmentHeaders 对应 _attachment_headers。
func attachmentHeaders(filename string) map[string]string {
	return map[string]string{
		"Content-Disposition":    fmt.Sprintf("attachment; filename=\"%s\"", filename),
		"X-Content-Type-Options": "nosniff",
		"Cache-Control":          "no-store",
	}
}

// unlinkQuietly 对应 _unlink_quietly。
func unlinkQuietly(path string) {
	if path == "" {
		return
	}
	_ = os.Remove(path)
}

// handleDebugRecords 对应 GET /debug/records。
func (h *Handler) handleDebugRecords(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	store := debugcapture.DefaultStore
	if store == nil {
		writeJSON(w, http.StatusOK, map[string]any{})
		return
	}
	writeJSON(w, http.StatusOK, store.ListMetadata())
}

// handleDebugRecordDownload 对应 GET /debug/records/{request_id}/download。
func (h *Handler) handleDebugRecordDownload(w http.ResponseWriter, r *http.Request) {
	requestID := r.PathValue("request_id")
	exportFormat, ok := queryLiteral(w, r, "format", "json", []string{"json", "txt"})
	if !ok {
		return
	}
	if !debugcapture.IsValidRequestID(requestID) {
		writeAPIFailure(w, httpError(http.StatusBadRequest, "无效的请求编号"))
		return
	}
	store := debugcapture.DefaultStore
	if store == nil {
		writeAPIFailure(w, httpError(http.StatusNotFound, "未找到对应的调试记录（可能已被清理或淘汰）"))
		return
	}
	filePath, meta, found := store.GetRecordFile(requestID)
	if !found {
		writeAPIFailure(w, httpError(http.StatusNotFound, "未找到对应的调试记录（可能已被清理或淘汰）"))
		return
	}

	modelValue := meta["model"]
	if !pyTruthy(modelValue) {
		modelValue = meta["requested_model"]
	}
	modelSeg := debugcapture.SanitizeFilenameSegment(pyStr(modelValue), "model")
	filename := fmt.Sprintf("debug-%s-%s.%s", modelSeg, requestID, exportFormat)
	headers := attachmentHeaders(filename)
	for key, value := range headers {
		w.Header().Set(key, value)
	}

	if exportFormat == "txt" {
		text, err := debugcapture.FormatRecordAsTxt(filePath)
		if err != nil {
			writeAPIFailure(w, httpError(http.StatusInternalServerError, "Internal Server Error"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(text))
		return
	}

	file, err := os.Open(filePath)
	if err != nil {
		writeAPIFailure(w, httpError(http.StatusNotFound, "未找到对应的调试记录（可能已被清理或淘汰）"))
		return
	}
	defer file.Close()
	info, statErr := file.Stat()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if statErr == nil {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

// handleDebugDownloadAll 对应 GET /debug/download-all。
func (h *Handler) handleDebugDownloadAll(w http.ResponseWriter, r *http.Request) {
	exportFormat, ok := queryLiteral(w, r, "format", "json", []string{"json", "txt", "both"})
	if !ok {
		return
	}
	store := debugcapture.DefaultStore
	if store == nil {
		writeAPIFailure(w, httpError(http.StatusNotFound, "当前没有可导出的调试记录"))
		return
	}
	zipPath, count, err := store.BuildZipArchive(exportFormat)
	if err != nil {
		writeAPIFailure(w, httpError(http.StatusInternalServerError, "Internal Server Error"))
		return
	}
	if count == 0 {
		unlinkQuietly(zipPath)
		writeAPIFailure(w, httpError(http.StatusNotFound, "当前没有可导出的调试记录"))
		return
	}

	stamp := time.Now().Format("20060102-150405")
	filename := fmt.Sprintf("hajimi-debug-captures-%s.zip", stamp)
	for key, value := range attachmentHeaders(filename) {
		w.Header().Set(key, value)
	}

	file, openErr := os.Open(zipPath)
	if openErr != nil {
		unlinkQuietly(zipPath)
		writeAPIFailure(w, httpError(http.StatusInternalServerError, "Internal Server Error"))
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/zip")
	if info, statErr := file.Stat(); statErr == nil {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", info.Size()))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
	// 对应 BackgroundTask(_unlink_quietly, zip_path)：响应写完即删除临时包。
	unlinkQuietly(zipPath)
}

// handleDebugClear 对应 POST /debug/clear。
func (h *Handler) handleDebugClear(w http.ResponseWriter, r *http.Request, _ map[string]any) error {
	cleared := 0
	if debugcapture.DefaultStore != nil {
		cleared = debugcapture.DefaultStore.Clear()
	}
	logging.Infof(r.Context(), fmt.Sprintf("调试抓包记录已清空（共清理 %d 条）", cleared))
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "success",
		"cleared": cleared,
		"message": fmt.Sprintf("已清空 %d 条调试记录", cleared),
	})
	return nil
}

// handleDebugDelete 对应 POST /debug/delete。
func (h *Handler) handleDebugDelete(w http.ResponseWriter, r *http.Request, body map[string]any) error {
	requestID := body["request_id"]
	text, isString := requestID.(string)
	if !isString || !debugcapture.IsValidRequestID(text) {
		return httpError(http.StatusBadRequest, "无效的请求编号")
	}
	deleted := false
	if debugcapture.DefaultStore != nil {
		var err error
		deleted, err = debugcapture.DefaultStore.DeleteRecord(text)
		if err != nil {
			return httpError(http.StatusInternalServerError, "删除调试记录失败")
		}
	}
	if !deleted {
		return httpError(http.StatusNotFound, "未找到对应的调试记录")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "success",
		"request_id": text,
		"message":    "调试记录已删除",
	})
	return nil
}
