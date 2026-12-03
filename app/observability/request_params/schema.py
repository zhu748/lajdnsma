"""请求参数提取共享模式、标量归一化与合并原语（纯标准库，零外部依赖）。"""
from __future__ import annotations

import math
from typing import Any


def protocol_label_from_path(path: str = "", source_protocol: str | None = None) -> str:
    if source_protocol:
        low = str(source_protocol).strip().lower()
        mapped = {
            "responses": "Responses",
            "claude": "Claude",
            "gemini": "Gemini",
            "embedding": "Embedding",
            "chat": "Chat",
        }.get(low)
        if mapped:
            return mapped
    path = str(path or "")
    if "/responses" in path:
        return "Responses"
    if "/messages" in path:
        return "Claude"
    if "/models/" in path:
        return "Gemini"
    if "embedding" in path or "/vector/" in path:
        return "Embedding"
    return "Chat"


def _int_or_none(value: Any) -> int | None:
    if isinstance(value, bool) or value is None:
        return None
    if isinstance(value, int):
        return value
    if isinstance(value, float) and math.isfinite(value) and value.is_integer():
        return int(value)
    return None


def _pos_int_or_none(value: Any) -> int | None:
    iv = _int_or_none(value)
    return iv if iv is not None and iv > 0 else None


def _num_or_none(value: Any) -> int | float | None:
    if isinstance(value, bool) or value is None:
        return None
    if isinstance(value, int):
        return value
    if isinstance(value, float) and math.isfinite(value):
        return round(value, 4)
    return None


def _bool_or_none(value: Any) -> bool | None:
    return value if isinstance(value, bool) else None


def _clean_level(value: Any) -> str | None:
    if not isinstance(value, str):
        return None
    cleaned = value.strip().lower()
    return cleaned or None


def _extract_api_version(path: str) -> str | None:
    for ver in ("v1beta", "v1alpha", "v1"):
        if f"/{ver}/models/" in path:
            return ver
    return None


def _extract_gemini_model_from_path(path: str) -> str:
    if "/models/" not in path:
        return ""
    return path.split("/models/", 1)[-1].split(":", 1)[0].strip()


def _count_images_in_content(content: Any) -> int:
    if not isinstance(content, list):
        return 0
    total = 0
    for part in content:
        if not isinstance(part, dict):
            continue
        ptype = part.get("type")
        if ptype in {"image_url", "input_image", "image"} or "image_url" in part:
            total += 1
        elif "inlineData" in part or "inline_data" in part:
            inline = part.get("inlineData") or part.get("inline_data")
            if isinstance(inline, dict) and str(
                inline.get("mimeType") or inline.get("mime_type") or ""
            ).startswith("image/"):
                total += 1
        elif "fileData" in part or "file_data" in part:
            fd = part.get("fileData") or part.get("file_data")
            if isinstance(fd, dict) and str(
                fd.get("mimeType") or fd.get("mime_type") or ""
            ).startswith("image/"):
                total += 1
    return total


def _normalize_tool_choice(choice: Any) -> str | None:
    if choice is None:
        return None
    if isinstance(choice, str):
        val = choice.strip().lower()
        return val or None
    if isinstance(choice, dict):
        ctype = str(choice.get("type") or "").strip().lower()
        if ctype in {"auto", "none", "required", "any"}:
            return ctype
        if ctype == "function":
            fn = choice.get("function") if isinstance(choice.get("function"), dict) else {}
            name = fn.get("name") or choice.get("name")
            return f"function:{name}" if isinstance(name, str) and name else "function"
        if ctype == "tool":
            name = choice.get("name")
            return f"tool:{name}" if isinstance(name, str) and name else "tool"
        if ctype == "function_calling_config" or "mode" in choice:
            mode = str(choice.get("mode") or "").strip().lower()
            allowed = choice.get("allowed_function_names") or choice.get("allowedFunctionNames")
            if mode and isinstance(allowed, list) and allowed:
                return f"{mode}({len(allowed)})"
            return mode or None
    return None


