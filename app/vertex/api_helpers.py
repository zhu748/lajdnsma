from app.utils.upstream_reporting import tracked_sdk_call
"""Vertex 执行层：generation config 构建、真假流式引擎、
prefill 修复与 execute_gemini_call 汇聚点。"""
import json
import time
import asyncio
import random
from typing import List, Dict, Any, Callable, Union, Optional
from fastapi.responses import JSONResponse, StreamingResponse

from google.genai import types
from app.vertex.message_processing import (
    parse_gemini_response_for_reasoning_and_content,
    _openai_usage,
    _openai_finish_reason,
)

# Local module imports
from app.vertex.models import OpenAIRequest, OpenAIMessage  # Changed from relative
from app.vertex.message_processing import (
    deobfuscate_text,
    convert_to_openai_format,
    convert_chunk_to_openai,
    create_final_chunk,
)  # Changed from relative
import app.vertex.config as app_config  # Changed from relative
from app.config import settings  # 导入settings模块
from app.utils.stealth import gen_openai_chunk_id
from app.utils.model_mapping import (
    DEFAULT_PREFILL_FIX_PROMPT,
    build_prefill_fallback_instruction,
    needs_model_turn_fix,
)
from app.utils.prefill_echo import PrefillEchoStreamFilter
# Bug fix: `vertex_log` was called in three streaming error handlers
# (and below in place of stray print()s) but never imported — the first
# upstream error hit a NameError that replaced the original exception,
# silently truncating the client SSE stream (no error block, no [DONE])
# and losing the real cause from the logs.
from app.utils.logging import vertex_log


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
    config = {}
    if request.temperature is not None:
        config["temperature"] = request.temperature
    if request.max_tokens is not None:
        config["max_output_tokens"] = request.max_tokens
    if request.top_p is not None:
        config["top_p"] = request.top_p
    if request.top_k is not None:
        config["top_k"] = request.top_k
    if request.stop is not None:
        config["stop_sequences"] = request.stop
    if request.seed is not None:
        config["seed"] = request.seed
    if request.presence_penalty is not None:
        config["presence_penalty"] = request.presence_penalty
    if request.frequency_penalty is not None:
        config["frequency_penalty"] = request.frequency_penalty
    if request.n is not None:
        config["candidate_count"] = request.n
    # Hardened: previously hardcoded all 5 categories to OFF.  Real
    # clients almost never do that, and sending 5-OFF safetySettings on
    # every request is a strong proxy fingerprint.  Now we omit
    # safety_settings entirely (let Vertex use its defaults), unless
    # the operator explicitly sets SAFETY_MODE!=default (see
    # app/config/safety.py:get_safety_settings).
    from app.config.safety import get_safety_settings
    safety_list = get_safety_settings(is_gemini_2=True)
    if safety_list:
        # Convert plain dict form to google.genai.types.SafetySetting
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


