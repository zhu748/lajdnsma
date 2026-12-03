"""调试抓包磁盘存储、元数据索引、配额淘汰与流式 ZIP 打包。"""
from __future__ import annotations

import json
import os
import pathlib
import tempfile
from threading import Lock
import uuid
import zipfile

import app.config.settings as settings
from app.observability.debug_capture.serializer import (
    is_valid_request_id,
    sanitize_filename_segment,
)
from app.observability.debug_capture.txt_exporter import format_record_as_txt

_META_KEYS = (
    "request_id",
    "captured_at",
    "ended_at",
    "duration_ms",
    "method",
    "path",
    "protocol",
    "backend",
    "requested_model",
    "model",
    "request_type",
    "source",
    "status_code",
    "outcome",
    "finish_reason",
    "attempt_count",
    "max_output_tokens",
    "thinking_label",
    "search_enabled",
    "response_chars",
    "reasoning_chars",
    "tool_calls_count",
    "upstream_request_bytes",
    "size_bytes",
)


def is_debug_mode_enabled() -> bool:
    return bool(getattr(settings, "DEBUG_MODE", False))


def _max_records() -> int:
    try:
        return max(1, int(getattr(settings, "DEBUG_MAX_RECORDS", 100)))
    except (TypeError, ValueError):
        return 100


def _max_total_bytes() -> int:
    try:
        return max(10, int(getattr(settings, "DEBUG_MAX_TOTAL_MB", 200))) * 1024 * 1024
    except (TypeError, ValueError):
        return 200 * 1024 * 1024


def get_capture_dir() -> pathlib.Path:
    configured = str(getattr(settings, "DEBUG_CAPTURE_DIR", "") or "").strip()
    if configured:
        return pathlib.Path(configured)
    if getattr(settings, "ENABLE_STORAGE", False):
        storage_dir = str(getattr(settings, "STORAGE_DIR", "") or "").strip()
        if storage_dir:
            return pathlib.Path(storage_dir) / "debug_captures"
    return pathlib.Path(tempfile.gettempdir()) / "hajimi_debug_captures"


_capture_dir_provider = get_capture_dir


def set_capture_dir_provider(provider) -> None:
    global _capture_dir_provider
    _capture_dir_provider = provider


def _fallback_capture_dir() -> pathlib.Path:
    return pathlib.Path(tempfile.gettempdir()) / "hajimi_debug_captures"


