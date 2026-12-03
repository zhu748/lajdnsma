"""Anthropic SSE 内容块与工具调用状态。"""
from contextlib import aclosing
from typing import Any, AsyncIterator

from app.utils.protocol_common import (
    _gen_anthropic_message_id,
    _iter_chat_stream_events,
    _merge_stream_usage,
    _now_iso_rfc3339,
    _openai_finish_reason_to_claude_stop_reason,
)
from app.utils.sse import sse_event


class _ContentBlockState:
    """统一管理 Anthropic thinking / text 内容块的开启、关闭与重开状态机。"""

    __slots__ = ("started", "stopped", "index", "_content_block")

    def __init__(self, content_block: dict[str, Any]) -> None:
        self.started = False
        self.stopped = False
        self.index: int | None = None
        self._content_block = content_block

    @property
    def is_open(self) -> bool:
        return self.started and not self.stopped

    def ensure_open(self, alloc_index) -> str | None:
        if self.stopped:
            self.started = False
            self.stopped = False
        if self.started:
            return None
        self.started = True
        self.index = alloc_index()
        return sse_event(
            "content_block_start",
            {
                "type": "content_block_start",
                "index": self.index,
                "content_block": dict(self._content_block),
            },
        )

    def stop(self) -> str | None:
        if not self.is_open:
            return None
        self.stopped = True
        return sse_event(
            "content_block_stop",
            {"type": "content_block_stop", "index": self.index},
        )


async def openai_stream_to_claude_stream(
    body_iterator: AsyncIterator[Any],
    model: str,
) -> AsyncIterator[str]:
    message_id = _gen_anthropic_message_id()
    yield sse_event(
        "message_start",
        {
            "type": "message_start",
            "message": {
                "id": message_id,
                "type": "message",
                "role": "assistant",
                "model": model,
                "content": [],
                "stop_reason": None,
                "stop_sequence": None,
                "usage": {"input_tokens": 0, "output_tokens": 0},
            },
        },
    )

    latest_usage = {"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}
    thinking_block = _ContentBlockState({"type": "thinking", "thinking": "", "signature": ""})
    text_block = _ContentBlockState({"type": "text", "text": ""})
    next_content_index = 0
    tool_blocks: dict[int, int] = {}
    chunk_count_since_ping = 0

    def next_index() -> int:
        nonlocal next_content_index
        idx = next_content_index
        next_content_index += 1
        return idx

    def maybe_ping() -> str | None:
        nonlocal chunk_count_since_ping
        chunk_count_since_ping += 1
        if chunk_count_since_ping >= 15:
            chunk_count_since_ping = 0
            return sse_event("ping", {"type": "ping", "timestamp": _now_iso_rfc3339()})
        return None

    async with aclosing(_iter_chat_stream_events(body_iterator)) as events:
        async for parsed in events:
            if parsed.get("error"):
                error = parsed["error"]
                message = (
                    error.get("message", "Upstream service error")
                    if isinstance(error, dict)
                    else str(error)
                )
                yield sse_event(
                    "error",
                    {"type": "error", "error": {"type": "api_error", "message": message}},
                )
                return

            ping = maybe_ping()
            if ping:
                yield ping

            choice = (parsed.get("choices") or [{}])[0]
            delta = choice.get("delta", {})

            reasoning_text = delta.get("reasoning_content")
            if reasoning_text:
                if stop_evt := text_block.stop():
                    yield stop_evt
                if start_evt := thinking_block.ensure_open(next_index):
                    yield start_evt
                yield sse_event(
                    "content_block_delta",
                    {
                        "type": "content_block_delta",
                        "index": thinking_block.index,
                        "delta": {"type": "thinking_delta", "thinking": reasoning_text},
                    },
                )

            extra_content = delta.get("extra_content") or {}
            google_extra = (
                extra_content.get("google", {}) if isinstance(extra_content, dict) else {}
            )
            signature_payload = (
                google_extra.get("thought_signature")
                or google_extra.get("thoughtSignature")
                or ""
                if isinstance(google_extra, dict)
                else ""
            )
            if signature_payload and thinking_block.is_open:
                yield sse_event(
                    "content_block_delta",
                    {
                        "type": "content_block_delta",
                        "index": thinking_block.index,
                        "delta": {"type": "signature_delta", "signature": signature_payload},
                    },
                )

            text = delta.get("content")
            if text:
                if stop_evt := thinking_block.stop():
                    yield stop_evt
                if start_evt := text_block.ensure_open(next_index):
                    yield start_evt
                yield sse_event(
                    "content_block_delta",
                    {
                        "type": "content_block_delta",
                        "index": text_block.index,
                        "delta": {"type": "text_delta", "text": text},
                    },
                )

            for tool_call in delta.get("tool_calls") or []:
                tool_index = tool_call["index"]
                function_data = tool_call["function"]
                content_index = tool_blocks.get(tool_index)
                if content_index is None:
                    for stop_evt in (thinking_block.stop(), text_block.stop()):
                        if stop_evt:
                            yield stop_evt
                    content_index = next_index()
                    tool_blocks[tool_index] = content_index
                    block = {
                        "type": "tool_use",
                        "id": tool_call["id"],
                        "name": function_data["name"],
                        "input": {},
                    }
                    tool_google = (tool_call.get("extra_content") or {}).get("google", {})
                    signature = tool_google.get("thought_signature") or tool_google.get(
                        "thoughtSignature"
                    )
                    if signature:
                        block["thought_signature"] = signature
                    yield sse_event(
                        "content_block_start",
                        {
                            "type": "content_block_start",
                            "index": content_index,
                            "content_block": block,
                        },
                    )
                arguments_delta = function_data.get("arguments")
                if arguments_delta is not None:
                    yield sse_event(
                        "content_block_delta",
                        {
                            "type": "content_block_delta",
                            "index": content_index,
                            "delta": {
                                "type": "input_json_delta",
                                "partial_json": arguments_delta,
                            },
                        },
                    )

            usage = parsed.get("usage", {})
            if usage:
                latest_usage = _merge_stream_usage(latest_usage, usage)

            if not choice.get("finish_reason"):
                continue
            stop_reason = _openai_finish_reason_to_claude_stop_reason(
                choice.get("finish_reason")
            )

            for stop_evt in (text_block.stop(), thinking_block.stop()):
                if stop_evt:
                    yield stop_evt
            for content_index in tool_blocks.values():
                yield sse_event(
                    "content_block_stop",
                    {"type": "content_block_stop", "index": content_index},
                )

            if not text_block.started and not thinking_block.started and not tool_blocks:
                empty_index = next_index()
                yield sse_event(
                    "content_block_start",
                    {
                        "type": "content_block_start",
                        "index": empty_index,
                        "content_block": {"type": "text", "text": ""},
                    },
                )
                yield sse_event(
                    "content_block_stop",
                    {"type": "content_block_stop", "index": empty_index},
                )

            yield sse_event(
                "message_delta",
                {
                    "type": "message_delta",
                    "delta": {"stop_reason": stop_reason, "stop_sequence": None},
                    "usage": {
                        "input_tokens": latest_usage["input_tokens"],
                        "output_tokens": latest_usage["output_tokens"],
                    },
                },
            )
            yield sse_event("message_stop", {"type": "message_stop"})
            return
