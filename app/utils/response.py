"""响应格式工厂：OpenAI / Gemini 文本与结构化响应构建。"""
import json
import time
from datetime import datetime, timezone

from app.utils.sse import sse_data
from app.utils.logging import record_response_usage
from app.utils.stealth import (
    gen_openai_chunk_id,
    gen_openai_tool_call_id,
    gen_gemini_response_id,
)


def openAI_from_text(
    model="gemini",
    content=None,
    finish_reason=None,
    total_token_count=0,
    stream=True,
    role="assistant",
):
    """
    根据传入参数，创建 OpenAI 标准响应对象块
    """

    now_time = int(time.time())
    # Hardened: previously `chatcmpl-{int(time.time())}` which (a) collides
    # for all requests in the same second and (b) is obviously not the
    # 29-char random format real OpenAI uses.
    chunk_id = gen_openai_chunk_id()
    content_chunk = {}
    formatted_chunk = {
        "id": chunk_id,
        "created": now_time,
        "model": model,
        "choices": [{"index": 0, "finish_reason": finish_reason}],
    }

    if content:
        content_chunk = {"role": role, "content": content}

    if finish_reason:
        formatted_chunk["usage"] = {"total_tokens": total_token_count}

    if stream:
        formatted_chunk["choices"][0]["delta"] = content_chunk
        formatted_chunk["object"] = "chat.completion.chunk"
        return sse_data(formatted_chunk)
    else:
        formatted_chunk["choices"][0]["message"] = content_chunk
        formatted_chunk["object"] = "chat.completion"
        return formatted_chunk




def ensure_gemini_timing_fields(payload):
    """补齐 Gemini 响应中的时间字段，便于前端显示耗时/完成时间。"""
    if not isinstance(payload, dict):
        return payload

    # Use strong random id instead of `resp_{int(time.time())}` which
    # collides in the same second.
    if not payload.get("responseId"):
        payload["responseId"] = gen_gemini_response_id()

    if not payload.get("createTime"):
        payload["createTime"] = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")

    return payload

def gemini_from_text(
    content=None, finish_reason=None, total_token_count=0, stream=True
):
    """
    根据传入参数，创建 Gemini API 标准响应对象块 (GenerateContentResponse 格式)。
    """
    gemini_response = {
        "candidates": [
            {"index": 0, "content": {"parts": [], "role": "model"}}
        ]
    }
    if content is not None:
        gemini_response["candidates"][0]["content"]["parts"].append({"text": content})

    if finish_reason:
        gemini_response["candidates"][0]["finishReason"] = finish_reason
        gemini_response["usageMetadata"] = {"totalTokenCount": total_token_count}

    gemini_response = ensure_gemini_timing_fields(gemini_response)

    if stream:
        return sse_data(gemini_response)
    else:
        return gemini_response


GEMINI_FINISH_REASON_MAP = {
    "STOP": "stop",
    "MAX_TOKENS": "length",
    "SAFETY": "content_filter",
    "RECITATION": "content_filter",
    "BLOCKLIST": "content_filter",
    "PROHIBITED_CONTENT": "content_filter",
    "SPII": "content_filter",
}


def normalize_finish_reason(reason, *, default=None):
    """将 Gemini finishReason（含 Enum 或字符串）映射为标准 OpenAI finish_reason。"""
    if reason is None:
        return default
    raw = getattr(reason, "value", reason)
    if raw is None:
        return default
    key = str(raw).upper()
    return GEMINI_FINISH_REASON_MAP.get(key, default if default is not None else raw)


def include_reasoning_for_request(chat_request):
    expose_reasoning = getattr(chat_request, "expose_reasoning", None)
    if expose_reasoning is not None:
        return bool(expose_reasoning)
    return bool(getattr(chat_request, "enable_thinking", True))


