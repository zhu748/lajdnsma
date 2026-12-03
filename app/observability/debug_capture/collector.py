"""单次请求的调试抓包收集器与上游录制辅助函数。"""
from __future__ import annotations

import json
from threading import Lock
from typing import Callable

from app.observability.context import get_current_attempt, get_current_request_report
from app.observability.debug_capture.serializer import (
    _assemble_payload,
    _assemble_sse_text,
    to_jsonable,
)
from app.observability.debug_capture.store import DebugCaptureStore, debug_capture_store
from app.observability.redaction import sanitize_headers, sanitize_url
from app.observability.request_params.schema import protocol_label_from_path as _protocol_label
from app.utils.request_registry import utc_now as _utc_now

# 默认指向主仓库；兼容性门面可通过 set_store_provider 绑定词法闭包，
# 以便测试 monkeypatch app.utils.debug_capture.debug_capture_store 无缝生效。
_store_provider: Callable[[], DebugCaptureStore] = lambda: debug_capture_store


def set_store_provider(provider: Callable[[], DebugCaptureStore]) -> None:
    global _store_provider
    _store_provider = provider


class RequestDebugCapture:
    """单次请求的完整调试抓包收集器（仅在 DEBUG_MODE=True 时实例化）。"""

    def __init__(self, request_id: str, scope: dict):
        self.request_id = request_id
        self.method = str(scope.get("method") or "POST")
        self.path = str(scope.get("path") or "")
        raw_query = scope.get("query_string", b"")
        query_str = (
            raw_query.decode("latin-1")
            if isinstance(raw_query, (bytes, bytearray))
            else str(raw_query or "")
        )
        self.query = sanitize_url("?" + query_str).lstrip("?") if query_str else ""
        self.client_headers = sanitize_headers(scope.get("headers") or [])
        self._client_req_chunks: list[bytes] = []
        self._client_resp_chunks: list[bytes] = []
        self.client_response_status: int = 0
        self.client_response_media_type: str = ""
        self.client_response_headers: dict[str, str] = {}
        self._lock = Lock()
        self._attempt_order: list[str] = []
        self._attempts: dict[str, dict] = {}
        self._saved = False

    def append_client_request_bytes(self, data: bytes):
        if data:
            self._client_req_chunks.append(bytes(data))

    def set_client_response_start(self, status: int, headers, media_type: str):
        self.client_response_status = int(status or 0)
        self.client_response_headers = sanitize_headers(headers or [])
        self.client_response_media_type = media_type or ""

    def append_client_response_bytes(self, data: bytes):
        if data:
            self._client_resp_chunks.append(bytes(data))

    def _get_or_create_attempt_locked(self, attempt_id: str) -> dict:
        entry = self._attempts.get(attempt_id)
        if entry is None:
            entry = {
                "attempt_id": attempt_id,
                "attempt_number": len(self._attempt_order) + 1,
                "backend": "",
                "model": "",
                "key": "",
                "streaming": False,
                "started_at": _utc_now(),
                "ended_at": None,
                "duration_ms": None,
                "outcome": "运行中",
                "reason": "",
                "status_code": None,
                "error": "",
                "request": None,
                "response_status_code": None,
                "response_headers": {},
                "raw_response": None,
                "raw_chunks": [],
                "raw_error_body": None,
            }
            self._attempt_order.append(attempt_id)
            self._attempts[attempt_id] = entry
        return entry

    def ensure_attempt(self, attempt_record: dict):
        if not isinstance(attempt_record, dict) or not attempt_record.get("attempt_id"):
            return
        with self._lock:
            entry = self._get_or_create_attempt_locked(attempt_record["attempt_id"])
            entry["attempt_number"] = attempt_record.get("number", entry["attempt_number"])
            entry["backend"] = attempt_record.get("backend", entry["backend"])
            entry["model"] = attempt_record.get("model", entry["model"])
            entry["key"] = attempt_record.get("key", entry["key"])
            entry["streaming"] = bool(attempt_record.get("streaming", entry["streaming"]))

    def finish_attempt(self, attempt_record: dict, error=None):
        if not isinstance(attempt_record, dict) or not attempt_record.get("attempt_id"):
            return
        with self._lock:
            entry = self._get_or_create_attempt_locked(attempt_record["attempt_id"])
            entry["ended_at"] = _utc_now()
            started = attempt_record.get("started_ms")
            ended = attempt_record.get("ended_ms")
            if isinstance(started, (int, float)) and isinstance(ended, (int, float)):
                entry["duration_ms"] = round(max(0.0, ended - started), 2)
            entry["outcome"] = attempt_record.get("outcome", entry["outcome"])
            entry["reason"] = attempt_record.get("reason", entry["reason"])
            if attempt_record.get("status_code") is not None:
                entry["status_code"] = attempt_record["status_code"]
            if error is not None:
                entry["error"] = f"{type(error).__name__}: {error}"

    def record_upstream_request(
        self, attempt_id: str, *, method: str, url: str, headers=None, body=None
    ):
        with self._lock:
            entry = self._get_or_create_attempt_locked(attempt_id)
            entry["request"] = {
                "method": str(method or "POST"),
                "url": sanitize_url(url),
                "headers": sanitize_headers(headers),
                "body": to_jsonable(body),
            }

    def record_upstream_response_meta(self, attempt_id: str, *, status_code=None, headers=None):
        with self._lock:
            entry = self._get_or_create_attempt_locked(attempt_id)
            if status_code is not None:
                entry["response_status_code"] = int(status_code)
                entry["status_code"] = int(status_code)
            if headers is not None:
                entry["response_headers"] = sanitize_headers(headers)

    def record_upstream_response_body(self, attempt_id: str, body, *, is_stream: bool = False):
        serialized = to_jsonable(body)
        with self._lock:
            entry = self._get_or_create_attempt_locked(attempt_id)
            if is_stream:
                entry["raw_chunks"].append(serialized)
            else:
                entry["raw_response"] = serialized

    def record_upstream_error(
        self,
        attempt_id: str,
        *,
        status_code=None,
        headers=None,
        error_type: str = "",
        error_message: str = "",
        raw_body=None,
    ):
        with self._lock:
            entry = self._get_or_create_attempt_locked(attempt_id)
            if status_code is not None:
                entry["response_status_code"] = int(status_code)
                entry["status_code"] = int(status_code)
            if headers is not None:
                entry["response_headers"] = sanitize_headers(headers)
            if error_type or error_message:
                entry["error"] = f"{error_type}: {error_message}".strip(": ")
            if raw_body is not None:
                entry["raw_error_body"] = to_jsonable(raw_body)

    def _build_client_request(self) -> dict:
        raw_bytes = b"".join(self._client_req_chunks)
        text = raw_bytes.decode("utf-8", errors="replace") if raw_bytes else ""
        parsed = None
        if text.strip():
            try:
                parsed = json.loads(text)
            except ValueError:
                parsed = None
        result = {
            "method": self.method,
            "path": self.path,
            "query": self.query,
            "headers": self.client_headers,
            "size_bytes": len(raw_bytes),
            "body": parsed,
        }
        if parsed is None and text:
            result["raw_body"] = text
        return result

    def _build_client_response(self) -> dict:
        raw_bytes = b"".join(self._client_resp_chunks)
        text = raw_bytes.decode("utf-8", errors="replace") if raw_bytes else ""
        parsed = None
        if self.client_response_media_type == "text/event-stream":
            assembled = _assemble_sse_text(text)
        else:
            if text.strip():
                try:
                    parsed = json.loads(text)
                except ValueError:
                    parsed = None
            assembled = _assemble_payload(raw_response=parsed)
        return {
            "status_code": self.client_response_status,
            "media_type": self.client_response_media_type,
            "headers": self.client_response_headers,
            "size_bytes": len(raw_bytes),
            "text": assembled["text"],
            "reasoning": assembled["reasoning"],
            "tool_calls": assembled["tool_calls"],
            "finish_reason": assembled["finish_reason"],
            "usage": assembled["usage"],
            "body": parsed,
            "raw_body": text,
        }

    def finalize_and_save(self, report_snapshot: dict) -> bool:
        if self._saved:
            return True
        self._saved = True
        try:
            client_request = self._build_client_request()
            client_response = self._build_client_response()

            upstream_attempts = []
            upstream_request_bytes = 0
            best_model_reply = None
            with self._lock:
                ordered_entries = [self._attempts[aid] for aid in self._attempt_order]

            for entry in ordered_entries:
                req_obj = entry.get("request")
                if req_obj is not None:
                    try:
                        upstream_request_bytes += len(
                            json.dumps(req_obj.get("body"), ensure_ascii=False).encode("utf-8")
                        )
                    except Exception:
                        pass
                assembled = _assemble_payload(
                    raw_response=entry.get("raw_response"),
                    raw_chunks=entry.get("raw_chunks"),
                )
                upstream_attempts.append({
                    "attempt_id": entry["attempt_id"],
                    "attempt_number": entry["attempt_number"],
                    "backend": entry["backend"],
                    "model": entry["model"],
                    "key": entry["key"],
                    "streaming": entry["streaming"],
                    "started_at": entry["started_at"],
                    "ended_at": entry["ended_at"],
                    "duration_ms": entry["duration_ms"],
                    "outcome": entry["outcome"],
                    "reason": entry["reason"],
                    "status_code": entry["status_code"],
                    "error": entry["error"],
                    "request": req_obj,
                    "response": {
                        "status_code": entry["response_status_code"],
                        "headers": entry["response_headers"],
                        "text": assembled["text"],
                        "reasoning": assembled["reasoning"],
                        "tool_calls": assembled["tool_calls"],
                        "finish_reason": assembled["finish_reason"],
                        "usage": assembled["usage"],
                        "raw_response": entry["raw_response"],
                        "raw_chunks": entry["raw_chunks"] if entry["raw_chunks"] else None,
                        "raw_error_body": entry["raw_error_body"],
                    },
                })
                if entry["outcome"] == "完成" or (
                    best_model_reply is None
                    and (assembled["text"] or assembled["reasoning"] or assembled["tool_calls"])
                ):
                    best_model_reply = assembled

            if best_model_reply is None:
                best_model_reply = {
                    "text": client_response["text"],
                    "reasoning": client_response["reasoning"],
                    "tool_calls": client_response["tool_calls"],
                    "finish_reason": client_response["finish_reason"]
                    or report_snapshot.get("finish_reason", ""),
                    "usage": client_response["usage"] or report_snapshot.get("usage"),
                }

            model_response = {
                "text": best_model_reply["text"],
                "reasoning": best_model_reply["reasoning"],
                "tool_calls": best_model_reply["tool_calls"],
                "finish_reason": best_model_reply["finish_reason"]
                or report_snapshot.get("finish_reason", ""),
                "usage": best_model_reply["usage"] or report_snapshot.get("usage"),
                "text_chars": len(best_model_reply["text"]),
                "reasoning_chars": len(best_model_reply["reasoning"]),
            }

            req_params = report_snapshot.get("params") or {}
            summary = {
                "request_id": self.request_id,
                "captured_at": report_snapshot.get("received_at") or _utc_now(),
                "ended_at": report_snapshot.get("ended_at") or _utc_now(),
                "duration_ms": report_snapshot.get("duration_ms"),
                "method": self.method,
                "path": self.path,
                "protocol": _protocol_label(self.path),
                "backend": report_snapshot.get("backend", ""),
                "requested_model": report_snapshot.get("requested_model", ""),
                "model": report_snapshot.get("model", ""),
                "request_type": report_snapshot.get("request_type", ""),
                "source": report_snapshot.get("source", ""),
                "status_code": report_snapshot.get("status_code", self.client_response_status),
                "outcome": report_snapshot.get("outcome", ""),
                "finish_reason": model_response["finish_reason"],
                "attempt_count": len(upstream_attempts),
                "max_output_tokens": req_params.get("max_output_tokens"),
                "thinking_label": req_params.get("thinking_label") or "",
                "search_enabled": bool(req_params.get("search_enabled")),
                "request_params": req_params,
                "usage": report_snapshot.get("usage"),
            }

            document = {
                "schema_version": 1,
                "summary": summary,
                "model_response": model_response,
                "upstream_attempts": upstream_attempts,
                "client_request": client_request,
                "client_response": client_response,
            }

            meta = {
                "request_id": self.request_id,
                "captured_at": summary["captured_at"],
                "ended_at": summary["ended_at"],
                "duration_ms": summary["duration_ms"],
                "method": summary["method"],
                "path": summary["path"],
                "protocol": summary["protocol"],
                "backend": summary["backend"],
                "requested_model": summary["requested_model"],
                "model": summary["model"],
                "request_type": summary["request_type"],
                "source": summary["source"],
                "status_code": summary["status_code"],
                "outcome": summary["outcome"],
                "finish_reason": summary["finish_reason"],
                "attempt_count": summary["attempt_count"],
                "max_output_tokens": summary["max_output_tokens"],
                "thinking_label": summary["thinking_label"],
                "search_enabled": summary["search_enabled"],
                "response_chars": model_response["text_chars"],
                "reasoning_chars": model_response["reasoning_chars"],
                "tool_calls_count": len(model_response["tool_calls"]),
                "upstream_request_bytes": upstream_request_bytes,
                "size_bytes": 0,
            }

            return _store_provider().save(self.request_id, document, meta)
        finally:
            self._client_req_chunks.clear()
            self._client_resp_chunks.clear()
            with self._lock:
                self._attempts.clear()
                self._attempt_order.clear()


