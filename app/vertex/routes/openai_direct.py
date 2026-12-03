"""Vertex OpenAI Direct 路径的实现（从 routes/chat_api.py 拆出）。

包含该路径的完整链路：
1. AsyncOpenAI 客户端缓存（按 endpoint/token/headers 键控，防 FD 泄漏）
2. Google REST 请求头与最终出站头清理
3. 真/伪流式与非流式三种调用形态（伪流式复用 app.vertex.fake_stream 原语）
4. extra_content.google.thought → reasoning_content 提取

对外主入口：handle_openai_direct_request() 与 close_cached_openai_clients()。
"""
import asyncio
import time
from typing import Any, Dict

import openai
from fastapi.responses import JSONResponse, StreamingResponse

from app.config import settings
from app.config.safety import get_safety_settings
from app.utils.http_client import UPSTREAM_TIMEOUT, build_async_client
from app.utils.logging import vertex_log
from app.utils.sse import sse_data, sse_done
from app.utils.stealth import build_openai_compat_headers, gen_openai_chunk_id
from app.utils.upstream_reporting import tracked_sdk_call
from app.vertex import client_pool
import app.vertex.config as app_config
from app.vertex.api_helpers import create_openai_error_response
from app.vertex.credentials_manager import _refresh_auth
from app.vertex.fake_stream import (
    replay_as_sse,
    run_task_with_keepalive,
    sse_error_and_done,
)
from app.vertex.models import OpenAIRequest


async def _close_client_quietly(client):
    try:
        await client.close()
    except Exception:
        vertex_log("warning", "关闭 OpenAI 客户端失败")


async def _get_cached_openai_client(base_url, gcp_token, stealth_headers):
    key = ("openai", base_url, gcp_token, tuple(sorted(stealth_headers.items())))
    return client_pool.get_client(
        key,
        lambda: openai.AsyncOpenAI(
            base_url=base_url,
            api_key=gcp_token,
            default_headers=stealth_headers,
            http_client=build_async_client(
                event_hooks={"request": [_prepare_google_request]}
            ),
            timeout=UPSTREAM_TIMEOUT,
            max_retries=0,
        ),
        closer=_close_client_quietly,
    )


async def _prepare_google_request(request):
    """Remove SDK telemetry after all SDK merges, just before HTTP transport."""
    for name in list(request.headers):
        if name.startswith("x-stainless-") or name in {
            "openai-organization",
            "openai-project",
        }:
            del request.headers[name]


async def close_cached_openai_clients():
    await client_pool.shutdown("openai")


# ---------------------------------------------------------------------------
# extra_content.google.thought 提取（真流 / 非流两个形态）
# ---------------------------------------------------------------------------


def _strip_openai_extra_content(delta: dict) -> None:
    """原位处理流式 chunk delta 中的 extra_content.google.thought 标记。"""
    extra_content = delta.get("extra_content")
    if not isinstance(extra_content, dict):
        return
    google_content = extra_content.get("google")
    if not isinstance(google_content, dict):
        return
    if google_content.get("thought") is True:
        reasoning_text = delta.get("content")
        if reasoning_text is not None:
            delta["reasoning_content"] = reasoning_text
        delta.pop("content", None)
    delta.pop("extra_content", None)


def _extract_reasoning_from_message(message_dict: dict) -> None:
    """原位处理非流式响应 message 中的 extra_content（thought → reasoning）。"""
    extra_content = message_dict.get("extra_content", {})
    google_content = extra_content.get("google", {})
    if google_content and google_content.get("thought") is True:
        message_dict["reasoning_content"] = message_dict.get("content", "")
        message_dict["content"] = ""
    message_dict.pop("extra_content", None)


# ---------------------------------------------------------------------------
# 真流式：SSE 透传
# ---------------------------------------------------------------------------