def _normalize_response_format(value: Any) -> str | None:
    if value is None:
        return None
    if isinstance(value, str):
        v = value.strip()
        return v or None
    if isinstance(value, dict):
        if "format" in value and isinstance(value.get("format"), dict):
            return _normalize_response_format(value["format"])
        rtype = value.get("type")
        if isinstance(rtype, str) and rtype.strip():
            return rtype.strip()
    return None


def _count_stop_sequences(stop: Any) -> int | None:
    if stop is None:
        return None
    if isinstance(stop, str):
        return 1 if stop else 0
    if isinstance(stop, (list, tuple)):
        return len(stop)
    return None


def _build_effective_thinking(
    level: str | None,
    budget: int | None,
    include_thoughts: bool | None,
    thinking_source: str | None,
) -> dict[str, Any]:
    eff: dict[str, Any] = {}
    if level:
        eff["level"] = level
        eff["mode"] = "level"
        eff["enabled"] = True
    elif budget is not None:
        eff["budget"] = budget
        eff["mode"] = "off" if budget == 0 else "dynamic" if budget == -1 else "budget"
        eff["enabled"] = budget != 0
    if include_thoughts is not None:
        eff["include_thoughts"] = include_thoughts
    if thinking_source:
        eff["source"] = thinking_source
    return eff


def _extract_gemini_generation_fields(
    gen: dict[str, Any], out: dict[str, Any], *, record_requested_max: bool = False
) -> None:
    """从 Gemini camelCase / snake_case generationConfig 提取通用采样与上限字段。"""
    max_out = _pos_int_or_none(gen.get("maxOutputTokens") or gen.get("max_output_tokens"))
    if max_out is not None:
        if record_requested_max:
            out["requested_max_output_tokens"] = max_out
        out["max_output_tokens"] = max_out

    for src_key, dst_key in (
        ("temperature", "temperature"),
        ("topP", "top_p"),
        ("top_p", "top_p"),
        ("topK", "top_k"),
        ("top_k", "top_k"),
        ("presencePenalty", "presence_penalty"),
        ("presence_penalty", "presence_penalty"),
        ("frequencyPenalty", "frequency_penalty"),
        ("frequency_penalty", "frequency_penalty"),
    ):
        val = _num_or_none(gen.get(src_key))
        if val is not None:
            out[dst_key] = val

    cand = _pos_int_or_none(gen.get("candidateCount") or gen.get("candidate_count"))
    if cand is not None:
        out["candidate_count"] = cand
    seed = _int_or_none(gen.get("seed"))
    if seed is not None:
        out["seed"] = seed
    stop_cnt = _count_stop_sequences(gen.get("stopSequences") or gen.get("stop_sequences"))
    if stop_cnt is not None:
        out["stop_count"] = stop_cnt
    mime = gen.get("responseMimeType") or gen.get("response_mime_type")
    schema = (
        gen.get("responseJsonSchema")
        or gen.get("response_json_schema")
        or gen.get("responseSchema")
    )
    if isinstance(mime, str) and mime:
        out["response_format"] = "json_schema" if schema is not None else mime


def _extract_gemini_tools_and_config(container: dict[str, Any], out: dict[str, Any]) -> None:
    tools = container.get("tools") or []
    if isinstance(tools, list):
        fn_count = 0
        for tool in tools:
            if isinstance(tool, dict):
                if "googleSearch" in tool or "google_search" in tool:
                    out["search_enabled"] = True
                decls = tool.get("functionDeclarations") or tool.get("function_declarations") or []
            else:
                if getattr(tool, "google_search", None) is not None:
                    out["search_enabled"] = True
                decls = getattr(tool, "function_declarations", None) or []
            if isinstance(decls, list):
                fn_count += len(decls)
        if fn_count:
            out["tools_count"] = fn_count

    tcfg = container.get("toolConfig") or container.get("tool_config")
    if isinstance(tcfg, dict):
        fcfg = tcfg.get("functionCallingConfig") or tcfg.get("function_calling_config")
        tc_norm = _normalize_tool_choice(fcfg)
        if tc_norm:
            out["tool_choice"] = tc_norm


