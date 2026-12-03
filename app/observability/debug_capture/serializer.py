"""调试抓包序列化、文件名校验与无截断流式/非流式载荷组装。"""
from __future__ import annotations

import base64
from dataclasses import asdict, is_dataclass
from enum import Enum
import json
import math
import re

from app.observability.payload_inspector import inspect_payload

_SAFE_REQUEST_ID_RE = re.compile(r"^[A-Za-z0-9_-]{1,64}$")


def is_valid_request_id(request_id: str) -> bool:
    return isinstance(request_id, str) and bool(_SAFE_REQUEST_ID_RE.fullmatch(request_id))


def sanitize_filename_segment(value: str, fallback: str = "unknown") -> str:
    cleaned = re.sub(r"[^A-Za-z0-9._-]+", "_", str(value or "").strip()).strip("._-")
    return cleaned[:48] or fallback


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

    def observe(self, payload, *, stream: bool = False):
        obs = inspect_payload(payload, stream=stream)
        if obs.raw_usage is not None:
            self.usage = obs.raw_usage

        for text, is_thinking, replace in obs.text_ops:
            if is_thinking:
                if replace:
                    if text:
                        self._replace_reasoning(text)
                elif text:
                    self.reasoning_parts.append(text)
            else:
                if replace:
                    if text or not obs.preserve_thinking_if_empty:
                        self._replace_text(text)
                elif text:
                    self.text_parts.append(text)

        if obs.complete_tools:
            if obs.preserve_thinking_if_empty:
                self.tool_calls = list(obs.complete_tools)
            else:
                self.tool_calls.extend(obs.complete_tools)

        for choice_idx, call_idx, call in obs.openai_tool_deltas:
            slot = self._openai_stream_tools.setdefault(
                (choice_idx, call_idx),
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

        for idx, block in obs.anthropic_tool_starts:
            self._anthropic_stream_tools[idx] = {
                "type": "tool_use",
                "id": block.get("id", ""),
                "name": block.get("name", ""),
                "input_raw": "",
                "input": block.get("input"),
            }

        for idx, partial_json in obs.anthropic_tool_deltas:
            if idx in self._anthropic_stream_tools:
                self._anthropic_stream_tools[idx]["input_raw"] += partial_json

        if obs.finish_reason:
            self.finish_reason = obs.finish_reason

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
