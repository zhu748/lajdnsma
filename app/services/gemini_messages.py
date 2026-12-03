"""OpenAI 消息历史 → Gemini contents 转换与 Prefill/随机混淆后处理。

从原 app/services/gemini.py 的 304 行巨型 convert_messages 拆分而来，
按阶段分解为独立小函数（系统指令提取 / 工具调用映射 / 多模态转换 / 角色合并 / 后处理）。
"""
from __future__ import annotations

import json
import secrets
import string
from typing import Any, Callable, Dict, List, Optional, Tuple

from app.features.prefill.detector import (
    DEFAULT_PREFILL_FIX_PROMPT,
    build_prefill_fallback_instruction,
    build_prefill_user_turn,
    extract_trailing_model_prefill,
    needs_model_turn_fix,
)
from app.services.gemini_payload import _guess_mime_type_from_url

_ALPHANUM = string.ascii_letters + string.digits


def _generate_thought_signature() -> str:
    """Google's documented fallback for imported tool history without a signature."""
    return "skip_thought_signature_validator"


def generate_secure_random_string(length: int) -> str:
    return "".join(secrets.choice(_ALPHANUM) for _ in range(length))


def apply_prefill_fix(
    contents: Optional[List[Dict[str, Any]]],
    model: str,
    *,
    fix_prompt: Optional[str] = None,
    log_fn: Optional[Callable[[str, str], Any]] = None,
) -> Optional[str]:
    """对以纯文本 model turn 结尾的 contents 应用 prefill 兼容补丁，返回 prefill 原文。"""
    prefill_ctx = extract_trailing_model_prefill(contents)
    if prefill_ctx is None:
        return None
    prefill_text, preceding_role, prefill_index = prefill_ctx
    prompt = fix_prompt or DEFAULT_PREFILL_FIX_PROMPT

    if preceding_role in ("user", "function"):
        contents.append(build_prefill_user_turn(prompt))
        if log_fn:
            log_fn("INFO", f"已追加 user turn 修复 prefill 兼容（{model}）")
    else:
        del contents[prefill_index]
        instruction = build_prefill_fallback_instruction(prefill_text)
        if contents and isinstance(contents[-1], dict) and contents[-1].get("role") == "user":
            contents[-1].setdefault("parts", []).append({"text": instruction})
        else:
            contents.append({"role": "user", "parts": [{"text": instruction}]})
        if log_fn:
            log_fn(
                "INFO",
                f"检测到畸形历史（model-only/连续 model），已按 JSON 兑底改写 prefill（{model}）",
            )
    return prefill_text


def _extract_leading_system_instruction(
    messages: List[Dict[str, Any]], use_system_prompt: bool
) -> Tuple[Optional[Dict[str, Any]], int]:
    if not use_system_prompt:
        return None, 0
    parts: List[str] = []
    count = 0
    for message in messages:
        if message.get("role") == "system" and isinstance(message.get("content"), str):
            parts.append(message["content"])
            count += 1
        else:
            break
    if not parts:
        return None, 0
    return {"parts": [{"text": "\n".join(parts)}]}, count


def _build_call_id_map(messages: List[Dict[str, Any]]) -> Dict[str, str]:
    mapping: Dict[str, str] = {}
    for message in messages:
        if not isinstance(message, dict):
            continue
        for tool_call in message.get("tool_calls") or []:
            if not isinstance(tool_call, dict):
                continue
            fn = tool_call.get("function")
            if isinstance(fn, dict) and tool_call.get("id") and fn.get("name"):
                mapping[tool_call["id"]] = fn["name"]
    return mapping


def _convert_assistant_tool_calls(message: Dict[str, Any]) -> List[Dict[str, Any]]:
    parts: List[Dict[str, Any]] = []
    content = message.get("content")
    if isinstance(content, str) and content:
        parts.append({"text": content})
    elif isinstance(content, list):
        for item in content:
            if isinstance(item, dict) and item.get("type") == "text" and item.get("text"):
                parts.append({"text": item["text"]})

    for tool_call in message.get("tool_calls") or []:
        if not isinstance(tool_call, dict):
            continue
        function_data = tool_call.get("function")
        if not isinstance(function_data, dict):
            continue
        function_name = function_data.get("name")
        if not function_name:
            continue
        arguments = function_data.get("arguments", {})
        if isinstance(arguments, str):
            try:
                arguments = json.loads(arguments) if arguments else {}
            except json.JSONDecodeError:
                arguments = {"raw_arguments": arguments}
        fc_part: Dict[str, Any] = {
            "functionCall": {
                "name": function_name,
                "args": arguments if isinstance(arguments, dict) else {},
            }
        }
        if tool_call.get("id"):
            fc_part["functionCall"]["id"] = tool_call["id"]
        extra_content = tool_call.get("extra_content") or {}
        google_extra = extra_content.get("google", {}) if isinstance(extra_content, dict) else {}
        thought_signature = (
            google_extra.get("thought_signature")
            or google_extra.get("thoughtSignature")
            or tool_call.get("thought_signature")
            or tool_call.get("thoughtSignature")
            or _generate_thought_signature()
        )
        fc_part["thoughtSignature"] = thought_signature
        parts.append(fc_part)
    return parts


def _convert_tool_message(
    message: Dict[str, Any], content: str, call_id_to_name: Dict[str, str]
) -> Optional[Dict[str, Any]]:
    tool_call_id = message.get("tool_call_id")
    function_name = message.get("name") or call_id_to_name.get(tool_call_id)
    if not function_name:
        return None
    response_part: Dict[str, Any] = {
        "functionResponse": {
            "name": function_name,
            "response": {"content": content},
        }
    }
    if tool_call_id:
        response_part["functionResponse"]["id"] = tool_call_id
    return {"role": "function", "parts": [response_part]}