class DebugCaptureStore:
    """磁盘持久化 + 轻量元数据索引的调试抓包仓库。"""

    def __init__(self):
        self._lock = Lock()
        self._loaded_dir: pathlib.Path | None = None
        self._active_dir: pathlib.Path | None = None
        self._records: list[dict] = []  # 最新在前，仅存 _META_KEYS 元数据
        self._by_id: dict[str, dict] = {}

    def _resolve_dir_locked(self, *, create: bool = False) -> pathlib.Path:
        desired = _capture_dir_provider()
        if self._loaded_dir != desired:
            self._loaded_dir = desired
            self._active_dir = desired
            self._records = []
            self._by_id = {}
            self._load_index_locked(desired)

        target = self._active_dir or desired
        if create:
            try:
                target.mkdir(parents=True, exist_ok=True)
            except OSError:
                fallback = _fallback_capture_dir()
                fallback.mkdir(parents=True, exist_ok=True)
                self._active_dir = fallback
                target = fallback
        return target

    def _record_path(self, directory: pathlib.Path, request_id: str) -> pathlib.Path:
        return directory / f"{request_id}.json"

    def _index_path(self, directory: pathlib.Path) -> pathlib.Path:
        return directory / "index.json"

    def _sanitize_meta(self, meta: dict) -> dict:
        return {key: meta.get(key) for key in _META_KEYS}

    def _load_index_locked(self, directory: pathlib.Path):
        index_file = self._index_path(directory)
        if not index_file.exists():
            return
        try:
            raw = json.loads(index_file.read_text(encoding="utf-8"))
            if not isinstance(raw, list):
                return
            loaded = []
            by_id = {}
            for item in raw:
                if not isinstance(item, dict):
                    continue
                rid = item.get("request_id")
                if not is_valid_request_id(rid) or rid in by_id:
                    continue
                if not self._record_path(directory, rid).exists():
                    continue
                clean = self._sanitize_meta(item)
                loaded.append(clean)
                by_id[rid] = clean
            self._records = loaded
            self._by_id = by_id
        except Exception:
            self._records = []
            self._by_id = {}

    def _write_json_atomic(self, target: pathlib.Path, payload_bytes: bytes):
        # 唯一临时文件名防止并发线程写盘冲突
        tmp_path = target.with_suffix(
            f"{target.suffix}.{os.getpid()}.{uuid.uuid4().hex[:8]}.tmp"
        )
        try:
            with open(tmp_path, "wb") as fh:
                fh.write(payload_bytes)
                fh.flush()
            os.replace(tmp_path, target)
        finally:
            if tmp_path.exists():
                try:
                    tmp_path.unlink()
                except OSError:
                    pass

    def _persist_index_locked(self, directory: pathlib.Path):
        try:
            index_bytes = json.dumps(self._records, ensure_ascii=False, indent=2).encode("utf-8")
            self._write_json_atomic(self._index_path(directory), index_bytes)
        except OSError:
            pass

    def _evict_locked(self, directory: pathlib.Path):
        limit_count = _max_records()
        limit_bytes = _max_total_bytes()
        total = sum(int(r.get("size_bytes") or 0) for r in self._records)
        while len(self._records) > 1 and (len(self._records) > limit_count or total > limit_bytes):
            oldest = self._records.pop()
            rid = oldest["request_id"]
            self._by_id.pop(rid, None)
            total -= int(oldest.get("size_bytes") or 0)
            try:
                self._record_path(directory, rid).unlink(missing_ok=True)
            except OSError:
                pass

    def save(self, request_id: str, document: dict, meta: dict) -> bool:
        if not is_valid_request_id(request_id):
            return False
        payload_bytes = json.dumps(document, ensure_ascii=False, indent=2).encode("utf-8")
        clean_meta = self._sanitize_meta(meta)
        clean_meta["size_bytes"] = len(payload_bytes)
        with self._lock:
            directory = self._resolve_dir_locked(create=True)
            target = self._record_path(directory, request_id)
            try:
                self._write_json_atomic(target, payload_bytes)
            except OSError:
                return False
            if request_id in self._by_id:
                self._records = [r for r in self._records if r["request_id"] != request_id]
            self._records.insert(0, clean_meta)
            self._by_id[request_id] = clean_meta
            self._evict_locked(directory)
            self._persist_index_locked(directory)
            return True

    def apply_retention_limits(self) -> int:
        """按当前 DEBUG_MAX_RECORDS / DEBUG_MAX_TOTAL_MB 立即淘汰超出上限的旧抓包。"""
        with self._lock:
            directory = self._resolve_dir_locked(create=False)
            before = len(self._records)
            if not self._records:
                return 0
            self._evict_locked(directory)
            removed = before - len(self._records)
            if removed > 0 and directory.exists():
                self._persist_index_locked(directory)
            return removed

    def count(self) -> int:
        with self._lock:
            self._resolve_dir_locked(create=False)
            return len(self._records)

    def total_bytes(self) -> int:
        with self._lock:
            self._resolve_dir_locked(create=False)
            return sum(int(r.get("size_bytes") or 0) for r in self._records)

    def has_record(self, request_id: str) -> bool:
        if not is_valid_request_id(request_id):
            return False
        with self._lock:
            directory = self._resolve_dir_locked(create=False)
            if request_id not in self._by_id:
                return False
            return self._record_path(directory, request_id).exists()

    def list_metadata(self) -> dict:
        """严格返回元数据列表，绝不附带请求体或模型回复正文。"""
        with self._lock:
            directory = self._resolve_dir_locked(create=False)
            alive = [
                dict(item)
                for item in self._records
                if self._record_path(directory, item["request_id"]).exists()
            ]
            if len(alive) != len(self._records):
                self._records = [self._sanitize_meta(item) for item in alive]
                self._by_id = {item["request_id"]: item for item in self._records}
                if directory.exists():
                    self._persist_index_locked(directory)
            total = sum(int(r.get("size_bytes") or 0) for r in alive)
            return {
                "enabled": is_debug_mode_enabled(),
                "count": len(alive),
                "total_bytes": total,
                "max_records": _max_records(),
                "max_total_mb": _max_total_bytes() // (1024 * 1024),
                "records": alive,
            }

    def get_record_file(self, request_id: str) -> tuple[pathlib.Path, dict] | None:
        if not is_valid_request_id(request_id):
            return None
        with self._lock:
            directory = self._resolve_dir_locked(create=False)
            meta = self._by_id.get(request_id)
            if meta is None:
                return None
            path = self._record_path(directory, request_id)
            if not path.exists():
                return None
            return path, dict(meta)

    def delete_record(self, request_id: str) -> bool:
        if not is_valid_request_id(request_id):
            return False
        with self._lock:
            directory = self._resolve_dir_locked(create=False)
            existed = request_id in self._by_id
            self._by_id.pop(request_id, None)
            self._records = [r for r in self._records if r["request_id"] != request_id]
            path = self._record_path(directory, request_id)
            if path.exists():
                existed = True
                try:
                    path.unlink()
                except OSError:
                    pass
            if directory.exists():
                self._persist_index_locked(directory)
            return existed

    def clear(self) -> int:
        with self._lock:
            directory = self._resolve_dir_locked(create=False)
            cleared = len(self._records)
            self._records = []
            self._by_id = {}
            if directory.exists():
                for child in directory.iterdir():
                    if child.is_file() and child.suffix in {".json", ".tmp"}:
                        try:
                            child.unlink()
                        except OSError:
                            pass
            return cleared

    def build_zip_archive(self, *, export_format: str = "json") -> tuple[pathlib.Path, int]:
        """将当前全部抓包记录打包为临时 ZIP 文件（按文件流式写入）。"""
        with self._lock:
            directory = self._resolve_dir_locked(create=False)
            items = []
            for idx, meta in enumerate(self._records, start=1):
                path = self._record_path(directory, meta["request_id"])
                if path.exists():
                    items.append((idx, dict(meta), path))

        fd, tmp_name = tempfile.mkstemp(prefix="hajimi-debug-export-", suffix=".zip")
        os.close(fd)
        zip_path = pathlib.Path(tmp_name)
        manifest = [meta for _, meta, _ in items]
        with zipfile.ZipFile(zip_path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
            zf.writestr("manifest.json", json.dumps(manifest, ensure_ascii=False, indent=2))
            for idx, meta, path in items:
                model_seg = sanitize_filename_segment(
                    meta.get("model") or meta.get("requested_model"), "model"
                )
                base_name = f"records/{idx:04d}_{model_seg}_{meta['request_id']}"
                if export_format in {"json", "both"}:
                    zf.write(path, arcname=f"{base_name}.json")
                if export_format in {"txt", "both"}:
                    zf.writestr(f"{base_name}.txt", format_record_as_txt(path))
        return zip_path, len(items)


debug_capture_store = DebugCaptureStore()
