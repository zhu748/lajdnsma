"""单 key 非流式 / 伪流式上游调用（RPM 发射计数 / 取消传播 / 统一收尾）。"""
import asyncio

from app.models.schemas import ChatCompletionRequest
from app.observability.redaction import format_key_id
from app.services import GeminiClient
from app.utils.error_handling import handle_gemini_error
from app.utils.gemini_response_processing import (
    finalize_gemini_response,
    select_safety_settings,
)
from app.utils.logging import log
from app.utils.stats import record_outbound_attempt


async def run_single_nonstream_call(
    chat_request: ChatCompletionRequest,
    contents,
    system_instruction,
    current_api_key: str,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
    *,
    request_type: str = "non-stream",
    log_received: bool = False,
):
    """执行一次非流式上游请求（普通非流式与伪流式共享路径）。

    直接 await 上游调用，客户端断连或并发批次竞速取消时 `CancelledError`
    天然向下传播并中止上游 HTTP 请求，不再额外包裹自相矛盾的 shield 任务。
    """
    try:
        record_outbound_attempt(current_api_key, chat_request.model)
    except Exception:
        pass
    gemini_client = GeminiClient(current_api_key)

    try:
        response_content = await gemini_client.complete_chat(
            chat_request,
            contents,
            select_safety_settings(
                chat_request.model, safety_settings, safety_settings_g2
            ),
            system_instruction,
        )
        if log_received:
            log(
                "info",
                "伪流式上游响应已收到，正在保存缓存",
                extra={
                    "key": format_key_id(current_api_key),
                    "request_type": request_type,
                    "model": chat_request.model,
                },
            )
        return await finalize_gemini_response(
            response_content,
            api_key=current_api_key,
            request_type=request_type,
            model=chat_request.model,
            response_cache_manager=response_cache_manager,
            cache_key=cache_key,
        )
    except Exception as e:
        handle_gemini_error(e, current_api_key)
        return "error", None


async def process_nonstream_request(
    chat_request: ChatCompletionRequest,
    contents,
    system_instruction,
    current_api_key: str,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key: str,
):
    return await run_single_nonstream_call(
        chat_request,
        contents,
        system_instruction,
        current_api_key,
        response_cache_manager,
        safety_settings,
        safety_settings_g2,
        cache_key,
        request_type="non-stream",
    )


# 兼容别名：历史上 keepalive 包装层曾单独区分是否加 shield，现已统一。
process_nonstream_request_with_keepalive = process_nonstream_request


def build_nonstream_task(
    chat_request,
    contents,
    system_instruction,
    api_key,
    response_cache_manager,
    safety_settings,
    safety_settings_g2,
    cache_key,
):
    return asyncio.create_task(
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
    )