def format_thinking_label(thinking: dict | None) -> str:
    if not isinstance(thinking, dict) or not thinking:
        return ""
    mode = thinking.get("mode")
    level = _clean_level(thinking.get("level"))
    budget = _int_or_none(thinking.get("budget"))
    enabled = thinking.get("enabled")

    if mode == "unsupported":
        return "不支持思考"
    if level:
        return f"等级 {level}"
    if budget is not None:
        if budget == 0:
            return "关闭 (0)"
        if budget == -1:
            return "动态 (-1)"
        return f"预算 {budget:,}"
    if enabled is False:
        return "关闭"
    if mode == "default":
        return "模型默认"
    if enabled is True:
        return "已启用"
    return ""


def _compute_thinking_label(params: dict) -> str:
    for key in ("effective_thinking", "requested_thinking"):
        section = params.get(key)
        if isinstance(section, dict) and section:
            label = format_thinking_label(section)
            if label:
                return label
    return ""


def default_request_params(path: str = "") -> dict:
    return {
        "protocol": protocol_label_from_path(path),
        "api_version": _extract_api_version(path),
        "stream_requested": (
            True
            if ":streamGenerateContent" in path
            else False
            if ":generateContent" in path
            else None
        ),
        "message_count": None,
        "has_system_prompt": None,
        "image_count": 0,
        "cache_key_prefix": None,
        "requested_max_output_tokens": None,
        "max_output_tokens": None,
        "requested_thinking": {},
        "effective_thinking": {},
        "thinking_label": "",
        "temperature": None,
        "top_p": None,
        "top_k": None,
        "candidate_count": None,
        "seed": None,
        "stop_count": None,
        "presence_penalty": None,
        "frequency_penalty": None,
        "response_format": None,
        "tools_count": 0,
        "tool_choice": None,
        "parallel_tool_calls": None,
        "search_enabled": False,
        "prefill_fixed": False,
    }


def _dict_merge(target: dict, patch: dict) -> dict:
    for key, value in patch.items():
        if value is None:
            continue
        if isinstance(value, dict):
            if not value:
                continue
            existing = target.get(key)
            if isinstance(existing, dict):
                merged_sub = dict(existing)
                _dict_merge(merged_sub, value)
                target[key] = merged_sub
            else:
                target[key] = dict(value)
        else:
            target[key] = value
    return target


def merge_request_params(base: dict | None, updates: dict | None) -> dict:
    result = dict(base) if isinstance(base, dict) else default_request_params()
    if not isinstance(updates, dict) or not updates:
        result["thinking_label"] = _compute_thinking_label(result)
        return result

    for key, value in updates.items():
        if key == "requested_thinking" and isinstance(value, dict):
            if value:
                existing = dict(result.get("requested_thinking") or {})
                _dict_merge(existing, value)
                result["requested_thinking"] = existing
        elif key == "effective_thinking" and isinstance(value, dict):
            if value:
                result["effective_thinking"] = {k: v for k, v in value.items() if v is not None}
        elif key in {"search_enabled", "prefill_fixed"}:
            result[key] = bool(result.get(key)) or bool(value)
        elif key == "image_count":
            if isinstance(value, int) and not isinstance(value, bool):
                result[key] = max(int(result.get(key) or 0), value)
        elif key == "tools_count":
            if isinstance(value, int) and not isinstance(value, bool) and (
                value > 0 or not result.get(key)
            ):
                result[key] = value
        elif key in {"presence_penalty", "frequency_penalty"}:
            num = _num_or_none(value)
            if num is not None and (num != 0 or result.get(key) is not None):
                result[key] = num
        elif key == "requested_max_output_tokens":
            iv = _pos_int_or_none(value)
            if iv is not None and result.get("requested_max_output_tokens") is None:
                result["requested_max_output_tokens"] = iv
        elif key == "max_output_tokens":
            iv = _pos_int_or_none(value)
            if iv is not None:
                result["max_output_tokens"] = iv
                if result.get("requested_max_output_tokens") is None:
                    result["requested_max_output_tokens"] = iv
        elif value is not None:
            result[key] = value

    if (
        result.get("max_output_tokens") is None
        and result.get("requested_max_output_tokens") is not None
    ):
        result["max_output_tokens"] = result["requested_max_output_tokens"]

    result["thinking_label"] = _compute_thinking_label(result)
    return result
