"""纯转换层：OpenAI 消息 → Gemini prompt，Gemini 响应 → OpenAI 格式。

加密 / 混淆逻辑已独立拆入 app.vertex.obfuscation，本模块保留兼容重导出。
"""
import base64
import re
import time
from typing import Any, Dict, List, Tuple, Union

from google.genai import types

from app.utils.prefill_echo import PrefillEchoStreamFilter
from app.utils.response import normalize_finish_reason
from app.utils.sse import sse_data
from app.utils.stealth import gen_openai_chunk_id
from app.vertex.models import OpenAIMessage

# 兼容重导出：-encrypt / -encrypt-full 逻辑位于 app/vertex/obfuscation.py
from app.vertex.obfuscation import (  # noqa: F401
    OBFUSCATION_PROMPT,
    _message_has_image,
    create_encrypted_full_gemini_prompt,
    create_encrypted_gemini_prompt,
    deobfuscate_text,
    obfuscate_word,
)

# Define supported roles for Gemini API
SUPPORTED_ROLES = ["user", "model"]


def create_gemini_prompt(
    messages: List[OpenAIMessage],
) -> Union[types.Content, List[types.Content]]:
    """Convert text, image and tool history, preserving call IDs and signatures."""
    from app.vertex.native_tools import (
        NativeRequestError,
        function_call_parts,
        function_response_part,
    )

    call_names = {}
    gemini_messages = []
    for message in messages:
        calls = getattr(message, "tool_calls", None) or []
        if message.role == "tool":
            parts = [function_response_part(message, call_names)]
            role = "user"
        else:
            role = "model" if message.role == "assistant" else "user"
            if message.role not in {"system", "developer", "user", "assistant"}:
                raise NativeRequestError(f"Unsupported message role: {message.role}")
            parts = []
            if isinstance(message.content, str) and message.content:
                parts.append(types.Part(text=message.content))
            elif isinstance(message.content, list):
                for item in message.content:
                    item = item.model_dump() if hasattr(item, "model_dump") else item
                    if item.get("type") == "text":
                        parts.append(types.Part(text=item["text"]))
                    elif item.get("type") == "image_url":
                        url = item.get("image_url", {}).get("url", "")
                        match = re.fullmatch(r"data:([^;]+);base64,(.+)", url, re.DOTALL)
                        if not match:
                            raise NativeRequestError(
                                "Native Vertex images require a base64 data URL"
                            )
                        try:
                            data = base64.b64decode(match[2], validate=True)
                        except ValueError as exc:
                            raise NativeRequestError("Invalid base64 image") from exc
                        parts.append(types.Part.from_bytes(data=data, mime_type=match[1]))
                    else:
                        raise NativeRequestError("Unsupported message content type")
            if calls:
                parts.extend(function_call_parts(calls))
                for call in calls:
                    if call.get("id"):
                        call_names[call["id"]] = call["function"]["name"]
        if not parts:
            continue
        # Adjacent model calls and parallel results must remain in one turn.
        if gemini_messages and gemini_messages[-1].role == role:
            gemini_messages[-1].parts.extend(parts)
        else:
            gemini_messages.append(types.Content(role=role, parts=parts))
    return gemini_messages[0] if len(gemini_messages) == 1 else gemini_messages


def parse_gemini_response_for_reasoning_and_content(
    gemini_response_candidate: Any,
) -> Tuple[str, str]:
    """将 Gemini 响应候选中的思考段（thought=True）与正文分离。"""
    reasoning_text_parts = []
    normal_text_parts = []

    candidate_part_text = ""
    is_candidate_itself_thought = False
    if (
        hasattr(gemini_response_candidate, "text")
        and gemini_response_candidate.text is not None
    ):
        candidate_part_text = str(gemini_response_candidate.text)
    if (
        hasattr(gemini_response_candidate, "thought")
        and gemini_response_candidate.thought is True
    ):
        is_candidate_itself_thought = True

    gemini_candidate_content = getattr(gemini_response_candidate, "content", None)

    if (
        gemini_candidate_content
        and hasattr(gemini_candidate_content, "parts")
        and gemini_candidate_content.parts
    ):
        for part_item in gemini_candidate_content.parts:
            part_text = ""
            if hasattr(part_item, "text") and part_item.text is not None:
                part_text = str(part_item.text)
            if hasattr(part_item, "thought") and part_item.thought is True:
                reasoning_text_parts.append(part_text)
            else:
                normal_text_parts.append(part_text)
    elif is_candidate_itself_thought:
        reasoning_text_parts.append(candidate_part_text)
    elif candidate_part_text:
        normal_text_parts.append(candidate_part_text)
    elif (
        gemini_candidate_content
        and hasattr(gemini_candidate_content, "text")
        and gemini_candidate_content.text is not None
    ):
        normal_text_parts.append(str(gemini_candidate_content.text))

    return "".join(reasoning_text_parts), "".join(normal_text_parts)


def _openai_usage(usage_meta):
    prompt_tokens = 0
    completion_tokens = 0
    total_tokens = 0
    reasoning_tokens = None
    if usage_meta is not None:
        prompt_tokens = int(getattr(usage_meta, "prompt_token_count", 0) or 0)
        completion_tokens = int(getattr(usage_meta, "candidates_token_count", 0) or 0)
        total_tokens = int(getattr(usage_meta, "total_token_count", 0) or 0)
        raw_reasoning = getattr(usage_meta, "thoughts_token_count", None)
        if raw_reasoning is not None:
            reasoning_tokens = int(raw_reasoning)
            completion_tokens += reasoning_tokens
    if not total_tokens:
        total_tokens = prompt_tokens + completion_tokens

    usage = {
        "prompt_tokens": prompt_tokens,
        "completion_tokens": completion_tokens,
        "total_tokens": total_tokens,
    }
    if reasoning_tokens is not None:
        usage["completion_tokens_details"] = {"reasoning_tokens": reasoning_tokens}
    return usage


