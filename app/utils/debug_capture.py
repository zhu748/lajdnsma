"""Compatibility re-export for app.observability.debug_capture."""
from app.observability.debug_capture import (  # noqa: F401
    DebugCaptureStore,
    RequestDebugCapture,
    _META_KEYS,
    _PayloadAssembler,
    _assemble_payload,
    _assemble_sse_text,
    debug_capture_store,
    format_record_as_txt,
    get_capture_dir,
    is_debug_mode_enabled,
    is_valid_request_id,
    record_http_response_error,
    record_http_response_meta,
    record_upstream_error,
    record_upstream_request,
    record_upstream_response_body,
    sanitize_filename_segment,
    set_store_provider,
    to_jsonable,
)
from app.observability.redaction import (  # noqa: F401
    SENSITIVE_HEADERS,
    SENSITIVE_QUERY_KEYS,
    sanitize_headers,
    sanitize_url,
)

from app.observability.debug_capture.store import set_capture_dir_provider

# 绑定词法闭包，使测试对本模块 debug_capture_store / get_capture_dir 的 monkeypatch 实时可见。
set_store_provider(lambda: debug_capture_store)
set_capture_dir_provider(lambda: get_capture_dir())

__all__ = [
    "DebugCaptureStore",
    "RequestDebugCapture",
    "SENSITIVE_HEADERS",
    "SENSITIVE_QUERY_KEYS",
    "debug_capture_store",
    "format_record_as_txt",
    "get_capture_dir",
    "is_debug_mode_enabled",
    "is_valid_request_id",
    "record_http_response_error",
    "record_http_response_meta",
    "record_upstream_error",
    "record_upstream_request",
    "record_upstream_response_body",
    "sanitize_filename_segment",
    "sanitize_headers",
    "sanitize_url",
    "to_jsonable",
]
