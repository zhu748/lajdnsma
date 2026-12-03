"""Vertex 统一伪流式原语：心跳保活任务 + 分块 SSE 回放 + 统一错误帧。

供 Gemini 原生路径（app/vertex/api_helpers.py）与 OpenAI Direct 路径
（app/vertex/routes/openai_direct.py）共享，彻底消除约 400 行重复的
keepalive/分块/SSE 序列化代码，并统一使用 `app.utils.sse`（ensure_ascii=False）。
"""
from __future__ import annotations

import asyncio
import random
import time
from typing import Any, AsyncIterator, Dict, List, Optional

from app.utils.sse import sse_data, sse_done


def build_openai_chunk(
    response_id: str,
    created_ts: int,
    model: str,
    delta: Dict[str, Any],
    *,
    finish_reason: Optional[str] = None,
    usage: Optional[Dict[str, Any]] = None,
    candidate_count: int = 1,
) -> str:
    """构造单条 OpenAI chat.completion.chunk 的 SSE 帧。"""
    payload: Dict[str, Any] = {
        "id": response_id,
        "object": "chat.completion.chunk",
        "created": created_ts,
        "model": model,
        "choices": [
            {
                "index": i,
                "delta": dict(delta),
                "finish_reason": finish_reason,
            }
            for i in range(candidate_count)
        ],
    }
    if usage is not None:
        payload["usage"] = usage
    return sse_data(payload)


def sse_error_and_done(
    error_payload: Dict[str, Any],
) -> tuple[str, str]:
    """返回标准 (error_sse_chunk, done_sse_chunk) 二元组。"""
    return sse_data(error_payload), sse_done()


async def run_task_with_keepalive(
    task: asyncio.Task,
    *,
    response_id: str,
    created_ts: int,
    model: str,
    interval_seconds: float,
) -> AsyncIterator[tuple[str, Any]]:
    """等待后台任务完成；等待期间按带 ±25% 抖动的间隔持续输出空 delta 心跳。

    产出事件协议：
      - ("chunk", sse_str)   → 透传给客户端的心跳帧
      - ("result", raw_val)  → 后台任务正常完成后的结果

    客户端断连（GeneratorExit）或外部取消时，在 finally 中确保后台任务被取消并回收，
    绝不留下孤儿上游请求。
    """
    try:
        if interval_seconds > 0:
            while not task.done():
                yield (
                    "chunk",
                    build_openai_chunk(response_id, created_ts, model, {}),
                )
                await asyncio.sleep(interval_seconds * random.uniform(0.75, 1.25))

        yield ("result", await task)
    finally:
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)


async def replay_as_sse(
    *,
    response_id: str,
    created_ts: Optional[int],
    model: str,
    reasoning_text: str = "",
    content_text: str = "",
    tool_calls: Optional[List[Dict[str, Any]]] = None,
    finish_reason: str = "stop",
    usage: Optional[Dict[str, Any]] = None,
    emit_role_chunk: bool = False,
    tool_calls_before_text: bool = False,
) -> AsyncIterator[str]:
    """将完整上游回复以自然分块节奏回放为标准 OpenAI SSE 帧序列（含 [DONE]）。"""
    ts = created_ts if created_ts is not None else int(time.time())

    if tool_calls and tool_calls_before_text:
        yield build_openai_chunk(
            response_id, ts, model, {"tool_calls": tool_calls}
        )

    if reasoning_text:
        yield build_openai_chunk(
            response_id, ts, model, {"reasoning_content": reasoning_text}
        )
        if content_text:
            await asyncio.sleep(0.05)

    if content_text:
        if emit_role_chunk:
            yield build_openai_chunk(
                response_id, ts, model, {"role": "assistant"}
            )
        chunk_size = max(20, random.randint(24, 96))
        for i in range(0, len(content_text), chunk_size):
            yield build_openai_chunk(
                response_id,
                ts,
                model,
                {"content": content_text[i : i + chunk_size]},
            )
            if i + chunk_size < len(content_text):
                await asyncio.sleep(random.uniform(0.02, 0.15))

    if tool_calls and not tool_calls_before_text:
        yield build_openai_chunk(
            response_id, ts, model, {"tool_calls": tool_calls}
        )

    yield build_openai_chunk(
        response_id,
        ts,
        model,
        {},
        finish_reason=finish_reason,
        usage=usage,
    )
    yield sse_done()
