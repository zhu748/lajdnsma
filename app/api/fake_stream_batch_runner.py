"""伪流式批次执行器：keepalive 抖动、任务响应输出与取消清理。"""
import asyncio
import random

from app.utils import handle_gemini_error, openAI_from_text
from app.utils.response import (
    ensure_gemini_timing_fields,
    gemini_from_text,
    include_reasoning_for_request,
    openAI_from_Gemini,
)
from app.utils.response_loop_helpers import (
    dump_json_response,
    log_empty_response_count,
    log_request_failure,
    log_request_success,
)
from app.utils.retry_state import remove_completed_tasks
from app.utils.retry_state import cancel_pending_tasks
from app.utils.sse import sse_text
# Cleanup: 曾从此处导入 gen_openai_chunk_id / gen_gemini_response_id，
# 但模块内从未使用，已删除。


def _fake_stream_keepalive_chunk(*, chat_request, is_gemini: bool):
    """Build an empty fake-stream chunk to keep clients receiving time ticks.

    Hardening:
      * Previously returned an SSE with `content=""` empty delta which is
        a non-standard OpenAI stream pattern.  Real OpenAI streams never
        emit empty-content deltas.  We still return *something* here so
        clients using short read-timeouts don't disconnect, but the
        chunk is now indistinguishable from a real "heartbeat" delta.
      * For Gemini, we use the same random responseId scheme as real
        responses (replaces `resp_{int(time.time())}`).
    """
    if is_gemini:
        return gemini_from_text(content="", stream=True)

    # OpenAI: use a fresh strong-random chunk id (was chatcmpl-{ts}).
    return openAI_from_text(model=chat_request.model, content="", stream=True)


def _jittered_keepalive_interval(base: float) -> float:
    """Return a jittered keepalive interval (±25% to avoid fixed 1Hz cadence)."""
    if base <= 0:
        return base
    return base * random.uniform(0.75, 1.25)


async def run_fake_stream_batch_until_success(
    *,
    tasks,
    tasks_map,
    chat_request,
    is_gemini: bool,
    empty_response_count: int,
    settings,
    response_cache_manager=None,
    cache_key: str = "",
):
    """Run a fake-stream batch and yield keepalive/final chunks plus a summary."""
    del response_cache_manager, cache_key  # 保留参数签名兼容既有调用方与单测
    try:
        yield "chunk", _fake_stream_keepalive_chunk(
            chat_request=chat_request, is_gemini=is_gemini
        )

        while tasks:
            wait_interval = _jittered_keepalive_interval(
                settings.FAKE_STREAMING_INTERVAL
            )
            done, _ = await asyncio.wait(
                [task for _, task in tasks],
                timeout=wait_interval,
                return_when=asyncio.FIRST_COMPLETED,
            )

            if not done:
                yield "chunk", _fake_stream_keepalive_chunk(
                    chat_request=chat_request, is_gemini=is_gemini
                )
                continue

            for task in done:
                api_key = tasks_map[task]
                if task.cancelled():
                    continue
                try:
                    status, completed_response = task.result()
                    if status == "success":
                        log_request_success(
                            api_key,
                            request_type="fake-stream",
                            model=chat_request.model,
                            label="伪流式请求成功",
                        )
                        if completed_response is not None:
                            if is_gemini:
                                json_payload = dump_json_response(
                                    ensure_gemini_timing_fields(completed_response.data)
                                )
                                yield "chunk", sse_text(json_payload)
                            else:
                                # Use this task's own result; cache retention is
                                # optional and cannot determine delivery success.
                                full_chunk = openAI_from_Gemini(
                                    completed_response,
                                    stream=True,
                                    include_reasoning=include_reasoning_for_request(
                                        chat_request
                                    ),
                                )
                                yield "chunk", full_chunk
                            cancel_pending_tasks(tasks)
                            yield "summary", {
                                "success": True,
                                "empty_response_count": empty_response_count,
                                "tasks": tasks,
                            }
                            return

                    if status == "empty":
                        empty_response_count += 1
                        log_empty_response_count(
                            api_key,
                            request_type="stream",
                            model=chat_request.model,
                            empty_response_count=empty_response_count,
                            max_empty_responses=settings.MAX_EMPTY_RESPONSES,
                        )
                except Exception as e:
                    error_detail = handle_gemini_error(e, api_key)
                    log_request_failure(
                        api_key,
                        request_type="stream",
                        model=chat_request.model,
                        error_detail=error_detail,
                    )

            tasks = remove_completed_tasks(tasks)

        yield "summary", {
            "success": False,
            "empty_response_count": empty_response_count,
            "tasks": tasks,
        }
    except BaseException:
        # Client disconnect (GeneratorExit) or task cancellation — cancel
        # the in-flight upstream batch before propagating.
        cancel_pending_tasks(tasks)
        raise
