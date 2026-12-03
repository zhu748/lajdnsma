"""Vertex 执行层：generation config 构建、真假流式引擎、
prefill 修复与 execute_gemini_call 汇聚点。"""
import asyncio
import time
from typing import Any, Callable, Dict, List, Optional, Union

from fastapi.responses import JSONResponse, StreamingResponse
from google.genai import types

import app.vertex.config as app_config
from app.config import settings
from app.utils.logging import vertex_log
from app.utils.model_mapping import (
    DEFAULT_PREFILL_FIX_PROMPT,
    build_prefill_fallback_instruction,
    needs_model_turn_fix,
)
from app.utils.prefill_echo import PrefillEchoStreamFilter
from app.utils.sse import sse_done
from app.utils.stealth import gen_openai_chunk_id
from app.utils.upstream_reporting import tracked_sdk_call
from app.vertex.fake_stream import (
    build_openai_chunk,
    replay_as_sse,
    run_task_with_keepalive,
    sse_error_and_done,
)
from app.vertex.message_processing import (
    _openai_finish_reason,
    _openai_usage,
    convert_chunk_to_openai,
    convert_to_openai_format,
    create_final_chunk,
    deobfuscate_text,
    parse_gemini_response_for_reasoning_and_content,
)
from app.vertex.models import OpenAIMessage, OpenAIRequest


def create_openai_error_response(
    status_code: int, message: str, error_type: str
) -> Dict[str, Any]:
    return {
        "error": {
            "message": message,
            "type": error_type,
            "code": status_code,
            "param": None,
        }
    }


def create_generation_config(request: OpenAIRequest) -> Dict[str, Any]:
    field_map = (
        ("temperature", "temperature"),
        ("max_tokens", "max_output_tokens"),
        ("top_p", "top_p"),
        ("top_k", "top_k"),
        ("stop", "stop_sequences"),
        ("seed", "seed"),
        ("presence_penalty", "presence_penalty"),
        ("frequency_penalty", "frequency_penalty"),
        ("n", "candidate_count"),
    )
    config: Dict[str, Any] = {}
    for req_attr, cfg_key in field_map:
        val = getattr(request, req_attr, None)
        if val is not None:
            config[cfg_key] = val

    from app.config.safety import get_safety_settings

    safety_list = get_safety_settings(is_gemini_2=True)
    if safety_list:
        config["safety_settings"] = [
            types.SafetySetting(
                category=entry.get("category", ""),
                threshold=entry.get("threshold", "BLOCK_NONE"),
            )
            for entry in safety_list
        ]

    from app.vertex.native_tools import native_request_options

    config.update(native_request_options(request))
    return config


def _raise_if_blocked(response: Any) -> None:
    """若上游返回了 prompt_feedback.block_reason，则抛出 ValueError。"""
    feedback = getattr(response, "prompt_feedback", None)
    reason = getattr(feedback, "block_reason", None)
    if not reason:
        return
    msg = f"Blocked by safety filter: {reason}"
    detail = getattr(feedback, "block_reason_message", None)
    if detail:
        msg += f" ({detail})"
    raise ValueError(msg)


def is_response_valid(response) -> bool:
    if response is None:
        vertex_log("debug", "上游响应为空，判定为无效响应")
        return False

    for candidate in getattr(response, "candidates", None) or []:
        for part in getattr(getattr(candidate, "content", None), "parts", None) or []:
            if getattr(part, "function_call", None) is not None:
                return True

    text = getattr(response, "text", None)
    if isinstance(text, str) and text.strip():
        return True

    for candidate in getattr(response, "candidates", None) or []:
        cand_text = getattr(candidate, "text", None)
        if isinstance(cand_text, str) and cand_text.strip():
            return True
        for part in getattr(getattr(candidate, "content", None), "parts", None) or []:
            part_text = getattr(part, "text", None)
            if isinstance(part_text, str) and part_text.strip():
                return True

    vertex_log("debug", "响应无效：未检测到可用的文本内容或工具调用")
    return False