def _openai_finish_reason(reason):
    return normalize_finish_reason(reason, default="stop")


def convert_to_openai_format(
    gemini_response, model: str, prefill_echo: str = ""
) -> Dict[str, Any]:
    """Converts Gemini response to OpenAI format, applying deobfuscation/prefill stripping."""
    from app.vertex.native_tools import candidate_tool_calls

    is_encrypt_full = model.endswith("-encrypt-full")
    echo_filter = PrefillEchoStreamFilter(prefill_echo) if prefill_echo else None
    choices = []

    if hasattr(gemini_response, "candidates") and gemini_response.candidates:
        for i, candidate in enumerate(gemini_response.candidates):
            final_reasoning_content_str, final_normal_content_str = (
                parse_gemini_response_for_reasoning_and_content(candidate)
            )

            if is_encrypt_full:
                final_reasoning_content_str = deobfuscate_text(final_reasoning_content_str)
                final_normal_content_str = deobfuscate_text(final_normal_content_str)

            if echo_filter is not None:
                final_normal_content_str = echo_filter.filter_text(
                    final_normal_content_str, final=True, index=i
                )

            message_payload: Dict[str, Any] = {
                "role": "assistant",
                "content": final_normal_content_str,
            }
            if final_reasoning_content_str:
                message_payload["reasoning_content"] = final_reasoning_content_str

            tool_calls = candidate_tool_calls(candidate)
            if tool_calls:
                message_payload["tool_calls"] = tool_calls
                if not final_normal_content_str:
                    message_payload["content"] = None

            mapped_reason = _openai_finish_reason(getattr(candidate, "finish_reason", None))
            choice_item: Dict[str, Any] = {
                "index": i,
                "message": message_payload,
                "finish_reason": (
                    "tool_calls" if tool_calls and mapped_reason == "stop" else mapped_reason
                ),
            }
            if hasattr(candidate, "logprobs"):
                choice_item["logprobs"] = getattr(candidate, "logprobs", None)
            choices.append(choice_item)

    elif hasattr(gemini_response, "text") and gemini_response.text is not None:
        content_str = (
            deobfuscate_text(gemini_response.text)
            if is_encrypt_full
            else (gemini_response.text or "")
        )
        choices.append(
            {
                "index": 0,
                "message": {"role": "assistant", "content": content_str},
                "finish_reason": "stop",
            }
        )
    else:
        choices.append(
            {
                "index": 0,
                "message": {"role": "assistant", "content": ""},
                "finish_reason": "stop",
            }
        )

    usage = _openai_usage(getattr(gemini_response, "usage_metadata", None))
    return {
        "id": gen_openai_chunk_id(),
        "object": "chat.completion",
        "created": int(time.time()),
        "model": model,
        "choices": choices,
        "usage": usage,
    }


def convert_chunk_to_openai(
    chunk,
    model: str,
    response_id: str,
    candidate_index: int = 0,
    created_ts: int | None = None,
    echo_filter=None,
    tool_index_offset: int = 0,
) -> str:
    """Converts Gemini stream chunk to OpenAI SSE format."""
    from app.vertex.native_tools import candidate_tool_calls

    is_encrypt_full = model.endswith("-encrypt-full")
    delta_payload: Dict[str, Any] = {}

    if hasattr(chunk, "candidates") and chunk.candidates:
        candidate = chunk.candidates[0]
        reasoning_text, normal_text = parse_gemini_response_for_reasoning_and_content(
            candidate
        )

        if is_encrypt_full:
            reasoning_text = deobfuscate_text(reasoning_text)
            normal_text = deobfuscate_text(normal_text)

        if echo_filter is not None and normal_text:
            normal_text = echo_filter.filter_text(normal_text, final=False, index=0)

        if reasoning_text:
            delta_payload["reasoning_content"] = reasoning_text
        if normal_text:
            delta_payload["content"] = normal_text
        tool_calls = candidate_tool_calls(candidate, index_offset=tool_index_offset)
        if tool_calls:
            delta_payload["tool_calls"] = tool_calls

    chunk_data: Dict[str, Any] = {
        "id": response_id,
        "object": "chat.completion.chunk",
        "created": created_ts if created_ts is not None else int(time.time()),
        "model": model,
        "choices": [
            {
                "index": candidate_index,
                "delta": delta_payload,
                "finish_reason": None,
            }
        ],
    }
    usage_meta = getattr(chunk, "usage_metadata", None)
    if usage_meta is not None:
        chunk_data["usage"] = _openai_usage(usage_meta)
    if (
        hasattr(chunk, "candidates")
        and chunk.candidates
        and hasattr(chunk.candidates[0], "logprobs")
    ):
        chunk_data["choices"][0]["logprobs"] = getattr(
            chunk.candidates[0], "logprobs", None
        )
    return sse_data(chunk_data)


def create_final_chunk(
    model: str,
    response_id: str,
    candidate_count: int = 1,
    created_ts: int | None = None,
    *,
    usage=None,
    finish_reason="stop",
) -> str:
    final_chunk: Dict[str, Any] = {
        "id": response_id,
        "object": "chat.completion.chunk",
        "created": created_ts if created_ts is not None else int(time.time()),
        "model": model,
        "choices": [
            {"index": i, "delta": {}, "finish_reason": finish_reason}
            for i in range(candidate_count)
        ],
    }
    if usage is not None:
        final_chunk["usage"] = usage
    return sse_data(final_chunk)