def _convert_multimodal_parts(content: List[Any], errors: List[str]) -> List[Dict[str, Any]]:
    parts: List[Dict[str, Any]] = []
    for item in content:
        if not isinstance(item, dict):
            continue
        item_type = item.get("type")
        if item_type == "text":
            parts.append({"text": item.get("text")})
        elif item_type == "image_url":
            image_data = (item.get("image_url") or {}).get("url", "")
            if image_data.startswith("data:image/"):
                try:
                    mime_type = image_data.split(";")[0].split(":")[1]
                    base64_data = image_data.split(",")[1]
                    parts.append(
                        {"inline_data": {"mime_type": mime_type, "data": base64_data}}
                    )
                except (IndexError, ValueError):
                    errors.append(f"Invalid data URI for image: {image_data}")
            elif image_data.startswith(("http://", "https://")):
                file_data = {"file_uri": image_data}
                mime_type = _guess_mime_type_from_url(image_data)
                if mime_type:
                    file_data["mime_type"] = mime_type
                parts.append({"file_data": file_data})
            else:
                errors.append(f"Invalid image URL format for item: {item}")
    return parts


def _map_role(role: Optional[str]) -> Optional[str]:
    if role in ("user", "system", "developer"):
        return "user"
    if role == "assistant":
        return "model"
    return None


def _append_turn(history: List[Dict[str, Any]], role: str, parts: List[Dict[str, Any]]) -> None:
    if history and history[-1]["role"] == role:
        history[-1]["parts"].extend(parts)
    else:
        history.append({"role": role, "parts": parts})


def _merge_consecutive_turns(history: List[Dict[str, Any]]) -> List[Dict[str, Any]]:
    merged: List[Dict[str, Any]] = []
    for turn in history:
        if merged and merged[-1]["role"] == turn["role"]:
            merged[-1]["parts"].extend(turn["parts"])
        else:
            merged.append(turn)
    return merged


def convert_openai_messages(
    messages: List[Dict[str, Any]],
    *,
    use_system_prompt: bool = False,
    model: Optional[str] = None,
    skip_random_string: bool = False,
    search_config: Optional[Dict[str, Any]] = None,
    random_string_enabled: bool = False,
    random_string_length: int = 5,
    prefill_fix_enabled: bool = True,
    prefill_fix_prompt: Optional[str] = None,
    prefill_fix_models: Any = (),
    prefill_fix_exclude_models: Any = (),
    log_fn: Optional[Callable[[str, str], Any]] = None,
) -> Tuple[List[Dict[str, Any]], Optional[Dict[str, Any]], Optional[str]]:
    """将 OpenAI messages 列表转换为 (gemini_history, system_instruction, prefill_echo)。"""
    system_instruction, leading_system_count = _extract_leading_system_instruction(
        messages, use_system_prompt
    )
    call_id_to_name = _build_call_id_map(messages)

    gemini_history: List[Dict[str, Any]] = []
    errors: List[str] = []

    for i, message in enumerate(messages):
        if use_system_prompt and i < leading_system_count:
            continue
        role = message.get("role")
        content = message.get("content")

        if role == "assistant" and message.get("tool_calls"):
            parts = _convert_assistant_tool_calls(message)
            if parts:
                _append_turn(gemini_history, "model", parts)
                continue

        if isinstance(content, str):
            if role == "tool":
                tool_turn = _convert_tool_message(message, content, call_id_to_name)
                if tool_turn is not None:
                    gemini_history.append(tool_turn)
                continue
            role_to_use = _map_role(role)
            if role_to_use is None:
                errors.append(f"Invalid role: {role}")
                continue
            _append_turn(gemini_history, role_to_use, [{"text": content}])
        elif isinstance(content, list):
            parts = _convert_multimodal_parts(content, errors)
            if parts:
                role_to_use = _map_role(role)
                if role_to_use is None:
                    errors.append(f"Invalid role: {role}")
                    continue
                _append_turn(gemini_history, role_to_use, parts)

    if errors:
        raise ValueError("; ".join(errors))

    gemini_history = _merge_consecutive_turns(gemini_history)
    has_tool_history = any(
        "functionCall" in part or "functionResponse" in part
        for turn in gemini_history
        for part in turn["parts"]
    )

    if search_config and search_config.get("search_mode") and model and model.endswith("-search"):
        gemini_history.insert(
            len(gemini_history) - 2,
            {"role": "user", "parts": [{"text": search_config.get("search_prompt", "")}]},
        )

    if random_string_enabled and not skip_random_string and not has_tool_history:
        gemini_history.insert(
            1,
            {"role": "user", "parts": [{"text": generate_secure_random_string(random_string_length)}]},
        )
        gemini_history.insert(
            len(gemini_history) - 1,
            {"role": "user", "parts": [{"text": generate_secure_random_string(random_string_length)}]},
        )
        if log_fn:
            log_fn("INFO", "伪装消息成功")

    prefill_echo = None
    if (
        prefill_fix_enabled
        and model
        and gemini_history
        and needs_model_turn_fix(
            model,
            extra_include=prefill_fix_models or (),
            exclude=prefill_fix_exclude_models or (),
        )
    ):
        prefill_echo = apply_prefill_fix(
            gemini_history, model, fix_prompt=prefill_fix_prompt, log_fn=log_fn
        )

    return gemini_history, system_instruction, prefill_echo