async def _base_fake_stream_engine(
    api_call_task_creator: Callable[[], asyncio.Task],
    extract_text_from_response_func: Callable[[Any], str],
    response_id: str,
    sse_model_name: str,
    is_auto_attempt: bool,
    is_valid_response_func: Callable[[Any], bool],
    keep_alive_interval_seconds: float,
    process_text_func: Optional[Callable[[str, str], str]] = None,
    check_block_reason_func: Optional[Callable[[Any], None]] = None,
    reasoning_text_to_yield: Optional[str] = None,
    actual_content_text_to_yield: Optional[str] = None,
    created_ts: Optional[int] = None,
):
    """Gemini 伪流式引擎（基于 app.vertex.fake_stream 共享原语）。"""
    api_call_task = api_call_task_creator()
    ts = created_ts if created_ts is not None else int(time.time())

    try:
        full_api_response = None
        async for event_type, payload in run_task_with_keepalive(
            api_call_task,
            response_id=response_id,
            created_ts=ts,
            model=sse_model_name,
            interval_seconds=keep_alive_interval_seconds,
        ):
            if event_type == "chunk":
                yield payload
            else:
                full_api_response = payload

        if check_block_reason_func:
            check_block_reason_func(full_api_response)

        if not is_valid_response_func(full_api_response):
            raise ValueError(
                f"Invalid/empty API response in fake stream for model {sse_model_name}: {str(full_api_response)[:200]}"
            )

        final_reasoning = reasoning_text_to_yield
        final_content = actual_content_text_to_yield
        if final_reasoning is None and final_content is None:
            extracted = extract_text_from_response_func(full_api_response)
            final_content = (
                process_text_func(extracted, sse_model_name)
                if process_text_func
                else extracted
            )
        elif process_text_func:
            if final_reasoning is not None:
                final_reasoning = process_text_func(final_reasoning, sse_model_name)
            if final_content is not None:
                final_content = process_text_func(final_content, sse_model_name)

        from app.vertex.native_tools import candidate_tool_calls

        candidates = getattr(full_api_response, "candidates", None) or []
        tool_calls = candidate_tool_calls(candidates[0], index_offset=0) if candidates else []
        metadata = getattr(full_api_response, "usage_metadata", None)
        reason = getattr(candidates[0], "finish_reason", None) if candidates else None
        mapped_reason = _openai_finish_reason(reason)
        finish_reason = (
            "tool_calls" if tool_calls and mapped_reason == "stop" else mapped_reason
        )

        async for sse_chunk in replay_as_sse(
            response_id=response_id,
            created_ts=ts,
            model=sse_model_name,
            reasoning_text=final_reasoning or "",
            content_text=final_content or "",
            tool_calls=tool_calls,
            finish_reason=finish_reason,
            usage=_openai_usage(metadata) if metadata is not None else None,
        ):
            yield sse_chunk

    except Exception as e:
        vertex_log(
            "error",
            f"Gemini 伪流式引擎出错，模型={sse_model_name}，错误={type(e).__name__}: {e}",
        )
        if not is_auto_attempt:
            err_resp = create_openai_error_response(
                500, "Upstream service error during streaming.", "server_error"
            )
            for chunk in sse_error_and_done(err_resp):
                yield chunk
        raise


