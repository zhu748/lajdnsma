"""流式处理层：伪流式与真流式两套重试批次循环。"""
import asyncio
from fastapi.responses import StreamingResponse

import app.config.settings as settings
from app.api.fake_stream_batch_runner import run_fake_stream_batch_until_success
from app.api.fake_stream_handlers import handle_fake_streaming
from app.api.native_stream_handlers import generate_native_stream_chunks
from app.models.schemas import ChatCompletionRequest
from app.utils.api_key_selection import effective_max_retries, select_valid_api_keys
from app.utils.error_handling import should_retry_same_key
from app.utils.empty_response import (
    build_empty_limit_response,
    log_empty_response_limit,
)
from app.utils.request_format import prepare_request_messages
from app.utils.response_loop_helpers import (
    build_all_keys_failed_response,
    build_keyed_tasks,
    log_all_keys_failed,
    log_concurrency_increase,
)
from app.utils.retry_state import (
    compute_inter_batch_backoff,
    elevate_pvp_backoff,
    increase_concurrency,
    decrease_concurrency,
    next_batch_size,
    reached_empty_response_limit,
    should_continue_retry,
)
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
    current_concurrent = settings.CONCURRENT_REQUESTS
    # Round 8（PVP）：钉住 key 时用专用重试预算 PVP_MAX_RETRIES 替代
    # 全局 MAX_RETRY_NUM（防无限重试的安全阀，语义见 nonstream 侧注释）。
    max_retry_num = effective_max_retries()
    current_try_num = 0
    empty_response_count = 0
    # Round 4: 已失败批次计数，用于批间 full-jitter 退避（防重试风暴）
    failed_batches = 0
    # Round 7（key 亲和重试）：上一批非配额耗尽失败的 key 优先重用
    # （"只有配额耗尽才换 key"）。
    preferred_keys = None

    while should_continue_retry(
        current_try_num, max_retry_num, empty_response_count, settings.MAX_EMPTY_RESPONSES
    ):
        # 批间退避：仅在已经失败过至少一批、且循环还会继续时才等待。
        # 对 SSE 流来说 cap 8s 的静默完全可接受（假流式本身每秒都在发
        # keepalive chunk，此处退避发生在批次之间，客户端已有数据流）。
        # PVP 模式下若钉住 key 处于上游 429 冷却窗口，会在同一安全
        # 上限内抬高等待（见 elevate_pvp_backoff）。
        if failed_batches:
            await asyncio.sleep(
                await elevate_pvp_backoff(compute_inter_batch_backoff(failed_batches))
            )

        batch_num = next_batch_size(current_try_num, max_retry_num, current_concurrent)
        valid_keys = await select_valid_api_keys(
            key_manager=key_manager,
            batch_num=batch_num,
            request_type="stream",
            model=chat_request.model,
            preferred_keys=preferred_keys,
        )
        if not valid_keys:
            break

        current_try_num += len(valid_keys)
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

        batch_summary = {"success": False, "empty_response_count": empty_response_count}
        async for item_type, payload in run_fake_stream_batch_until_success(
            tasks=tasks,
            tasks_map=tasks_map,
            chat_request=chat_request,
            response_cache_manager=response_cache_manager,
            cache_key=cache_key,
            is_gemini=is_gemini,
            empty_response_count=empty_response_count,
            settings=settings,
        ):
            if item_type == "chunk":
                yield payload
            else:
                batch_summary = payload

        empty_response_count = batch_summary["empty_response_count"]
        if batch_summary["success"]:
            return

        # 批次失败：计数 +1，下一轮循环顶部会先退避
        failed_batches += 1

        # Round 7（key 亲和重试）：非配额耗尽（500/503/网络错误/空
        # 响应）失败的 key 下一批继续用原 key，不轮换。
        preferred_keys = (
            [k for k in valid_keys if should_retry_same_key(k)] or None
        )

        if reached_empty_response_limit(empty_response_count, settings.MAX_EMPTY_RESPONSES):
            log_empty_response_limit(
                empty_response_count,
                settings.MAX_EMPTY_RESPONSES,
                "fake-stream",
                chat_request.model,
            )
            yield build_empty_limit_response(
                is_gemini=is_gemini, model=chat_request.model, stream=True
            )
            return

        # Hardening: previously this called increase_concurrency on failure,
        # which from the upstream provider's perspective looks exactly like a
        # request-rate doubling DDoS pattern.  We now do the opposite: reduce
        # concurrency on failure to let upstream recover.  The old "increase"
        # path is preserved only for the explicit opt-in case
        # INCREASE_CONCURRENT_ON_FAILURE > 0.
        if settings.INCREASE_CONCURRENT_ON_FAILURE > 0:
            current_concurrent = increase_concurrency(
                current_concurrent,
                settings.INCREASE_CONCURRENT_ON_FAILURE,
                settings.MAX_CONCURRENT_REQUESTS,
            )
        else:
            current_concurrent = decrease_concurrency(current_concurrent, 1)
        log_concurrency_increase(
            request_type="stream",
            model=chat_request.model,
            current_concurrent=current_concurrent,
            label="fake stream batch failed, adjusted concurrency",
        )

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
    # Round 8（PVP）：重试预算与假流式循环同策略
    max_retry_num = effective_max_retries()
    current_try_num = 0
    empty_response_count = 0
    # Round 4: 批间退避计数（与非流式同策略；真流式每批只打 1 个 key，
    # 连环切换 key 的间隔同样不能为零，否则单请求也能形成密集脉冲）
    failed_batches = 0
    # Round 7（key 亲和重试）：上一批非配额耗尽失败的 key 优先重用
    preferred_keys = None

    while should_continue_retry(
        current_try_num, max_retry_num, empty_response_count, settings.MAX_EMPTY_RESPONSES
    ):
        if failed_batches:
            await asyncio.sleep(
                await elevate_pvp_backoff(compute_inter_batch_backoff(failed_batches))
            )

        valid_keys = await select_valid_api_keys(
            key_manager=key_manager,
            batch_num=1,
            request_type="stream",
            model=chat_request.model,
            preferred_keys=preferred_keys,
        )
        if not valid_keys:
            break

        current_try_num += 1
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

        if stream_summary["empty"]:
            empty_response_count += 1

        if stream_summary["success"] or stream_summary.get("failed_after_output"):
            return

        # 批次失败：计数 +1，下一轮循环顶部会先退避
        failed_batches += 1

        # Round 7（key 亲和重试）：非配额耗尽失败的 key 继续
        # 用原 key 重试，不轮换。
        preferred_keys = (
            [k for k in valid_keys if should_retry_same_key(k)] or None
        )

        if reached_empty_response_limit(empty_response_count, settings.MAX_EMPTY_RESPONSES):
            log_empty_response_limit(
                empty_response_count,
                settings.MAX_EMPTY_RESPONSES,
                "stream",
                chat_request.model,
            )
            yield build_empty_limit_response(
                is_gemini=is_gemini, model=chat_request.model, stream=True
            )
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
        async for chunk in generate_fake_stream_response(
            chat_request=chat_request,
            key_manager=key_manager,
            response_cache_manager=response_cache_manager,
            safety_settings=safety_settings,
            safety_settings_g2=safety_settings_g2,
            cache_key=cache_key,
            is_gemini=is_gemini,
            contents=contents,
            system_instruction=system_instruction,
        ):
            yield chunk
        if not is_gemini:
            yield sse_done()
        return

    async for chunk in generate_native_stream_response(
        chat_request=chat_request,
        key_manager=key_manager,
        safety_settings=safety_settings,
        safety_settings_g2=safety_settings_g2,
        is_gemini=is_gemini,
        contents=contents,
        system_instruction=system_instruction,
    ):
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
