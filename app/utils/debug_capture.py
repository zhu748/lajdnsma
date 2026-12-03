"""调试模式抓包存储：完整无截断记录上游请求与模型回复，仅支持下载导出与清理。

设计约束：
1. 默认关闭（settings.DEBUG_MODE=False），关闭时热路径仅做一次属性判断，
   零拷贝、零内存占用、零磁盘 IO；
2. 开启后完整采集客户端请求、每次上游尝试实际发出的请求与原始响应，以及
   网关返回给客户端的完整响应——不做任何字符数或字节数截断；
3. 落盘到独立捕获目录（单条记录原子写盘），内存中仅保留轻量元数据索引，
   避免长上下文/大回复拖垮进程内存；
4. 鉴权凭据（Authorization / x-api-key / x-goog-api-key / Cookie 及 URL
   敏感查询参数）统一脱敏为 [REDACTED]，正文内容保持原样不改写；
5. 列表接口严格只返回元数据，正文内容只能通过带 attachment 响应头的下载
   端点导出到本地查看。
"""
import base64
from dataclasses import asdict, is_dataclass
from datetime import datetime, timezone
from enum import Enum
import json
import math
import os
import pathlib
import re
import sys
import tempfile
from threading import Lock
import zipfile
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

import app.config.settings as settings

SENSITIVE_HEADERS = {
    "authorization",
    "proxy-authorization",
    "x-api-key",
    "x-goog-api-key",
    "cookie",
    "set-cookie",
}
SENSITIVE_QUERY_KEYS = {
    "key",
    "api_key",
    "apikey",
    "token",
    "access_token",
    "password",
}
_SAFE_REQUEST_ID_RE = re.compile(r"^[A-Za-z0-9_-]{1,64}$")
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


def _utc_now() -> str:
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds")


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


def _fallback_capture_dir() -> pathlib.Path:
    return pathlib.Path(tempfile.gettempdir()) / "hajimi_debug_captures"


def is_valid_request_id(request_id: str) -> bool:
    return isinstance(request_id, str) and bool(_SAFE_REQUEST_ID_RE.fullmatch(request_id))


def sanitize_filename_segment(value: str, fallback: str = "unknown") -> str:
    cleaned = re.sub(r"[^A-Za-z0-9._-]+", "_", str(value or "").strip()).strip("._-")
    return (cleaned[:48] or fallback)


def sanitize_headers(headers) -> dict[str, str]:
    """保留全部非敏感头，敏感凭据头统一脱敏。"""
    if not headers:
        return {}
    items = headers.items() if isinstance(headers, dict) else headers
    result: dict[str, str] = {}
    for raw_k, raw_v in items:
        key = raw_k.decode("latin-1") if isinstance(raw_k, (bytes, bytearray)) else str(raw_k)
        val = raw_v.decode("latin-1") if isinstance(raw_v, (bytes, bytearray)) else str(raw_v)
        if key.lower() in SENSITIVE_HEADERS:
            result[key] = "[REDACTED]"
        else:
            result[key] = val
    return result


def sanitize_url(url: str) -> str:
    """仅对 URL 查询串中的敏感参数脱敏，不截断路径或其它参数。"""
    if not isinstance(url, str) or not url:
        return ""
    try:
        parts = urlsplit(url)
        if not parts.query:
            return url
        pairs = parse_qsl(parts.query, keep_blank_values=True)
        redacted = [
            (k, "[REDACTED]" if k.lower() in SENSITIVE_QUERY_KEYS else v)
            for k, v in pairs
        ]
        return urlunsplit((parts.scheme, parts.netloc, parts.path, urlencode(redacted), parts.fragment))
    except Exception:
        return url