def _active_capture_and_attempt() -> tuple[RequestDebugCapture | None, str]:
    report = get_current_request_report()
    capture = getattr(report, "debug_capture", None) if report is not None else None
    if capture is None:
        return None, ""
    attempt = get_current_attempt()
    attempt_id = attempt.get("attempt_id", "") if isinstance(attempt, dict) else ""
    if not attempt_id:
        attempt_id = f"{capture.request_id}-upstream"
    return capture, attempt_id


def record_upstream_request(*, method: str, url: str, headers=None, body=None):
    capture, attempt_id = _active_capture_and_attempt()
    if capture is None:
        return
    try:
        capture.record_upstream_request(attempt_id, method=method, url=url, headers=headers, body=body)
    except Exception:
        pass


def record_upstream_response_body(body, *, is_stream: bool = False):
    capture, attempt_id = _active_capture_and_attempt()
    if capture is None:
        return
    try:
        capture.record_upstream_response_body(attempt_id, body, is_stream=is_stream)
    except Exception:
        pass


def record_upstream_error(
    *,
    status_code=None,
    headers=None,
    error_type: str = "",
    error_message: str = "",
    raw_body=None,
):
    capture, attempt_id = _active_capture_and_attempt()
    if capture is None:
        return
    try:
        capture.record_upstream_error(
            attempt_id,
            status_code=status_code,
            headers=headers,
            error_type=error_type,
            error_message=error_message,
            raw_body=raw_body,
        )
    except Exception:
        pass


def record_http_response_meta(response):
    capture, attempt_id = _active_capture_and_attempt()
    if capture is None:
        return
    try:
        status_code = getattr(response, "status_code", None)
        raw_headers = getattr(response, "headers", None)
        headers = dict(raw_headers) if raw_headers is not None else None
        capture.record_upstream_response_meta(
            attempt_id,
            status_code=status_code if isinstance(status_code, int) else None,
            headers=headers,
        )
    except Exception:
        pass


def record_http_response_error(response):
    capture, attempt_id = _active_capture_and_attempt()
    if capture is None:
        return
    try:
        status_code = getattr(response, "status_code", None)
        raw_headers = getattr(response, "headers", None)
        headers = dict(raw_headers) if raw_headers is not None else None
        raw_body = getattr(response, "text", None)
        capture.record_upstream_error(
            attempt_id,
            status_code=status_code if isinstance(status_code, int) else None,
            headers=headers,
            raw_body=raw_body,
        )
    except Exception:
        pass