def is_response_valid(response):
    if response is None:
        vertex_log("debug", f"上游响应为空，判定为无效响应")
        return False

    for candidate in getattr(response, "candidates", None) or []:
        for part in getattr(getattr(candidate, "content", None), "parts", None) or []:
            if getattr(part, "function_call", None) is not None:
                return True

    # Check for direct text attribute
    if (
        hasattr(response, "text")
        and isinstance(response.text, str)
        and response.text.strip()
    ):
        # print("DEBUG: Response valid due to response.text")
        return True

    # Check candidates for text content
    if hasattr(response, "candidates") and response.candidates:
        for candidate in response.candidates:  # Iterate through all candidates
            if (
                hasattr(candidate, "text")
                and isinstance(candidate.text, str)
                and candidate.text.strip()
            ):
                # print(f"DEBUG: Response valid due to candidate.text in candidate")
                return True
            if (
                hasattr(candidate, "content")
                and hasattr(candidate.content, "parts")
                and candidate.content.parts
            ):
                for part in candidate.content.parts:
                    if (
                        hasattr(part, "text")
                        and isinstance(part.text, str)
                        and part.text.strip()
                    ):
                        # print(f"DEBUG: Response valid due to part.text in candidate's content part")
                        return True

    # Removed prompt_feedback as a sole criterion for validity.
    # It should only be valid if actual text content is found.
    # Block reasons will be checked explicitly by callers if they need to treat it as an error for retries.
    vertex_log(
        "debug", f"响应无效：未检测到可用的文本内容或工具调用"
    )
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
    api_call_task = api_call_task_creator()

    # OpenAI streams share a single `created` Unix timestamp across all
    # chunks of the same response (keepalive + content + final).  We
    # also share the `response_id` so the keepalive chunks are clearly
    # part of the same response — previously each keepalive chunk got
    # a new random id + new timestamp, which is detectable as
    # non-OpenAI behaviour.
    created_ts = created_ts if created_ts is not None else int(time.time())

    if keep_alive_interval_seconds > 0:
        while not api_call_task.done():
            # Hardened: previously sent `delta: {reasoning_content: ""}`
            # which is a non-standard OpenAI stream pattern (real OpenAI
            # never emits empty reasoning_content deltas).  We now use an
            # empty delta object (no content field at all) which is the
            # closest thing to a real "no-content" heartbeat chunk OpenAI
            # ever emits.
            keep_alive_data = {
                # Use the shared response_id so keepalive chunks are
                # clearly part of the same stream (was: new random id
                # per keepalive, which is detectable).
                "id": response_id,
                "object": "chat.completion.chunk",
                "created": created_ts,
                "model": sse_model_name,
                "choices": [
                    {
                        "delta": {},
                        "index": 0,
                        "finish_reason": None,
                    }
                ],
            }
            yield f"data: {json.dumps(keep_alive_data)}\n\n"
            # Jittered interval (was fixed `keep_alive_interval_seconds`).
            jittered = keep_alive_interval_seconds * random.uniform(0.75, 1.25)
            await asyncio.sleep(jittered)

    try:
        full_api_response = await api_call_task

        if check_block_reason_func:
            check_block_reason_func(full_api_response)

        if not is_valid_response_func(full_api_response):
            raise ValueError(
                f"Invalid/empty API response in fake stream for model {sse_model_name}: {str(full_api_response)[:200]}"
            )

        final_reasoning_text = reasoning_text_to_yield
        final_actual_content_text = actual_content_text_to_yield

        if final_reasoning_text is None and final_actual_content_text is None:
            extracted_full_text = extract_text_from_response_func(full_api_response)
            if process_text_func:
                final_actual_content_text = process_text_func(
                    extracted_full_text, sse_model_name
                )
            else:
                final_actual_content_text = extracted_full_text
        else:
            if process_text_func:
                if final_reasoning_text is not None:
                    final_reasoning_text = process_text_func(
                        final_reasoning_text, sse_model_name
                    )
                if final_actual_content_text is not None:
                    final_actual_content_text = process_text_func(
                        final_actual_content_text, sse_model_name
                    )

        if final_reasoning_text:
            reasoning_delta_data = {
                "id": response_id,
                "object": "chat.completion.chunk",
                "created": created_ts,
                "model": sse_model_name,
                "choices": [
                    {
                        "index": 0,
                        "delta": {"reasoning_content": final_reasoning_text},
                        "finish_reason": None,
                    }
                ],
            }
            yield f"data: {json.dumps(reasoning_delta_data)}\n\n"
            if final_actual_content_text:
                await asyncio.sleep(0.05)

        content_to_chunk = final_actual_content_text or ""
        # Hardened: previously split into exactly 10 equal chunks at 50ms
        # interval.  A 10-bucket/50ms pattern in the SSE byte-stream is
        # trivially detectable as a fake-stream proxy.  We now use a
        # randomised chunk size (between 24-96 chars) and randomised
        # inter-chunk delay (20-150ms) so the distribution looks like
        # real token-bound streaming.
        chunk_size = (
            max(20, random.randint(24, 96)) if content_to_chunk else 1
        )

        # Cleanup: the previous `if not content_to_chunk and
        # content_to_chunk != ""` branch was dead code — `content_to_chunk`
        # is always a str (line above coerces with `or ""`), and a str
        # can never be both falsy and != "".  For empty content the for
        # loop below simply emits nothing, which is the desired shape.
        for i in range(0, len(content_to_chunk), chunk_size):
            chunk_text = content_to_chunk[i : i + chunk_size]
            content_delta_data = {
                "id": response_id,
                "object": "chat.completion.chunk",
                "created": created_ts,
                "model": sse_model_name,
                "choices": [
                    {
                        "index": 0,
                        "delta": {"content": chunk_text},
                        "finish_reason": None,
                    }
                ],
            }
            yield f"data: {json.dumps(content_delta_data)}\n\n"
            # Perf: sleep only BETWEEN chunks, not after the last one.
            # Previously `len(content_to_chunk) > chunk_size` slept after
            # every chunk including the final one, adding a pointless
            # 20-150ms tail latency to every fake-streamed response.
            if i + chunk_size < len(content_to_chunk):
                await asyncio.sleep(random.uniform(0.02, 0.15))

        from app.vertex.native_tools import candidate_tool_calls
        candidates = getattr(full_api_response, "candidates", None) or []
        tool_calls = candidate_tool_calls(candidates[0], index_offset=0) if candidates else []
        if tool_calls:
            yield "data: " + json.dumps({
                "id": response_id, "object": "chat.completion.chunk", "created": created_ts,
                "model": sse_model_name, "choices": [{"index": 0, "delta": {"tool_calls": tool_calls}, "finish_reason": None}],
            }) + "\n\n"
        metadata = getattr(full_api_response, "usage_metadata", None)
        candidates = getattr(full_api_response, "candidates", None) or []
        reason = getattr(candidates[0], "finish_reason", None) if candidates else None
        yield create_final_chunk(
            sse_model_name, response_id, created_ts=created_ts,
            usage=_openai_usage(metadata) if metadata is not None else None,
            finish_reason="tool_calls" if tool_calls and _openai_finish_reason(reason) == "stop" else _openai_finish_reason(reason),
        )
        yield "data: [DONE]\n\n"

    except Exception as e:
        # Hardening: previously embedded `type(e).__name__ - str(e)`
        # directly into the SSE error message sent to the client.  We
        # now log the full exception internally and emit a neutral
        # upstream-error message to the client.
        vertex_log(
            "error",
            f"Gemini 伪流式引擎出错，模型={sse_model_name}，错误={type(e).__name__}: {e}",
        )
        err_resp_for_sse = create_openai_error_response(
            500, "Upstream service error during streaming.", "server_error"
        )
        json_payload_for_fake_stream_error = json.dumps(err_resp_for_sse)
        if not is_auto_attempt:
            yield f"data: {json_payload_for_fake_stream_error}\n\n"
            yield "data: [DONE]\n\n"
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
    model_name_for_log = getattr(
        gemini_client_instance, "model_name", "unknown_gemini_model_object"
    )
    vertex_log(
        "info",
        f"准备 Gemini 伪流式请求：模型={request_obj.model}，上游模型={model_for_api_call}，客户端模型={model_name_for_log}，分别处理思考与正文",
    )
    response_id = gen_openai_chunk_id()
    created_ts = int(time.time())

    # 1. Create and await the API call task
    api_call_task = asyncio.create_task(
        tracked_sdk_call(gemini_client_instance.aio.models.generate_content,
            model=model_for_api_call,
            contents=prompt_for_api_call,
            config=gen_config_for_api_call,
        )
    )

    # Keep-alive loop while the main API call is in progress.
    #
    # Resource fix: if the client disconnects while we are yielding
    # keep-alive chunks, this generator is closed at the `yield` below
    # and `await api_call_task` never runs — the upstream request then
    # runs to completion as an orphan, burning quota and connections.
    # try/finally guarantees the task is cancelled on ANY exit path
    # (cancel on a finished task is a no-op).
    try:
        outer_keep_alive_interval = app_config.FAKE_STREAMING_INTERVAL_SECONDS
        if outer_keep_alive_interval > 0:
            while not api_call_task.done():
                # Hardened: empty delta (no content fields at all) instead of
                # empty reasoning_content.  Strong random chunk id instead of
                # the fixed "chatcmpl-keepalive" string.  Jittered interval.
                keep_alive_data = {
                    "id": response_id,
                    "object": "chat.completion.chunk",
                    "created": created_ts,
                    "model": request_obj.model,
                    "choices": [
                        {
                            "delta": {},
                            "index": 0,
                            "finish_reason": None,
                        }
                    ],
                }
                yield f"data: {json.dumps(keep_alive_data)}\n\n"
                jittered = outer_keep_alive_interval * random.uniform(0.75, 1.25)
                await asyncio.sleep(jittered)

        raw_response = await api_call_task  # Get the full Gemini response

        # 2. Parse the response for reasoning and content using the centralized parser
        separated_reasoning_text = ""
        separated_actual_content_text = ""
        if hasattr(raw_response, "candidates") and raw_response.candidates:
            # Typically, fake streaming would focus on the first candidate
            separated_reasoning_text, separated_actual_content_text = (
                parse_gemini_response_for_reasoning_and_content(
                    raw_response.candidates[0]
                )
            )
        elif (
            hasattr(raw_response, "text") and raw_response.text is not None
        ):  # Fallback for simpler response structures
            separated_actual_content_text = raw_response.text

        # 3. Define a text processing function (e.g., for deobfuscation)
        def _process_gemini_text_if_needed(text: str, model_name: str) -> str:
            if model_name.endswith("-encrypt-full"):
                return deobfuscate_text(text)
            return text

        final_reasoning_text = _process_gemini_text_if_needed(
            separated_reasoning_text, request_obj.model
        )
        final_actual_content_text = _process_gemini_text_if_needed(
            separated_actual_content_text, request_obj.model
        )

        # Prefill 回显剥离（假流式）：完整响应已知，一次性过滤即可
        # （final=True 含未决释放语义：恰好整段是回显 → 剥为空串；
        # 仅部分匹配前缀 → 原样保留）。reasoning 不受影响。
        if prefill_echo:
            final_actual_content_text = PrefillEchoStreamFilter(
                prefill_echo
            ).filter_text(final_actual_content_text, final=True, index=0)

        # Define block checking for the raw response
        def _check_gemini_block_wrapper(response_to_check: Any):
            if (
                hasattr(response_to_check, "prompt_feedback")
                and hasattr(response_to_check.prompt_feedback, "block_reason")
                and response_to_check.prompt_feedback.block_reason
            ):
                block_message = f"响应被安全过滤器拦截：{response_to_check.prompt_feedback.block_reason}"
                if (
                    hasattr(response_to_check.prompt_feedback, "block_reason_message")
                    and response_to_check.prompt_feedback.block_reason_message
                ):
                    block_message += f" (Message: {response_to_check.prompt_feedback.block_reason_message})"
                raise ValueError(block_message)

        # Call _base_fake_stream_engine with pre-split and processed texts
        async for chunk in _base_fake_stream_engine(
            api_call_task_creator=lambda: asyncio.create_task(
                asyncio.sleep(0, result=raw_response)
            ),  # Dummy task
            extract_text_from_response_func=lambda r: "",  # Not directly used as text is pre-split
            is_valid_response_func=is_response_valid,  # Validates raw_response
            check_block_reason_func=_check_gemini_block_wrapper,  # Checks raw_response
            process_text_func=None,  # Text processing already done above
            response_id=response_id,
            created_ts=created_ts,
            sse_model_name=request_obj.model,
            keep_alive_interval_seconds=0,  # Keep-alive for this inner call is 0
            is_auto_attempt=True,
            reasoning_text_to_yield=final_reasoning_text,
            actual_content_text_to_yield=final_actual_content_text,
        ):
            yield chunk

    except Exception as e_outer_gemini:
        # Hardening: previously embedded `type(e).__name__ - str(e)`
        # into the SSE error message sent to the client.  We now log
        # the full exception internally and emit a neutral upstream-
        # error message to the client.
        vertex_log(
            "error",
            f"Gemini 伪流式响应处理出错，模型={request_obj.model}，错误={type(e_outer_gemini).__name__}: {e_outer_gemini}",
        )
        err_resp_sse = create_openai_error_response(
            500, "Upstream service error during streaming.", "server_error"
        )
        json_payload_error = json.dumps(err_resp_sse)
        if not is_auto_attempt:
            yield f"data: {json_payload_error}\n\n"
            yield "data: [DONE]\n\n"
    finally:
        # Client-disconnect / cancellation path: cancel the in-flight
        # upstream request so it doesn't run to completion as an orphan
        # (cancel on an already-finished task is a no-op).
        api_call_task.cancel()
        await asyncio.gather(api_call_task, return_exceptions=True)