def to_jsonable(value, _seen: set[int] | None = None):
    """递归转换为 JSON 可序列化结构，不做任何长度或深度截断。"""
    if value is None or isinstance(value, (bool, int, str)):
        return value
    if isinstance(value, float):
        return value if math.isfinite(value) else str(value)
    if isinstance(value, (bytes, bytearray, memoryview)):
        raw = bytes(value)
        return {
            "__type__": "bytes_base64",
            "length": len(raw),
            "base64": base64.b64encode(raw).decode("ascii"),
        }
    if isinstance(value, Enum):
        return to_jsonable(value.value, _seen)

    if _seen is None:
        _seen = set()
    obj_id = id(value)
    if obj_id in _seen:
        return "<recursive_reference>"

    if isinstance(value, dict):
        _seen.add(obj_id)
        try:
            return {str(k): to_jsonable(v, _seen) for k, v in value.items()}
        finally:
            _seen.discard(obj_id)

    if isinstance(value, (list, tuple, set)):
        _seen.add(obj_id)
        try:
            return [to_jsonable(item, _seen) for item in value]
        finally:
            _seen.discard(obj_id)

    if hasattr(value, "model_dump"):
        _seen.add(obj_id)
        try:
            dumped = value.model_dump(mode="python", by_alias=True, exclude_none=True)
            return to_jsonable(dumped, _seen)
        except Exception:
            try:
                return str(value)
            except Exception:
                return f"<{type(value).__name__}>"
        finally:
            _seen.discard(obj_id)

    if is_dataclass(value) and not isinstance(value, type):
        _seen.add(obj_id)
        try:
            return to_jsonable(asdict(value), _seen)
        except Exception:
            return str(value)
        finally:
            _seen.discard(obj_id)

    if hasattr(value, "data") and isinstance(getattr(value, "data"), dict):
        return to_jsonable(value.data, _seen)

    try:
        return str(value)
    except Exception:
        return f"<{type(value).__name__}>"


def _protocol_label(path: str) -> str:
    if "/responses" in path:
        return "Responses"
    if "/messages" in path:
        return "Claude"
    if "/models/" in path:
        return "Gemini"
    if "embedding" in path or "/vector/" in path:
        return "Embedding"
    return "Chat"


