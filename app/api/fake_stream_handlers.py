"""单 key 伪流式任务：复用统一非流式调用路径。"""
from app.api.nonstream_completion import run_single_nonstream_call


async def handle_fake_streaming(
    api_key,
    chat_request,
    contents,
    response_cache_manager,
    system_instruction,
    safety_settings,
    safety_settings_g2,
    cache_key,
):
    return await run_single_nonstream_call(
        chat_request,
        contents,
        system_instruction,
        api_key,
        response_cache_manager,
        safety_settings,
        safety_settings_g2,
        cache_key,
        request_type="fake-stream",
        log_received=True,
    )