async def gemini_fake_stream_generator(
    gemini_client_instance: Any,
    model_for_api_call: str,
    prompt_for_api_call: Union[types.Content, List[types.Content]],
    gen_config_for_api_call: Dict[str, Any],
    request_obj: OpenAIRequest,
    is_auto_attempt: bool,
    prefill_echo: str = "",
):
    vertex_log(
        "info",
        f"准备 Gemini 伪流式请求：模型={request_obj.model}，上游模型={model_for_api_call}",
    )
    response_id = gen_openai_chunk_id()
    created_ts = int(time.time())

    api_call_task = asyncio.create_task(
        tracked_sdk_call(
            gemini_client_instance.aio.models.generate_content,
            model=model_for_api_call,
            contents=prompt_for_api_call,
            config=gen_config_for_api_call,
        )
    )

    try:
        raw_response = None
        async for event_type, payload in run_task_with_keepalive(
            api_call_task,
            response_id=response_id,
            created_ts=created_ts,
            model=request_obj.model,
            interval_seconds=app_config.FAKE_STREAMING_INTERVAL_SECONDS,
        ):
            if event_type == "chunk":
                yield payload
            else:
                raw_response = payload

        reasoning_text = ""
        content_text = ""
        if getattr(raw_response, "candidates", None):
            reasoning_text, content_text = parse_gemini_response_for_reasoning_and_content(
                raw_response.candidates[0]
            )
        elif getattr(raw_response, "text", None) is not None:
            content_text = raw_response.text

        if request_obj.model.endswith("-encrypt-full"):
            reasoning_text = deobfuscate_text(reasoning_text)
            content_text = deobfuscate_text(content_text)

        if prefill_echo:
            content_text = PrefillEchoStreamFilter(prefill_echo).filter_text(
                content_text, final=True, index=0
            )

        async for chunk in _base_fake_stream_engine(
            api_call_task_creator=lambda: asyncio.create_task(
                asyncio.sleep(0, result=raw_response)
            ),
            extract_text_from_response_func=lambda r: "",
            is_valid_response_func=is_response_valid,
            check_block_reason_func=_raise_if_blocked,
            process_text_func=None,
            response_id=response_id,
            created_ts=created_ts,
            sse_model_name=request_obj.model,
            keep_alive_interval_seconds=0,
            is_auto_attempt=True,
            reasoning_text_to_yield=reasoning_text,
            actual_content_text_to_yield=content_text,
        ):
            yield chunk

    except Exception as e_outer:
        vertex_log(
            "error",
            f"Gemini 伪流式响应处理出错，模型={request_obj.model}，错误={type(e_outer).__name__}: {e_outer}",
        )
        if not is_auto_attempt:
            err_resp = create_openai_error_response(
                500, "Upstream service error during streaming.", "server_error"
            )
            for chunk in sse_error_and_done(err_resp):
                yield chunk


def _vertex_trailing_model_prefill(
    prompt_list: List[Any],
) -> Optional[tuple]:
    """genai Content 对象形态的末尾纯文本 model turn 提取。"""
    if not prompt_list:
        return None
    last = prompt_list[-1]
    if getattr(last, "role", None) != "model":
        return None
    parts = list(getattr(last, "parts", None) or [])
    if not parts:
        return None

    texts = []
    for part in parts:
        text = getattr(part, "text", None)
        if not isinstance(text, str) or getattr(part, "thought", None):
            return None
        texts.append(text)
    prefill_text = "".join(texts)
    if not prefill_text:
        return None

    preceding_role = ""
    for prev in reversed(prompt_list[:-1]):
        if list(getattr(prev, "parts", None) or []):
            preceding_role = getattr(prev, "role", None) or ""
            break
    return prefill_text, preceding_role