class _PayloadAssembler:
    """无截断提取并拼接流式/非流式响应中的完整正文、思考与工具调用。"""

    def __init__(self):
        self.text_parts: list[str] = []
        self.reasoning_parts: list[str] = []
        self.tool_calls: list[dict] = []
        self._openai_stream_tools: dict[tuple[int, int], dict] = {}
        self._anthropic_stream_tools: dict[int, dict] = {}
        self.finish_reason: str = ""
        self.usage: dict | None = None

    def _replace_text(self, value: str):
        self.text_parts = [value] if value else []

    def _replace_reasoning(self, value: str):
        self.reasoning_parts = [value] if value else []

    def _append_content(self, content, *, replace: bool):
        if isinstance(content, str):
            if replace:
                self._replace_text(content)
            elif content:
                self.text_parts.append(content)
        elif isinstance(content, list):
            texts: list[str] = []
            thinkings: list[str] = []
            for part in content:
                if not isinstance(part, dict):
                    continue
                ptype = part.get("type")
                if ptype in {"text", "output_text"} and isinstance(part.get("text"), str):
                    texts.append(part["text"])
                elif ptype == "thinking" and isinstance(part.get("thinking"), str):
                    thinkings.append(part["thinking"])
                elif ptype in {"tool_use", "function_call"}:
                    self.tool_calls.append(part)
            if replace:
                self._replace_text("".join(texts))
                if thinkings:
                    self._replace_reasoning("".join(thinkings))
            else:
                if texts:
                    self.text_parts.append("".join(texts))
                if thinkings:
                    self.reasoning_parts.append("".join(thinkings))

    def observe(self, payload, *, stream: bool = False):
        if not isinstance(payload, dict):
            return
        if isinstance(payload.get("usage"), dict):
            self.usage = payload["usage"]
        elif isinstance(payload.get("usageMetadata"), dict):
            self.usage = payload["usageMetadata"]
        elif isinstance(payload.get("usage_metadata"), dict):
            self.usage = payload["usage_metadata"]

        # 1. Gemini / Vertex GenAI candidates
        for candidate in payload.get("candidates") or []:
            if not isinstance(candidate, dict):
                continue
            parts = (candidate.get("content") or {}).get("parts") or []
            for part in parts:
                if not isinstance(part, dict):
                    continue
                text = part.get("text")
                if isinstance(text, str) and text:
                    if part.get("thought"):
                        self.reasoning_parts.append(text)
                    else:
                        self.text_parts.append(text)
                fc = part.get("functionCall") or part.get("function_call")
                if isinstance(fc, dict):
                    self.tool_calls.append(fc)
            finish = candidate.get("finishReason") or candidate.get("finish_reason")
            if finish:
                self.finish_reason = str(finish)

        # 2. OpenAI Chat Completions (stream delta or non-stream message)
        for choice in payload.get("choices") or []:
            if not isinstance(choice, dict):
                continue
            choice_idx = choice.get("index", 0)
            is_delta = "delta" in choice
            msg = choice.get("delta") if is_delta else choice.get("message")
            if isinstance(msg, dict):
                extra_google = (msg.get("extra_content") or {}).get("google") or {}
                is_extra_thought = isinstance(extra_google, dict) and extra_google.get("thought") is True
                if is_extra_thought and isinstance(msg.get("content"), str):
                    if is_delta or stream:
                        self.reasoning_parts.append(msg["content"])
                    else:
                        self._replace_reasoning(msg["content"])
                else:
                    self._append_content(msg.get("content"), replace=not (is_delta or stream))
                reasoning_text = msg.get("reasoning_content")
                if isinstance(reasoning_text, str):
                    if is_delta or stream:
                        self.reasoning_parts.append(reasoning_text)
                    else:
                        self._replace_reasoning(reasoning_text)
                for pos, call in enumerate(msg.get("tool_calls") or []):
                    if not isinstance(call, dict):
                        continue
                    if is_delta or stream:
                        key = (choice_idx, call.get("index", pos))
                        slot = self._openai_stream_tools.setdefault(
                            key,
                            {"id": "", "type": call.get("type", "function"), "function": {"name": "", "arguments": ""}},
                        )
                        if call.get("id"):
                            slot["id"] = call["id"]
                        if call.get("type"):
                            slot["type"] = call["type"]
                        fn = call.get("function") or {}
                        if isinstance(fn, dict):
                            if fn.get("name"):
                                slot["function"]["name"] += str(fn["name"])
                            if fn.get("arguments"):
                                slot["function"]["arguments"] += str(fn["arguments"])
                    else:
                        self.tool_calls.append(call)
            if choice.get("finish_reason"):
                self.finish_reason = str(choice["finish_reason"])

        # 3. OpenAI Responses API & Anthropic Messages API
        kind = payload.get("type", "")
        if kind == "response.output_text.delta":
            if isinstance(payload.get("delta"), str):
                self.text_parts.append(payload["delta"])
        elif kind == "response.reasoning_summary_text.delta":
            if isinstance(payload.get("delta"), str):
                self.reasoning_parts.append(payload["delta"])
        elif kind in {"response.completed", "response.incomplete", "response.failed"}:
            self.observe(payload.get("response"), stream=False)
        elif kind == "content_block_start":
            block = payload.get("content_block") or {}
            if isinstance(block, dict) and block.get("type") == "tool_use":
                idx = payload.get("index", len(self._anthropic_stream_tools))
                self._anthropic_stream_tools[idx] = {
                    "type": "tool_use",
                    "id": block.get("id", ""),
                    "name": block.get("name", ""),
                    "input_raw": "",
                    "input": block.get("input"),
                }
        elif kind == "content_block_delta":
            delta = payload.get("delta") or {}
            if isinstance(delta, dict):
                if isinstance(delta.get("text"), str):
                    self.text_parts.append(delta["text"])
                if isinstance(delta.get("thinking"), str):
                    self.reasoning_parts.append(delta["thinking"])
                if isinstance(delta.get("partial_json"), str):
                    idx = payload.get("index")
                    if idx in self._anthropic_stream_tools:
                        self._anthropic_stream_tools[idx]["input_raw"] += delta["partial_json"]
        elif kind == "message_start":
            self.observe(payload.get("message"), stream=False)
        elif kind == "message_delta":
            delta = payload.get("delta") or {}
            if isinstance(delta, dict) and delta.get("stop_reason"):
                self.finish_reason = str(delta["stop_reason"])
        elif kind == "message":
            self._append_content(payload.get("content"), replace=True)
            if payload.get("stop_reason"):
                self.finish_reason = str(payload["stop_reason"])

        if payload.get("object") == "response":
            texts: list[str] = []
            reasonings: list[str] = []
            tools: list[dict] = []
            for item in payload.get("output") or []:
                if not isinstance(item, dict):
                    continue
                if item.get("type") == "message":
                    for part in item.get("content") or []:
                        if isinstance(part, dict) and part.get("type") in {"text", "output_text"}:
                            texts.append(str(part.get("text", "")))
                elif item.get("type") == "reasoning":
                    for part in item.get("summary") or []:
                        if isinstance(part, dict) and part.get("text"):
                            reasonings.append(str(part["text"]))
                elif item.get("type") == "function_call":
                    tools.append(item)
            if texts:
                self._replace_text("".join(texts))
            if reasonings:
                self._replace_reasoning("".join(reasonings))
            if tools:
                self.tool_calls = tools
            finish = (payload.get("incomplete_details") or {}).get("reason") or payload.get("status")
            if finish:
                self.finish_reason = str(finish)

    def build(self) -> dict:
        tools = list(self.tool_calls)
        if self._openai_stream_tools:
            for key in sorted(self._openai_stream_tools):
                tools.append(self._openai_stream_tools[key])
        if self._anthropic_stream_tools:
            for idx in sorted(self._anthropic_stream_tools):
                item = dict(self._anthropic_stream_tools[idx])
                raw = item.pop("input_raw", "")
                if raw:
                    try:
                        item["input"] = json.loads(raw)
                    except ValueError:
                        item["input"] = raw
                tools.append(item)
        return {
            "text": "".join(self.text_parts),
            "reasoning": "".join(self.reasoning_parts),
            "tool_calls": tools,
            "finish_reason": self.finish_reason,
            "usage": self.usage,
        }