def openAI_from_Gemini(
    response, stream=True, include_reasoning=True, chunk_id=None, created=None,
    tool_index_offset=0, has_tool_calls=False,
):
    """
    根据 GeminiResponseWrapper 对象创建 OpenAI 标准响应对象块。

    Args:
        response: GeminiResponseWrapper 对象，包含响应数据。
        stream: 是否为流式块。
        include_reasoning: 是否携带 reasoning_content。
        chunk_id: 可选。同一条流式补全共享的 id —— OpenAI 协议规定一次
            completion 的所有 chunk 使用相同 id/created；逐 chunk 生成新
            id 会导致按 id 聚合的客户端把响应拆散，也是明显的代理指纹。
        created: 可选。与 chunk_id 配套的共享创建时间戳。

    Returns:
        OpenAI 标准响应
    """
    raw_data = getattr(response, "data", None)
    if isinstance(raw_data, dict):
        record_response_usage(raw_data.get("usageMetadata"))
    now_time = int(time.time()) if created is None else created
    # Strong random chunk id (replaces chatcmpl-{ts}).
    chunk_id = gen_openai_chunk_id() if chunk_id is None else chunk_id
    content_chunk = {}
    formatted_chunk = {
        "id": chunk_id,
        "created": now_time,
        "model": response.model,
        "choices": [{"index": 0, "finish_reason": normalize_finish_reason(response.finish_reason)}],
    }

    # 准备 usage 数据，处理属性缺失或为 None 的情况
    prompt_tokens_raw = getattr(response, "prompt_token_count", None)
    candidates_tokens_raw = getattr(response, "candidates_token_count", None)
    total_tokens_raw = getattr(response, "total_token_count", None)
    reasoning_tokens_raw = getattr(response, "thoughts_token_count", None)

    usage_data = {
        "prompt_tokens": int(prompt_tokens_raw) if prompt_tokens_raw else 0,
        "completion_tokens": int(candidates_tokens_raw) if candidates_tokens_raw else 0,
        "total_tokens": int(total_tokens_raw) if total_tokens_raw else 0,
    }
    if reasoning_tokens_raw is not None:
        reasoning_tokens = int(reasoning_tokens_raw)
        usage_data["completion_tokens"] += reasoning_tokens
        usage_data["completion_tokens_details"] = {"reasoning_tokens": reasoning_tokens}
    if not total_tokens_raw:
        usage_data["total_tokens"] = usage_data["prompt_tokens"] + usage_data["completion_tokens"]

    if (response.function_call or has_tool_calls) and (not stream or response.finish_reason):
        if formatted_chunk["choices"][0]["finish_reason"] in {None, "stop"}:
            formatted_chunk["choices"][0]["finish_reason"] = "tool_calls"
    if response.function_call:
        tool_calls = []
        # 处理函数调用的每一部分
        for index, part in enumerate(response.function_call):
            function_name = part.get("name")
            # Gemini 的 args 是 dict, OpenAI 需要 string
            function_args_str = json.dumps(part.get("args", {}), ensure_ascii=False)

            # Strong random tool_call id (replaces call_{name}__{ts}_{idx}).
            tool_call_id = part.get("id") or gen_openai_tool_call_id(function_name)
            tool_call = {
                "id": tool_call_id,
                "type": "function",
                "function": {
                    "name": function_name,
                    "arguments": function_args_str,
                },
            }
            if part.get("extra_content"):
                tool_call["extra_content"] = part["extra_content"]
            if stream:
                tool_call["index"] = index + tool_index_offset
            tool_calls.append(tool_call)

        content_chunk = {
            "role": "assistant",
            "content": response.text or None,
            "tool_calls": tool_calls,
        }
        if include_reasoning and response.thoughts:
            content_chunk["reasoning_content"] = response.thoughts
    elif response.text or (include_reasoning and response.thoughts):
        content_chunk = {"role": "assistant", "content": response.text}
        if include_reasoning and response.thoughts:
            content_chunk["reasoning_content"] = response.thoughts
    
    if stream:
        formatted_chunk["choices"][0]["delta"] = content_chunk
        formatted_chunk["object"] = "chat.completion.chunk"
        # Preserve usage-only chunks as well as usage on the finish chunk.
        if response.finish_reason or any((prompt_tokens_raw, candidates_tokens_raw, total_tokens_raw, reasoning_tokens_raw)):
            formatted_chunk["usage"] = usage_data
        return sse_data(formatted_chunk)

    else:
        formatted_chunk["choices"][0]["message"] = content_chunk or {"role": "assistant", "content": None}
        formatted_chunk["object"] = "chat.completion"
        # 非流式响应总是包含 usage 字段，以满足 response_model 验证
        formatted_chunk["usage"] = usage_data
        return formatted_chunk
