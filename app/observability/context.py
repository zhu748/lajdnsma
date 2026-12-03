"""请求与上游尝试上下文（单一 ContextVar 源，彻底消除 sys.modules.get 循环黑魔法）。"""
from __future__ import annotations

from contextvars import ContextVar
from typing import Any

current_request_report: ContextVar[Any] = ContextVar("request_report", default=None)
current_upstream_attempt: ContextVar[Any] = ContextVar("upstream_attempt", default=None)


def get_current_request_report() -> Any:
    return current_request_report.get()


def get_current_attempt() -> Any:
    return current_upstream_attempt.get()
