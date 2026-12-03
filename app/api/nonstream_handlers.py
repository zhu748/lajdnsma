"""非流式处理层：重试批次循环与 keepalive 流式包装两条路径。"""
import asyncio

from fastapi.responses import StreamingResponse

import app.config.settings as settings
from app.api.nonstream_batch_runner import run_nonstream_batch_until_success
from app.api.nonstream_completion import (
    build_nonstream_task,
    process_nonstream_request,
)
from app.api.retry_engine import RetryLoopState
from app.utils.api_key_selection import effective_max_retries, select_valid_api_keys
from app.utils.logging import log
from app.utils.request_format import prepare_request_messages
from app.utils.response_loop_helpers import (
    build_all_keys_failed_response,
    build_keyed_tasks,
    dump_json_response,
    log_all_keys_failed,
)
from app.utils.retry_state import cancel_pending_tasks, compute_inter_batch_backoff


def _build_nonstream_tasks(
    valid_keys,
    *,
    chat_request,
    contents,
    system_instruction,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
    task_builder=None,
):
    builder = task_builder or (
        lambda api_key: build_nonstream_task(
            chat_request,
            contents,
            system_instruction,
            api_key,
            response_cache_manager,
            safety_settings,
            safety_settings_g2,
            cache_key,
        )
    )
    return build_keyed_tasks(
        valid_keys,
        request_type="non-stream",
        model=chat_request.model,
        label="非流式请求开始",
        task_factory=builder,
    )


async def process_request(
    chat_request,
    key_manager,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
):
    is_gemini, contents, system_instruction = prepare_request_messages(chat_request)
    loop = RetryLoopState(
        key_manager=key_manager,
        model=chat_request.model,
        select_request_type="non-stream",
        select_keys_fn=select_valid_api_keys,
        backoff_fn=compute_inter_batch_backoff,
        max_retries_fn=effective_max_retries,
    )

    while loop.can_continue():
        valid_keys = await loop.next_batch_keys()
        if not valid_keys:
            break

        tasks, tasks_map = _build_nonstream_tasks(
            valid_keys,
            chat_request=chat_request,
            contents=contents,
            system_instruction=system_instruction,
            response_cache_manager=response_cache_manager,
            safety_settings=safety_settings,
            safety_settings_g2=safety_settings_g2,
            cache_key=cache_key,
        )
        batch_result = await run_nonstream_batch_until_success(
            tasks=tasks,
            tasks_map=tasks_map,
            chat_request=chat_request,
            response_cache_manager=response_cache_manager,
            cache_key=cache_key,
            is_gemini=is_gemini,
            empty_response_count=loop.empty_response_count,
        )
        if batch_result["status"] == "success":
            return batch_result["response"]

        if loop.record_batch_failure(
            valid_keys, empty_response_count=batch_result["empty_response_count"]
        ):
            return loop.build_empty_limit_error(is_gemini=is_gemini, stream=False)

    log_all_keys_failed(request_type="switch_key", model=chat_request.model)
    return build_all_keys_failed_response(
        is_gemini=is_gemini, model=chat_request.model, stream=False
    )


async def process_nonstream_with_keepalive_stream(
    chat_request,
    key_manager,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
    is_gemini: bool,
):
    # 在打开流式响应前校验消息格式，保证非法消息返回 HTTP 400 而非 200 流内异常。
    _, contents, system_instruction = prepare_request_messages(chat_request)

    async def keepalive_stream_generator():
        tasks = []
        try:
            loop = RetryLoopState(
                key_manager=key_manager,
                model=chat_request.model,
                select_request_type="non-stream",
                select_keys_fn=select_valid_api_keys,
                backoff_fn=compute_inter_batch_backoff,
                max_retries_fn=effective_max_retries,
            )

            while loop.can_continue():
                valid_keys = await loop.next_batch_keys()
                if not valid_keys:
                    break

                tasks, tasks_map = _build_nonstream_tasks(
                    valid_keys,
                    chat_request=chat_request,
                    contents=contents,
                    system_instruction=system_instruction,
                    response_cache_manager=response_cache_manager,
                    safety_settings=safety_settings,
                    safety_settings_g2=safety_settings_g2,
                    cache_key=cache_key,
                    task_builder=lambda api_key: asyncio.create_task(
                        process_nonstream_request(
                            chat_request,
                            contents,
                            system_instruction,
                            api_key,
                            response_cache_manager,
                            safety_settings,
                            safety_settings_g2,
                            cache_key,
                        )
                    ),
                )

                while True:
                    batch_result = await run_nonstream_batch_until_success(
                        tasks=tasks,
                        tasks_map=tasks_map,
                        chat_request=chat_request,
                        response_cache_manager=response_cache_manager,
                        cache_key=cache_key,
                        is_gemini=is_gemini,
                        empty_response_count=loop.empty_response_count,
                        wait_timeout=settings.NONSTREAM_KEEPALIVE_INTERVAL,
                        serialize_json=True,
                    )
                    loop.empty_response_count = batch_result["empty_response_count"]
                    if batch_result["status"] != "pending":
                        break
                    yield "\n"
                    tasks = batch_result["tasks"]

                if batch_result["status"] == "success":
                    yield batch_result["response"]
                    return

                if loop.record_batch_failure(
                    valid_keys, empty_response_count=batch_result["empty_response_count"]
                ):
                    error_response = loop.build_empty_limit_error(
                        is_gemini=is_gemini, stream=False
                    )
                    yield dump_json_response(error_response)
                    return

            log_all_keys_failed(request_type="switch_key", model=chat_request.model)
            error_response = build_all_keys_failed_response(
                is_gemini=is_gemini, model=chat_request.model, stream=False
            )
            yield dump_json_response(error_response)

        except Exception as e:
            log(
                "error",
                f"非流式保活响应处理失败：{str(e)}",
                extra={"request_type": "non-stream", "keepalive": True},
            )
            raise
        finally:
            # 客户端可能恰好在 yield 保活字节时断开，尚未返回批次等待器；
            # GeneratorExit 也必须取消仍在运行的上游任务。
            cancel_pending_tasks(tasks)

    return StreamingResponse(
        keepalive_stream_generator(), media_type="application/json"
    )
