"""流式处理层：伪流式与真流式两条重试路径（共享 RetryLoopState）。"""
import asyncio
from fastapi.responses import StreamingResponse

import app.config.settings as settings
from app.api.fake_stream_batch_runner import run_fake_stream_batch_until_success
from app.api.fake_stream_handlers import handle_fake_streaming
from app.api.native_stream_handlers import generate_native_stream_chunks
from app.api.retry_engine import RetryLoopState
from app.models.schemas import ChatCompletionRequest
from app.utils.api_key_selection import select_valid_api_keys
from app.utils.request_format import prepare_request_messages
from app.utils.response_loop_helpers import (
    build_all_keys_failed_response,
    build_keyed_tasks,
    log_all_keys_failed,
)
from app.utils.retry_state import compute_inter_batch_backoff
from app.utils.sse import sse_done


async def generate_fake_stream_response(
    *,
    chat_request,
    key_manager,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
    is_gemini: bool,
    contents,
    system_instruction,
):
    loop = RetryLoopState(
        key_manager=key_manager,
        model=chat_request.model,
        select_request_type="stream",
        empty_log_request_type="fake-stream",
        concurrency_request_type="stream",
        concurrency_label="fake stream batch failed, adjusted concurrency",
        select_keys_fn=select_valid_api_keys,
        backoff_fn=compute_inter_batch_backoff,
    )

    while loop.can_continue():
        valid_keys = await loop.next_batch_keys()
        if not valid_keys:
            break

        tasks, tasks_map = build_keyed_tasks(
            valid_keys,
            request_type="fake-stream",
            model=chat_request.model,
            label="伪流式请求开始",
            task_factory=lambda api_key: asyncio.create_task(
                handle_fake_streaming(
                    api_key,
                    chat_request,
                    contents,
                    response_cache_manager,
                    system_instruction,
                    safety_settings,
                    safety_settings_g2,
                    cache_key,
                )
            ),
        )

        batch_summary = {"success": False, "empty_response_count": loop.empty_response_count}
        async for item_type, payload in run_fake_stream_batch_until_success(
            tasks=tasks,
            tasks_map=tasks_map,
            chat_request=chat_request,
            response_cache_manager=response_cache_manager,
            cache_key=cache_key,
            is_gemini=is_gemini,
            empty_response_count=loop.empty_response_count,
            settings=settings,
        ):
            if item_type == "chunk":
                yield payload
            else:
                batch_summary = payload

        if batch_summary["success"]:
            return

        if loop.record_batch_failure(
            valid_keys, empty_response_count=batch_summary["empty_response_count"]
        ):
            yield loop.build_empty_limit_error(is_gemini=is_gemini, stream=True)
            return

    log_all_keys_failed(request_type="stream", model=chat_request.model, key="ALL")
    yield build_all_keys_failed_response(
        is_gemini=is_gemini, model=chat_request.model, stream=True
    )


async def generate_native_stream_response(
    *,
    chat_request,
    key_manager,
    safety_settings,
    safety_settings_g2,
    is_gemini: bool,
    contents,
    system_instruction,
):
    loop = RetryLoopState(
        key_manager=key_manager,
        model=chat_request.model,
        select_request_type="stream",
        fixed_batch_size=1,
        adjust_concurrency_on_failure=False,
        select_keys_fn=select_valid_api_keys,
        backoff_fn=compute_inter_batch_backoff,
    )

    while loop.can_continue():
        valid_keys = await loop.next_batch_keys()
        if not valid_keys:
            break

        api_key = valid_keys[0]
        stream_summary = {"success": False, "empty": False, "token": 0}
        async for item_type, payload in generate_native_stream_chunks(
            api_key=api_key,
            chat_request=chat_request,
            contents=contents,
            system_instruction=system_instruction,
            safety_settings=safety_settings,
            safety_settings_g2=safety_settings_g2,
            is_gemini=is_gemini,
            settings=settings,
        ):
            if item_type == "chunk":
                yield payload
            else:
                stream_summary = payload

        next_empty = loop.empty_response_count + (1 if stream_summary["empty"] else 0)
        if stream_summary["success"] or stream_summary.get("failed_after_output"):
            return

        if loop.record_batch_failure(valid_keys, empty_response_count=next_empty):
            yield loop.build_empty_limit_error(is_gemini=is_gemini, stream=True)
            return

    log_all_keys_failed(request_type="stream", model=chat_request.model, key="ALL")
    yield build_all_keys_failed_response(
        is_gemini=is_gemini, model=chat_request.model, stream=True
    )


async def stream_response_generator(
    chat_request,
    key_manager,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
    *,
    prepared_messages=None,
):
    is_gemini, contents, system_instruction = (
        prepared_messages
        if prepared_messages is not None
        else prepare_request_messages(chat_request)
    )
    if settings.FAKE_STREAMING:
        stream_iter = generate_fake_stream_response(
            chat_request=chat_request,
            key_manager=key_manager,
            response_cache_manager=response_cache_manager,
            safety_settings=safety_settings,
            safety_settings_g2=safety_settings_g2,
            cache_key=cache_key,
            is_gemini=is_gemini,
            contents=contents,
            system_instruction=system_instruction,
        )
    else:
        stream_iter = generate_native_stream_response(
            chat_request=chat_request,
            key_manager=key_manager,
            safety_settings=safety_settings,
            safety_settings_g2=safety_settings_g2,
            is_gemini=is_gemini,
            contents=contents,
            system_instruction=system_instruction,
        )

    async for chunk in stream_iter:
        yield chunk
    if not is_gemini:
        yield sse_done()


async def process_stream_request(
    chat_request: ChatCompletionRequest,
    key_manager,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
) -> StreamingResponse:
    """处理流式 API 请求（在打开 SSE 流前完成一次消息校验与转换）。"""
    prepared_messages = prepare_request_messages(chat_request)
    return StreamingResponse(
        stream_response_generator(
            chat_request,
            key_manager,
            response_cache_manager,
            safety_settings,
            safety_settings_g2,
            cache_key,
            prepared_messages=prepared_messages,
        ),
        media_type="text/event-stream",
    )