def _apply_vertex_prefill_fix(
    actual_prompt: Union[types.Content, List[types.Content]],
    model_to_call: str,
) -> tuple[Union[types.Content, List[types.Content]], str, bool]:
    """应用 Vertex 路径的 prefill / model-turn 结尾兼容补丁。"""
    if not getattr(settings, "PREFILL_FIX", True):
        return actual_prompt, "", False

    prompt_is_list = isinstance(actual_prompt, list)
    prompt_list = (
        actual_prompt
        if prompt_is_list
        else ([actual_prompt] if actual_prompt is not None else [])
    )
    if not prompt_list or not needs_model_turn_fix(
        model_to_call,
        extra_include=getattr(settings, "PREFILL_FIX_MODELS", None) or [],
        exclude=getattr(settings, "PREFILL_FIX_EXCLUDE_MODELS", None) or [],
    ):
        return actual_prompt, "", False

    prefill_ctx = _vertex_trailing_model_prefill(prompt_list)
    if prefill_ctx is None:
        return actual_prompt, "", False

    prefill_text, preceding_role = prefill_ctx
    fix_prompt = getattr(settings, "PREFILL_FIX_PROMPT", None) or DEFAULT_PREFILL_FIX_PROMPT
    if preceding_role in ("user", "function"):
        prompt_list.append(types.Content(role="user", parts=[types.Part(text=fix_prompt)]))
        vertex_log(
            "info",
            f"已追加 user turn 修复 prefill 兼容（Vertex {model_to_call} -> 追加文本: {fix_prompt!r}）",
        )
    else:
        prompt_list.pop()
        instruction_part = types.Part(text=build_prefill_fallback_instruction(prefill_text))
        if prompt_list and getattr(prompt_list[-1], "role", None) == "user":
            prev = prompt_list[-1]
            prompt_list[-1] = types.Content(
                role="user",
                parts=list(getattr(prev, "parts", None) or []) + [instruction_part],
            )
        else:
            prompt_list.append(types.Content(role="user", parts=[instruction_part]))
        vertex_log(
            "info",
            f"检测到畸形历史（model-only/连续 model），已按 JSON 兑底改写 Vertex prefill（{model_to_call}）",
        )

    updated_prompt = prompt_list if not prompt_is_list else actual_prompt
    echo = prefill_text if getattr(settings, "PREFILL_FIX_STRIP_ECHO", True) else ""
    return updated_prompt, echo, True