def _vertex_trailing_model_prefill(
    prompt_list: List[Any],
) -> Optional[tuple]:
    """genai Content 对象形态的末尾纯文本 model turn 提取。

    返回 (prefill_text, preceding_role) 或 None。语义与
    model_mapping.extract_trailing_model_prefill 一致：functionCall /
    thought / 媒体 part 结尾的 model turn 不是 prefill，返回 None
    （调用方保持原样，让上游按官方语义校验）。
    """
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
        if not isinstance(text, str):
            # 非 text part（inline_data / function_call / ...）是真实历史。
            return None
        if getattr(part, "thought", None):
            # thought=True 的文本是思考摘要回放，不是 prefill。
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
    from app.vertex.message_processing import create_gemini_prompt
    from app.utils.thinking import sanitize_thinking_genai, determine_thinking_source
    from app.vertex.model_names import parse_model_request
    messages = request_obj.messages
    gen_config_for_call = gen_config_for_call.copy()
    _mid_tc = gen_config_for_call.get("thinking_config")
    _mid_has_budget = isinstance(_mid_tc, dict) and "thinking_budget" in _mid_tc
    _mid_has_level = isinstance(_mid_tc, dict) and "thinking_level" in _mid_tc
    sanitize_thinking_genai(model_to_call, gen_config_for_call)
    _final_tc = gen_config_for_call.get("thinking_config")
    _sanitized_budget = bool(
        _mid_has_budget
        and not _mid_has_level
        and isinstance(_final_tc, dict)
        and "thinking_level" in _final_tc
    )
    if prompt_func is create_gemini_prompt:
        instructions = []
        while messages and messages[0].role in {"system", "developer"}:
            instruction_prompt = create_gemini_prompt([messages[0]])
            if instruction_prompt:
                instructions.extend(instruction_prompt.parts)
            messages = messages[1:]
        if instructions:
            gen_config_for_call["system_instruction"] = types.Content(parts=instructions)
    actual_prompt_for_call = prompt_func(messages)

    # --- Prefill / model-turn 结尾兼容补丁（Vertex 路径） ---
    # 与 Gemini API 路径同一语义（见 app/utils/model_mapping.py）：
    # 新世代模型（3.5-flash-lite 与 3.6/3.7/3.8/4-argon/*-latest）拒绝
    # 以 model turn 结尾的请求（400: "Requests ending with a model turn
    # are not supported."）。execute_gemini_call 是 Vertex 全部调用分支
    # （auto 三连 attempt 与普通模型）的唯一汇聚点，在 prompt_func
    # 产出后统一处理，保证补丁覆盖整个 Vertex 链路。
    #
    # 升级（对齐 vertex-master 成熟语义）：
    #   1. 只把「末尾纯文本 model turn」识别为 prefill（functionCall/
    #      thought/媒体结尾是真实历史，保持原样）；
    #   2. 前一非空轮是 user/function → 追加 nudge；model-only /
    #      连续 model 等畸形历史 → 兑底改写为 JSON 数据内嵌的 user
    #      指令；
    #   3. prefill 原文传给三个响应分支（真流/假流/非流）做回显剥离
    #      （PREFILL_FIX_STRIP_ECHO 可关）。
    _prefill_fix_prompt = (
        getattr(settings, "PREFILL_FIX_PROMPT", None)
        or DEFAULT_PREFILL_FIX_PROMPT
    )
    _prompt_is_list = isinstance(actual_prompt_for_call, list)
    _prompt_list = (
        actual_prompt_for_call
        if _prompt_is_list
        else ([actual_prompt_for_call] if actual_prompt_for_call is not None else [])
    )
    _prefill_echo = ""
    _prefill_applied = False
    if (
        getattr(settings, "PREFILL_FIX", True)
        and _prompt_list
        and needs_model_turn_fix(
            model_to_call,
            extra_include=getattr(settings, "PREFILL_FIX_MODELS", None) or [],
            exclude=getattr(settings, "PREFILL_FIX_EXCLUDE_MODELS", None) or [],
        )
    ):
        _prefill_ctx = _vertex_trailing_model_prefill(_prompt_list)
        if _prefill_ctx is not None:
            _prefill_text, _preceding_role = _prefill_ctx
            _prefill_applied = True
            if _preceding_role in ("user", "function"):
                # 常规 prefill：保留 model turn 原文，末尾追加续写指令。
                _prefill_user_content = types.Content(
                    role="user", parts=[types.Part(text=_prefill_fix_prompt)]
                )
                _prompt_list.append(_prefill_user_content)
                vertex_log(
                    "info",
                    f"已追加 user turn 修复 prefill 兼容（Vertex {model_to_call} -> "
                    f"追加文本: {_prefill_fix_prompt!r}）",
                )
            else:
                # 畸形历史兑底：移除末尾 model turn，prefill 原文以 JSON
                # 数据形式内嵌进 user 指令（并入既有 user 轮，或新建）。
                _prompt_list.pop()
                _instruction_part = types.Part(
                    text=build_prefill_fallback_instruction(_prefill_text)
                )
                _merged = False
                if _prompt_list and getattr(_prompt_list[-1], "role", None) == "user":
                    _prev = _prompt_list[-1]
                    _prompt_list[-1] = types.Content(
                        role="user",
                        parts=list(getattr(_prev, "parts", None) or []) + [_instruction_part],
                    )
                    _merged = True
                if not _merged:
                    _prompt_list.append(
                        types.Content(role="user", parts=[_instruction_part])
                    )
                vertex_log(
                    "info",
                    f"检测到畸形历史（model-only/连续 model），已按 JSON 兑底"
                    f"改写 Vertex prefill（{model_to_call}）",
                )
            # 单 Content（非列表）输入：包装后的列表是本地新对象，必须
            # 回写；列表输入原地修改自然生效。
            if not _prompt_is_list:
                actual_prompt_for_call = _prompt_list
            _prefill_echo = _prefill_text
    if not getattr(settings, "PREFILL_FIX_STRIP_ECHO", True):
        _prefill_echo = ""

    try:
        from app.utils.request_params import extract_vertex_upstream_params
        from app.utils.upstream_reporting import record_request_params

        _flags = parse_model_request(request_obj.model)
        _suffix_policy = bool(_flags.is_nothinking_model or _flags.is_max_thinking_model)
        _thinking_source = determine_thinking_source(
            model_to_call,
            _final_tc if isinstance(_final_tc, dict) else None,
            sanitized_budget=_sanitized_budget,
            suffix_policy=_suffix_policy,
        )
        record_request_params(
            extract_vertex_upstream_params(
                gen_config_for_call,
                model=model_to_call,
                thinking_source=_thinking_source,
                prefill_fixed=_prefill_applied,
            )
        )
    except Exception:
        pass

    client_model_name_for_log = getattr(
        current_client, "model_name", "unknown_direct_client_object"
    )
    vertex_log(
        "info",
        f"开始 Gemini 请求：上游模型={model_to_call}，客户端模型={client_model_name_for_log}，请求模型={request_obj.model}",
    )

    # 每次调用时直接从settings获取最新的FAKE_STREAMING值
    fake_streaming_enabled = False
    if hasattr(settings, "FAKE_STREAMING"):
        fake_streaming_enabled = settings.FAKE_STREAMING
    else:
        fake_streaming_enabled = app_config.FAKE_STREAMING_ENABLED

    vertex_log(
        "debug",
        f"模型 {request_obj.model} 的伪流式开关：{fake_streaming_enabled}",
    )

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
                    prefill_echo=_prefill_echo,
                ),
                media_type="text/event-stream",
            )

        response_id_for_stream = gen_openai_chunk_id()
        cand_count_stream = request_obj.n or 1
        # Share a single `created` timestamp across the whole stream so
        # all chunks (including the final chunk) carry the same value —
        # matching real OpenAI streaming behaviour (previously each
        # chunk re-computed int(time.time())).
        created_ts_for_stream = int(time.time())

        async def _gemini_real_stream_generator_inner():
            upstream = None
            try:
                # Prefill 回显剥离（真流式）：跨 chunk 状态机，只在输出
                # 仍与前缀逐字匹配期间暂存，失配立即放行。
                _echo_filter = PrefillEchoStreamFilter(_prefill_echo)
                final_reason = None
                tool_count = 0
                upstream = await tracked_sdk_call(current_client.aio.models.generate_content_stream,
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
                        chunk_item_call, request_obj.model, response_id_for_stream, 0,
                        created_ts=created_ts_for_stream,
                        echo_filter=_echo_filter,
                        tool_index_offset=tool_count,
                    )
                    if getattr(chunk_item_call, "candidates", None):
                        tool_count += sum(
                            getattr(part, "function_call", None) is not None
                            for part in getattr(getattr(chunk_item_call.candidates[0], "content", None), "parts", None) or []
                        )
                if final_reason is None:
                    raise ValueError("Upstream stream ended without a finish reason")
                if tool_count and final_reason == "stop":
                    final_reason = "tool_calls"
                # 流结束释放仍处于未决状态的暂存前缀（罕见：连接异常
                # 中断且无 finish 帧）——按真实内容原样补发，绝不吞输出。
                _tail_text = _echo_filter.finalize_text()
                if _tail_text:
                    _tail_chunk_data = {
                        "id": response_id_for_stream,
                        "object": "chat.completion.chunk",
                        "created": created_ts_for_stream,
                        "model": request_obj.model,
                        "choices": [
                            {
                                "index": 0,
                                "delta": {"content": _tail_text},
                                "finish_reason": None,
                            }
                        ],
                    }
                    yield f"data: {json.dumps(_tail_chunk_data)}\n\n"
                yield create_final_chunk(
                    request_obj.model, response_id_for_stream, cand_count_stream,
                    created_ts=created_ts_for_stream,
                    finish_reason=final_reason,
                )
                yield "data: [DONE]\n\n"
            except Exception as e_stream_call:
                # Hardening: previously embedded "Streaming Error (Gemini
                # API, model string: ...)" into the SSE error message
                # sent to the client.  Now logs internally and emits a
                # neutral upstream-error message.
                vertex_log(
                    "error",
                    f"流式上游调用失败，模型={model_to_call}，错误={type(e_stream_call).__name__}: {e_stream_call}",
                )
                err_resp = create_openai_error_response(500, "Upstream service error during streaming.", "server_error")
                j_err = json.dumps(err_resp)
                yield f"data: {j_err}\n\n"
                yield "data: [DONE]\n\n"
            finally:
                if upstream is not None and hasattr(upstream, "aclose"):
                    await upstream.aclose()

        return StreamingResponse(
            _gemini_real_stream_generator_inner(), media_type="text/event-stream"
        )
    else:
        response_obj_call = await tracked_sdk_call(current_client.aio.models.generate_content,
            model=model_to_call,
            contents=actual_prompt_for_call,
            config=gen_config_for_call,
        )
        if (
            hasattr(response_obj_call, "prompt_feedback")
            and hasattr(response_obj_call.prompt_feedback, "block_reason")
            and response_obj_call.prompt_feedback.block_reason
        ):
            block_msg = (
                f"Blocked by safety filter: {response_obj_call.prompt_feedback.block_reason}"
            )
            if (
                hasattr(response_obj_call.prompt_feedback, "block_reason_message")
                and response_obj_call.prompt_feedback.block_reason_message
            ):
                block_msg += (
                    f" ({response_obj_call.prompt_feedback.block_reason_message})"
                )
            raise ValueError(block_msg)

        if not is_response_valid(response_obj_call):
            raise ValueError(
                f"Invalid non-streaming Gemini response for model string '{model_to_call}'. Resp: {str(response_obj_call)[:200]}"
            )
        return JSONResponse(
            content=convert_to_openai_format(
                response_obj_call, request_obj.model, prefill_echo=_prefill_echo
            )
        )
