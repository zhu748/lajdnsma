"""Tests for app.vertex.fake_stream and app.vertex.obfuscation primitives."""
from __future__ import annotations

import asyncio
import json

import pytest


def _parse_sse_json(frame: str) -> dict:
    assert frame.startswith("data: ")
    assert frame.endswith("\n\n")
    return json.loads(frame[len("data: ") :].strip())


def test_build_openai_chunk_and_sse_error_and_done():
    from app.vertex.fake_stream import build_openai_chunk, sse_error_and_done

    chunk = build_openai_chunk(
        "chatcmpl-1",
        1700000000,
        "gemini-2.5-pro",
        {"content": "你好世界"},
        finish_reason="stop",
        usage={"total_tokens": 42},
        candidate_count=2,
    )
    assert "你好世界" in chunk  # ensure_ascii=False preserved
    parsed = _parse_sse_json(chunk)
    assert parsed["id"] == "chatcmpl-1"
    assert len(parsed["choices"]) == 2
    assert parsed["choices"][0]["delta"] == {"content": "你好世界"}
    assert parsed["usage"] == {"total_tokens": 42}

    err_frame, done_frame = sse_error_and_done({"error": {"message": "failed"}})
    assert _parse_sse_json(err_frame)["error"]["message"] == "failed"
    assert done_frame == "data: [DONE]\n\n"


@pytest.mark.asyncio
async def test_replay_as_sse_emits_reasoning_content_tools_and_done(monkeypatch):
    from app.vertex.fake_stream import replay_as_sse

    async def _no_sleep(_):
        return None

    monkeypatch.setattr(asyncio, "sleep", _no_sleep)
    frames = [
        frame
        async for frame in replay_as_sse(
            response_id="chatcmpl-2",
            created_ts=1700000001,
            model="gemini-2.5-flash",
            reasoning_text="plan",
            content_text="hello world",
            tool_calls=[{"id": "call_1", "type": "function"}],
            finish_reason="tool_calls",
            emit_role_chunk=True,
        )
    ]

    assert frames[-1] == "data: [DONE]\n\n"
    payloads = [_parse_sse_json(f) for f in frames[:-1]]
    deltas = [p["choices"][0]["delta"] for p in payloads]
    assert deltas[0] == {"reasoning_content": "plan"}
    assert deltas[1] == {"role": "assistant"}
    assert "".join(d.get("content", "") for d in deltas) == "hello world"
    assert any("tool_calls" in d for d in deltas)
    assert payloads[-1]["choices"][0]["finish_reason"] == "tool_calls"


@pytest.mark.asyncio
async def test_run_task_with_keepalive_cancels_task_on_early_close():
    from app.vertex.fake_stream import run_task_with_keepalive

    cancelled = False

    async def slow_work():
        nonlocal cancelled
        try:
            await asyncio.sleep(10)
            return "done"
        except asyncio.CancelledError:
            cancelled = True
            raise

    task = asyncio.create_task(slow_work())
    await asyncio.sleep(0)
    gen = run_task_with_keepalive(
        task,
        response_id="chatcmpl-3",
        created_ts=1700000002,
        model="gemini-2.5-pro",
        interval_seconds=0.05,
    )
    event, frame = await anext(gen)
    assert event == "chunk"
    assert _parse_sse_json(frame)["choices"][0]["delta"] == {}

    await gen.aclose()
    assert cancelled is True
    assert task.cancelled()


def test_obfuscate_word_and_deobfuscate_text_preserves_code_fences():
    from app.vertex.obfuscation import deobfuscate_text, obfuscate_word

    assert obfuscate_word("a") == "a"
    assert obfuscate_word("hello") == "he♩llo"
    assert deobfuscate_text("he♩llo `♡`world") == "hello world"
    fenced = "前♩文\n```python\nx = 1\n```\n后♩文"
    assert deobfuscate_text(fenced) == "前文\n```python\nx = 1\n```\n后文"