async def openai_true_stream_generator(
    openai_client: openai.AsyncOpenAI,
    openai_params: Dict[str, Any],
    openai_extra_body: Dict[str, Any],
    model_name: str,
):
    """OpenAI Direct 真流式：透传上游 SSE chunk 并剥离 extra_content。"""
    stream_response = None
    finished = set()
    try:
        openai_params_for_true_stream = {
            **openai_params,
            "stream": True,
            "stream_options": {
                **(openai_params.get("stream_options") or {}),
                "include_usage": True,
            },
        }
        stream_response = await tracked_sdk_call(
            openai_client.chat.completions.create,
            **openai_params_for_true_stream,
            extra_body=openai_extra_body,
            extra_headers={"Accept": "text/event-stream"},
        )
        async for chunk in stream_response:
            try:
                chunk_as_dict = chunk.model_dump(exclude_unset=True, exclude_none=True)
                for choice in chunk_as_dict.get("choices") or []:
                    if choice.get("finish_reason"):
                        finished.add(choice.get("index", 0))
                    delta = choice.get("delta")
                    if isinstance(delta, dict):
                        _strip_openai_extra_content(delta)
                yield sse_data(chunk_as_dict)
            except Exception as chunk_err:
                vertex_log(
                    "error",
                    f"处理模型 {model_name} 的流式响应失败：{str(chunk_err)[:1024]}",
                )
                err_resp = create_openai_error_response(
                    500, "Upstream service error during streaming.", "server_error"
                )
                for err_chunk in sse_error_and_done(err_resp):
                    yield err_chunk
                return

        if len(finished) < (openai_params.get("n") or 1):
            raise ValueError("Upstream stream ended without all finish reasons")
        yield sse_done()
    except Exception as stream_error:
        vertex_log(
            "error",
            f"模型 {model_name} 的 OpenAI 流式调用失败：{str(stream_error)[:1024]}",
        )
        err_resp = create_openai_error_response(
            500, "Upstream service error during streaming.", "server_error"
        )
        for err_chunk in sse_error_and_done(err_resp):
            yield err_chunk
    finally:
        if stream_response is not None:
            close = getattr(stream_response, "aclose", None) or getattr(
                stream_response, "close", None
            )
            if close is not None:
                await close()


# ---------------------------------------------------------------------------
# 伪流式：非流式调用 + SSE 模拟
# ---------------------------------------------------------------------------


def _serialize_openai_tool_calls(tool_calls) -> list[dict]:
    calls = [
        call.model_dump(exclude_none=True) if hasattr(call, "model_dump") else dict(call)
        for call in tool_calls
    ]
    for index, call in enumerate(calls):
        call["index"] = index
    return calls


async def _openai_fake_stream_engine(
    api_call_task_creator,
    extract_text_from_response_func,
    is_valid_response_func,
    response_id,
    sse_model_name,
    keep_alive_interval_seconds=0,
    is_auto_attempt=False,
    reasoning_text_to_yield="",
    actual_content_text_to_yield="",
    created_ts=None,
):
    """OpenAI Direct 伪流式引擎（基于 app.vertex.fake_stream 共享原语）。"""
    del keep_alive_interval_seconds  # 保留参数签名兼容既有单测；心跳由外层生成器负责
    try:
        api_response = await api_call_task_creator()
        if not is_valid_response_func(api_response):
            vertex_log("error", f"模型 {sse_model_name} 的上游响应结构无效")
            err_resp = create_openai_error_response(
                500, "Upstream service error during streaming.", "server_error"
            )
            for err_chunk in sse_error_and_done(err_resp):
                yield err_chunk
            return

        ts = created_ts if created_ts is not None else int(time.time())
        choices = getattr(api_response, "choices", None) or []
        finish_reason = (
            getattr(choices[0], "finish_reason", None) if choices else None
        ) or "stop"
        message = getattr(choices[0], "message", None) if choices else None
        raw_tool_calls = getattr(message, "tool_calls", None) or []
        tool_calls = _serialize_openai_tool_calls(raw_tool_calls) if raw_tool_calls else None

        if reasoning_text_to_yield or actual_content_text_to_yield:
            full_text = actual_content_text_to_yield or ""
        else:
            full_text = extract_text_from_response_func(api_response) or ""

        raw_usage = getattr(api_response, "usage", None)
        usage = (
            raw_usage.model_dump(exclude_none=True)
            if hasattr(raw_usage, "model_dump")
            else raw_usage
        )

        async for chunk in replay_as_sse(
            response_id=response_id,
            created_ts=ts,
            model=sse_model_name,
            reasoning_text=reasoning_text_to_yield or "",
            content_text=full_text,
            tool_calls=tool_calls,
            finish_reason=finish_reason,
            usage=usage,
            emit_role_chunk=bool(full_text),
            tool_calls_before_text=True,
        ):
            yield chunk

    except Exception as e:
        vertex_log(
            "error",
            f"OpenAI 伪流式引擎出错，模型={sse_model_name}，错误={type(e).__name__}: {e}",
        )
        if not is_auto_attempt:
            err_resp = create_openai_error_response(
                500, "Upstream service error during streaming.", "server_error"
            )
            for err_chunk in sse_error_and_done(err_resp):
                yield err_chunk