async def execute_gemini_call(
    current_client: Any,
    model_to_call: str,
    prompt_func: Callable[
        [List[OpenAIMessage]], Union[types.Content, List[types.Content]]
    ],
    gen_config_for_call: Dict[str, Any],
    request_obj: OpenAIRequest,
    is_auto_attempt: bool = False,
):
    from app.utils.thinking import determine_thinking_source, sanitize_thinking_genai
    from app.vertex.message_processing import create_gemini_prompt
    from app.vertex.model_names import parse_model_request

    messages = request_obj.messages
    gen_config_for_call = gen_config_for_call.copy()
    sanitized_budget = sanitize_thinking_genai(model_to_call, gen_config_for_call)

    if prompt_func is create_gemini_prompt:
        instructions = []
        while messages and messages[0].role in {"system", "developer"}:
            instruction_prompt = create_gemini_prompt([messages[0]])
            if instruction_prompt:
                instructions.extend(instruction_prompt.parts)
            messages = messages[1:]
        if instructions:
            gen_config_for_call["system_instruction"] = types.Content(parts=instructions)

    actual_prompt_for_call, prefill_echo, prefill_applied = _apply_vertex_prefill_fix(
        prompt_func(messages), model_to_call
    )

    try:
        from app.utils.request_params import extract_vertex_upstream_params
        from app.utils.upstream_reporting import record_request_params

        flags = parse_model_request(request_obj.model)
        final_tc = gen_config_for_call.get("thinking_config")
        thinking_source = determine_thinking_source(
            model_to_call,
            final_tc if isinstance(final_tc, dict) else None,
            sanitized_budget=sanitized_budget,
            suffix_policy=bool(flags.is_nothinking_model or flags.is_max_thinking_model),
        )
        record_request_params(
            extract_vertex_upstream_params(
                gen_config_for_call,
                model=model_to_call,
                thinking_source=thinking_source,
                prefill_fixed=prefill_applied,
            )
        )
    except Exception:
        pass

    vertex_log(
        "info",
        f"开始 Gemini 请求：上游模型={model_to_call}，请求模型={request_obj.model}",
    )

    fake_streaming_enabled = (
        settings.FAKE_STREAMING
        if hasattr(settings, "FAKE_STREAMING")
        else app_config.FAKE_STREAMING_ENABLED
    )
    vertex_log("debug", f"模型 {request_obj.model} 的伪流式开关：{fake_streaming_enabled}")

    if request_obj.stream:
        if fake_streaming_enabled:
            return StreamingResponse(
                gemini_fake_stream_generator(
                    current_client,
                    model_to_call,
                    actual_prompt_for_call,
                    gen_config_for_call,
                    request_obj,
                    False,
                    prefill_echo=prefill_echo,
                ),
                media_type="text/event-stream",
            )

        response_id_for_stream = gen_openai_chunk_id()
        cand_count_stream = request_obj.n or 1
        created_ts_for_stream = int(time.time())

        async def _gemini_real_stream_generator_inner():
            upstream = None
            try:
                echo_filter = PrefillEchoStreamFilter(prefill_echo)
                final_reason = None
                tool_count = 0
                upstream = await tracked_sdk_call(
                    current_client.aio.models.generate_content_stream,
                    model=model_to_call,
                    contents=actual_prompt_for_call,
                    config=gen_config_for_call,
                )
                async for chunk_item_call in upstream:
                    if getattr(chunk_item_call, "candidates", None):
                        reason = getattr(chunk_item_call.candidates[0], "finish_reason", None)
                        if reason is not None:
                            final_reason = _openai_finish_reason(reason)
                    yield convert_chunk_to_openai(
                        chunk_item_call,
                        request_obj.model,
                        response_id_for_stream,
                        0,
                        created_ts=created_ts_for_stream,
                        echo_filter=echo_filter,
                        tool_index_offset=tool_count,
                    )
                    if getattr(chunk_item_call, "candidates", None):
                        tool_count += sum(
                            getattr(part, "function_call", None) is not None
                            for part in getattr(
                                getattr(chunk_item_call.candidates[0], "content", None),
                                "parts",
                                None,
                            )
                            or []
                        )
                if final_reason is None:
                    raise ValueError("Upstream stream ended without a finish reason")
                if tool_count and final_reason == "stop":
                    final_reason = "tool_calls"
                tail_text = echo_filter.finalize_text()
                if tail_text:
                    yield build_openai_chunk(
                        response_id_for_stream,
                        created_ts_for_stream,
                        request_obj.model,
                        {"content": tail_text},
                    )
                yield create_final_chunk(
                    request_obj.model,
                    response_id_for_stream,
                    cand_count_stream,
                    created_ts=created_ts_for_stream,
                    finish_reason=final_reason,
                )
                yield sse_done()
            except Exception as e_stream_call:
                vertex_log(
                    "error",
                    f"流式上游调用失败，模型={model_to_call}，错误={type(e_stream_call).__name__}: {e_stream_call}",
                )
                err_resp = create_openai_error_response(
                    500, "Upstream service error during streaming.", "server_error"
                )
                for chunk in sse_error_and_done(err_resp):
                    yield chunk
            finally:
                if upstream is not None and hasattr(upstream, "aclose"):
                    await upstream.aclose()

        return StreamingResponse(
            _gemini_real_stream_generator_inner(), media_type="text/event-stream"
        )

    response_obj_call = await tracked_sdk_call(
        current_client.aio.models.generate_content,
        model=model_to_call,
        contents=actual_prompt_for_call,
        config=gen_config_for_call,
    )
    _raise_if_blocked(response_obj_call)
    if not is_response_valid(response_obj_call):
        raise ValueError(
            f"Invalid non-streaming Gemini response for model string '{model_to_call}'. Resp: {str(response_obj_call)[:200]}"
        )
    return JSONResponse(
        content=convert_to_openai_format(
            response_obj_call, request_obj.model, prefill_echo=prefill_echo
        )
    )