def _assemble_sse_text(raw_text: str) -> dict:
    assembler = _PayloadAssembler()
    normalized = raw_text.replace("\r\n", "\n").replace("\r", "\n")
    for block in normalized.split("\n\n"):
        data = "\n".join(
            line[5:].lstrip(" ")
            for line in block.splitlines()
            if line.startswith("data:")
        )
        if not data or data == "[DONE]":
            continue
        try:
            payload = json.loads(data)
        except ValueError:
            continue
        assembler.observe(payload, stream=True)
    return assembler.build()


def _assemble_payload(raw_response=None, raw_chunks=None) -> dict:
    assembler = _PayloadAssembler()
    if raw_chunks:
        for chunk in raw_chunks:
            assembler.observe(chunk, stream=True)
    elif raw_response is not None:
        assembler.observe(raw_response, stream=False)
    return assembler.build()


class RequestDebugCapture:
    """单次请求的完整调试抓包收集器（仅在 DEBUG_MODE=True 时实例化）。"""

    def __init__(self, request_id: str, scope: dict):
        self.request_id = request_id
        self.method = str(scope.get("method") or "POST")
        self.path = str(scope.get("path") or "")
        raw_query = scope.get("query_string", b"")
        query_str = raw_query.decode("latin-1") if isinstance(raw_query, (bytes, bytearray)) else str(raw_query or "")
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

    def record_upstream_request(self, attempt_id: str, *, method: str, url: str, headers=None, body=None):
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
                attempt_doc = {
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
                }
                upstream_attempts.append(attempt_doc)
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
                    "finish_reason": client_response["finish_reason"] or report_snapshot.get("finish_reason", ""),
                    "usage": client_response["usage"] or report_snapshot.get("usage"),
                }

            model_response = {
                "text": best_model_reply["text"],
                "reasoning": best_model_reply["reasoning"],
                "tool_calls": best_model_reply["tool_calls"],
                "finish_reason": best_model_reply["finish_reason"] or report_snapshot.get("finish_reason", ""),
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

            return debug_capture_store.save(self.request_id, document, meta)
        finally:
            # 落盘后立即释放内存中的完整原始载荷，防止常驻内存膨胀。
            self._client_req_chunks.clear()
            self._client_resp_chunks.clear()
            with self._lock:
                self._attempts.clear()
                self._attempt_order.clear()


class DebugCaptureStore:
    """磁盘持久化 + 轻量元数据索引的调试抓包仓库。"""

    def __init__(self):
        self._lock = Lock()
        self._loaded_dir: pathlib.Path | None = None
        self._active_dir: pathlib.Path | None = None
        self._records: list[dict] = []  # 最新在前，仅存 _META_KEYS 元数据
        self._by_id: dict[str, dict] = {}

    def _resolve_dir_locked(self, *, create: bool = False) -> pathlib.Path:
        desired = get_capture_dir()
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
                if not is_valid_request_id(rid):
                    continue
                if not self._record_path(directory, rid).exists():
                    continue
                clean = self._sanitize_meta(item)
                if rid in by_id:
                    continue
                loaded.append(clean)
                by_id[rid] = clean
            self._records = loaded
            self._by_id = by_id
        except Exception:
            self._records = []
            self._by_id = {}

    def _write_json_atomic(self, target: pathlib.Path, payload_bytes: bytes):
        tmp_path = target.with_suffix(target.suffix + f".{os.getpid()}.tmp")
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
        # 始终保留最新刚写入的一条记录（len > 1），永不截断单条记录。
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
            alive = []
            for item in self._records:
                if self._record_path(directory, item["request_id"]).exists():
                    alive.append(dict(item))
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
                    if child.is_file() and (child.suffix in {".json", ".tmp"}):
                        try:
                            child.unlink()
                        except OSError:
                            pass
            return cleared

    def build_zip_archive(self, *, export_format: str = "json") -> tuple[pathlib.Path, int]:
        """将当前全部抓包记录打包为临时 ZIP 文件（按文件流式写入，不整包进内存）。"""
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
                model_seg = sanitize_filename_segment(meta.get("model") or meta.get("requested_model"), "model")
                base_name = f"records/{idx:04d}_{model_seg}_{meta['request_id']}"
                if export_format in {"json", "both"}:
                    zf.write(path, arcname=f"{base_name}.json")
                if export_format in {"txt", "both"}:
                    zf.writestr(f"{base_name}.txt", format_record_as_txt(path))
        return zip_path, len(items)


def format_record_as_txt(path: pathlib.Path) -> str:
    """将完整 JSON 调试抓包渲染为便于直接阅读的纯文本（零截断、保留真实换行）。"""
    doc = json.loads(path.read_text(encoding="utf-8"))
    summary = doc.get("summary") or {}
    model_resp = doc.get("model_response") or {}
    attempts = doc.get("upstream_attempts") or []
    client_req = doc.get("client_request") or {}
    client_resp = doc.get("client_response") or {}

    req_params = summary.get("request_params") or {}
    eff_think = req_params.get("effective_thinking") or {}
    think_str = summary.get("thinking_label") or req_params.get("thinking_label") or "未指定"
    if eff_think.get("source"):
        think_str = f"{think_str} ({eff_think['source']})"
    max_out_val = summary.get("max_output_tokens") if summary.get("max_output_tokens") is not None else req_params.get("max_output_tokens")
    max_out_str = str(max_out_val) if max_out_val is not None else "未限制"
    param_parts = [f"思考={think_str}", f"最大输出={max_out_str}"]
    if req_params.get("temperature") is not None:
        param_parts.append(f"温度={req_params['temperature']}")
    if req_params.get("top_p") is not None:
        param_parts.append(f"topP={req_params['top_p']}")
    if req_params.get("tools_count"):
        param_parts.append(f"工具声明={req_params['tools_count']}")
    if req_params.get("search_enabled"):
        param_parts.append("联网搜索=开")
    if req_params.get("prefill_fixed"):
        param_parts.append("Prefill补丁=已应用")

    lines = [
        "================================================================================",
        "Hajimi 调试抓包报告（完整未截断）",
        "================================================================================",
        f"请求编号: {summary.get('request_id', '')}",
        f"捕获时间: {summary.get('captured_at', '')}",
        f"结束时间: {summary.get('ended_at', '')}",
        f"耗时(ms): {summary.get('duration_ms', '')}",
        f"接口路径: {summary.get('method', '')} {summary.get('path', '')} ({summary.get('protocol', '')})",
        f"路由后端: {summary.get('backend', '')} | 来源: {summary.get('source', '')} | 类型: {summary.get('request_type', '')}",
        f"模型名称: 请求={summary.get('requested_model', '') or '(原生)'} -> 实际={summary.get('model', '')}",
        f"生成参数: {' | '.join(param_parts)}",
        f"结果状态: {summary.get('outcome', '')} | HTTP {summary.get('status_code', '')} | 结束原因: {summary.get('finish_reason', '')}",
        f"尝试次数: {summary.get('attempt_count', 0)}",
        f"Token用量: {json.dumps(summary.get('usage'), ensure_ascii=False)}",
        "",
        "================================================================================",
        "一、模型具体回复（未截断）",
        "================================================================================",
    ]
    if model_resp.get("reasoning"):
        lines.extend([
            f"--- 思考过程（共 {len(model_resp['reasoning'])} 字符） ---",
            model_resp["reasoning"],
            "",
        ])
    lines.extend([
        f"--- 回复正文（共 {len(model_resp.get('text') or '')} 字符） ---",
        model_resp.get("text") or "(无文本正文)",
        "",
    ])
    if model_resp.get("tool_calls"):
        lines.extend([
            f"--- 工具调用（共 {len(model_resp['tool_calls'])} 项） ---",
            json.dumps(model_resp["tool_calls"], ensure_ascii=False, indent=2),
            "",
        ])

    lines.extend([
        "================================================================================",
        f"二、上游收到的具体请求与原始响应（共 {len(attempts)} 次尝试，未截断）",
        "================================================================================",
    ])
    if not attempts:
        lines.append("(本次请求未发起上游调用，例如命中缓存或参数校验拦截)")
        lines.append("")
    for idx, att in enumerate(attempts, start=1):
        req = att.get("request") or {}
        resp = att.get("response") or {}
        lines.extend([
            f"---------------- 上游尝试 #{idx} ({att.get('attempt_id', '')}) ----------------",
            f"后端: {att.get('backend', '')} | 模型: {att.get('model', '')} | 密钥: {att.get('key', '')} | 流式: {att.get('streaming', False)}",
            f"结果: {att.get('outcome', '')} | HTTP {att.get('status_code', '')} | 耗时(ms): {att.get('duration_ms', '')}",
        ])
        if att.get("reason"):
            lines.append(f"原因: {att['reason']}")
        if att.get("error"):
            lines.append(f"异常: {att['error']}")
        lines.extend([
            "",
            "[上游收到的具体请求]",
            f"Method: {req.get('method', '')}",
            f"URL: {req.get('url', '')}",
            f"Headers: {json.dumps(req.get('headers') or {}, ensure_ascii=False, indent=2)}",
            "Body:",
            json.dumps(req.get("body"), ensure_ascii=False, indent=2),
            "",
            "[上游原始响应]",
            f"Status: {resp.get('status_code', '')}",
            f"Headers: {json.dumps(resp.get('headers') or {}, ensure_ascii=False, indent=2)}",
        ])
        if resp.get("reasoning"):
            lines.extend(["[上游思考正文]", resp["reasoning"], ""])
        if resp.get("text"):
            lines.extend(["[上游回复正文]", resp["text"], ""])
        if resp.get("tool_calls"):
            lines.extend(["[上游工具调用]", json.dumps(resp["tool_calls"], ensure_ascii=False, indent=2), ""])
        if resp.get("raw_error_body") is not None:
            lines.extend(["[上游错误响应原文]", str(resp["raw_error_body"]), ""])
        if resp.get("raw_response") is not None:
            lines.extend([
                "[上游原始响应 JSON]",
                json.dumps(resp["raw_response"], ensure_ascii=False, indent=2),
                "",
            ])
        if resp.get("raw_chunks"):
            lines.extend([
                f"[上游流式原始分片（共 {len(resp['raw_chunks'])} 帧）]",
                json.dumps(resp["raw_chunks"], ensure_ascii=False, indent=2),
                "",
            ])

    lines.extend([
        "================================================================================",
        "三、客户端发往网关的原始请求（未截断）",
        "================================================================================",
        f"Headers: {json.dumps(client_req.get('headers') or {}, ensure_ascii=False, indent=2)}",
        "Body:",
        json.dumps(client_req.get("body"), ensure_ascii=False, indent=2)
        if client_req.get("body") is not None
        else (client_req.get("raw_body") or "(空)"),
        "",
        "================================================================================",
        "四、网关返回给客户端的完整响应（未截断）",
        "================================================================================",
        f"Status: {client_resp.get('status_code', '')} | Content-Type: {client_resp.get('media_type', '')}",
        "Raw Body:",
        client_resp.get("raw_body") or "(空)",
        "",
    ])
    return "\n".join(lines)


debug_capture_store = DebugCaptureStore()


def _active_capture_and_attempt() -> tuple[RequestDebugCapture | None, str]:
    log_mod = sys.modules.get("app.utils.logging")
    ctx_report = getattr(log_mod, "_current_request_report", None)
    report = ctx_report.get() if ctx_report is not None else None
    capture = getattr(report, "debug_capture", None) if report is not None else None
    if capture is None:
        return None, ""
    up_mod = sys.modules.get("app.utils.upstream_reporting")
    ctx_attempt = getattr(up_mod, "_current_attempt", None)
    attempt = ctx_attempt.get() if ctx_attempt is not None else None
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


def record_upstream_response_meta(*, status_code=None, headers=None):
    capture, attempt_id = _active_capture_and_attempt()
    if capture is None:
        return
    try:
        capture.record_upstream_response_meta(attempt_id, status_code=status_code, headers=headers)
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