async def openai_fake_stream_generator(
    openai_client: openai.AsyncOpenAI,
    openai_params: Dict[str, Any],
    openai_extra_body: Dict[str, Any],
    request_obj: OpenAIRequest,
    is_auto_attempt: bool,
    gcp_credentials: Any = None,
    gcp_project_id: str = "",
    gcp_location: str = "",
    base_model_id_for_tokenizer: str = "",
):
    """OpenAI Direct 伪流式：后台非流式调用 + keepalive 心跳 + 分块回放。"""
    del gcp_credentials, gcp_project_id, gcp_location, base_model_id_for_tokenizer
    api_model_name = openai_params.get("model", "unknown-openai-model")
    vertex_log(
        "info",
        f"准备 OpenAI 伪流式请求：请求模型={request_obj.model}，上游模型={api_model_name}",
    )
    response_id = gen_openai_chunk_id()
    created_ts = int(time.time())

    async def _openai_api_call_wrapper():
        params_for_non_stream = {**openai_params, "stream": False}
        raw_response = await tracked_sdk_call(
            openai_client.chat.completions.create,
            **params_for_non_stream,
            extra_body=openai_extra_body,
            extra_headers={"Accept": "application/json"},
        )
        full_content = ""
        reasoning_text = ""
        if raw_response.choices and raw_response.choices[0].message:
            message = raw_response.choices[0].message
            extra = getattr(message, "extra_content", None) or {}
            google_content = extra.get("google", {}) if isinstance(extra, dict) else {}
            if isinstance(google_content, dict) and google_content.get("thought") is True:
                reasoning_text = message.content or ""
            else:
                full_content = message.content or ""
        return raw_response, reasoning_text, full_content

    task = asyncio.create_task(_openai_api_call_wrapper())
    try:
        call_result = None
        async for event_type, payload in run_task_with_keepalive(
            task,
            response_id=response_id,
            created_ts=created_ts,
            model=request_obj.model,
            interval_seconds=app_config.FAKE_STREAMING_INTERVAL_SECONDS,
        ):
            if event_type == "chunk":
                yield payload
            else:
                call_result = payload

        full_api_response, separated_reasoning, separated_content = call_result

        def _extract_openai_full_text(response: Any) -> str:
            if (
                response.choices
                and response.choices[0].message
                and response.choices[0].message.content is not None
            ):
                return response.choices[0].message.content
            return ""

        def _is_openai_response_valid(response: Any) -> bool:
            return bool(response.choices and response.choices[0].message is not None)

        async for chunk in _openai_fake_stream_engine(
            api_call_task_creator=lambda: asyncio.create_task(
                asyncio.sleep(0, result=full_api_response)
            ),
            extract_text_from_response_func=_extract_openai_full_text,
            is_valid_response_func=_is_openai_response_valid,
            response_id=response_id,
            created_ts=created_ts,
            sse_model_name=request_obj.model,
            is_auto_attempt=is_auto_attempt,
            reasoning_text_to_yield=separated_reasoning,
            actual_content_text_to_yield=separated_content,
        ):
            yield chunk

    except Exception as e_outer:
        vertex_log(
            "error",
            f"OpenAI 伪流式响应处理失败：{type(e_outer).__name__}: {e_outer}",
        )
        if not is_auto_attempt:
            err_resp = create_openai_error_response(
                500, "Upstream service error during streaming.", "server_error"
            )
            for err_chunk in sse_error_and_done(err_resp):
                yield err_chunk


# ---------------------------------------------------------------------------
# 编排主入口
# ---------------------------------------------------------------------------

OPENAI_DIRECT_LOCATION = "global"


def _build_openai_direct_headers(gcp_token: str, is_stream: bool) -> Dict[str, str]:
    """Build the shared Google REST profile; SDK-added headers are removed later."""
    return build_openai_compat_headers(gcp_token, streaming=is_stream)


async def handle_openai_direct_request(
    request: OpenAIRequest,
    credential_manager_instance,
    base_model_name: str,
):
    """OpenAI Direct 路径的编排主入口（由 chat_completions 调用）。"""
    vertex_log("info", f"模型 {request.model} 使用 OpenAI 直连路径")
    rotated_credentials, rotated_project_id = (
        credential_manager_instance.get_random_credentials()
    )

    if not rotated_credentials or not rotated_project_id:
        error_msg = "OpenAI 直连模式需要 GCP 凭证，但当前没有已加载的可用凭证"
        vertex_log("error", f"请求处理失败：{error_msg}")
        return JSONResponse(
            status_code=500,
            content=create_openai_error_response(500, error_msg, "server_error"),
        )

    vertex_log("info", f"OpenAI 直连使用项目 {rotated_project_id} 的凭证")
    gcp_token = await asyncio.to_thread(_refresh_auth, rotated_credentials)

    if not gcp_token:
        error_msg = f"无法为 OpenAI 客户端获取有效 GCP 令牌，项目={rotated_project_id}"
        vertex_log("error", f"请求处理失败：{error_msg}")
        return JSONResponse(
            status_code=500,
            content=create_openai_error_response(500, error_msg, "server_error"),
        )

    vertex_ai_openai_endpoint_url = (
        f"https://aiplatform.googleapis.com/v1beta1/"
        f"projects/{rotated_project_id}/locations/{OPENAI_DIRECT_LOCATION}/endpoints/openapi"
    )
    underlying_model_id = f"google/{base_model_name}"

    stealth_headers = _build_openai_direct_headers(gcp_token, False)
    quota_project = getattr(rotated_credentials, "quota_project_id", None)
    if quota_project:
        stealth_headers["x-goog-user-project"] = quota_project
    openai_client = await _get_cached_openai_client(
        vertex_ai_openai_endpoint_url, gcp_token, stealth_headers
    )

    openai_safety_settings = get_safety_settings()
    openai_params = {
        "model": underlying_model_id,
        "messages": [msg.model_dump(exclude_unset=True) for msg in request.messages],
        "temperature": request.temperature,
        "max_tokens": request.max_tokens,
        "top_p": request.top_p,
        "stream": request.stream,
        "stop": request.stop,
        "seed": request.seed,
        "n": request.n,
        **{
            key: getattr(request, key)
            for key in (
                "tools",
                "tool_choice",
                "parallel_tool_calls",
                "response_format",
                "reasoning_effort",
            )
            if getattr(request, key, None) is not None
        },
    }
    openai_params = {k: v for k, v in openai_params.items() if v is not None}
    try:
        from app.utils.request_params import extract_openai_direct_upstream_params
        from app.utils.upstream_reporting import record_request_params

        record_request_params(extract_openai_direct_upstream_params(openai_params))
    except Exception:
        pass

    openai_extra_body = (
        {"google": {"safety_settings": openai_safety_settings}}
        if openai_safety_settings
        else None
    )

    client_pool.retain(openai_client)

    if request.stream:
        fake_streaming_enabled = (
            settings.FAKE_STREAMING
            if hasattr(settings, "FAKE_STREAMING")
            else app_config.FAKE_STREAMING_ENABLED
        )
        vertex_log("info", f"OpenAI 模型 {request.model} 的伪流式开关：{fake_streaming_enabled}")

        if fake_streaming_enabled:
            vertex_log("info", f"模型 {request.model} 已启用 OpenAI 伪流式响应")
            return StreamingResponse(
                client_pool.stream_with_release(
                    openai_fake_stream_generator(
                        openai_client=openai_client,
                        openai_params=openai_params,
                        openai_extra_body=openai_extra_body,
                        request_obj=request,
                        is_auto_attempt=False,
                    ),
                    openai_client,
                ),
                media_type="text/event-stream",
            )

        vertex_log("info", f"模型 {request.model} 已启用 OpenAI 真流式响应")
        return StreamingResponse(
            client_pool.stream_with_release(
                openai_true_stream_generator(
                    openai_client, openai_params, openai_extra_body, request.model
                ),
                openai_client,
            ),
            media_type="text/event-stream",
        )

    try:
        response = await tracked_sdk_call(
            openai_client.chat.completions.create,
            **{**openai_params, "stream": False},
            extra_body=openai_extra_body,
            extra_headers={"Accept": "application/json"},
        )
        response_dict = response.model_dump(exclude_unset=True, exclude_none=True)

        try:
            choices = response_dict.get("choices")
            if choices and isinstance(choices, list):
                message_dict = choices[0].get("message")
                if isinstance(message_dict, dict) and "extra_content" in message_dict:
                    _extract_reasoning_from_message(message_dict)
                    vertex_log("debug", "已处理响应消息中的扩展内容 extra_content")
        except Exception as e_reasoning:
            vertex_log("warning", f"模型 {request.model} 的非流式思考内容处理失败：{e_reasoning}")

        return JSONResponse(content=response_dict)
    except Exception as generate_error:
        vertex_log("error", f"Error calling OpenAI client for {request.model}: {generate_error}")
        return JSONResponse(
            status_code=500,
            content=create_openai_error_response(
                500, "Upstream service error.", "server_error"
            ),
        )
    finally:
        await client_pool.release(openai_client)
