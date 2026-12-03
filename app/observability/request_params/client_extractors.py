"""客户端入站请求参数提取（按协议拆分为独立小函数，降低圈复杂度）。"""
from __future__ import annotations

from typing import Any

from app.observability.request_params.schema import (
    _bool_or_none,
    _clean_level,
    _count_images_in_content,
    _count_stop_sequences,
    _extract_api_version,
    _extract_gemini_generation_fields,
    _extract_gemini_model_from_path,
    _extract_gemini_tools_and_config,
    _int_or_none,
    _normalize_response_format,
    _normalize_tool_choice,
    _num_or_none,
    _pos_int_or_none,
    protocol_label_from_path,
)


def _extract_embedding_params(body: dict[str, Any], out: dict[str, Any]) -> dict[str, Any]:
    inp = body.get("input")
    items = body.get("items")
    if isinstance(inp, str):
        out["message_count"] = 1
    elif isinstance(inp, list):
        out["message_count"] = len(inp)
    elif isinstance(items, list):
        out["message_count"] = len(items)
    enc = body.get("encoding_format")
    if isinstance(enc, str) and enc:
        out["response_format"] = enc
    return out


def _extract_gemini_client_params(body: dict[str, Any], out: dict[str, Any]) -> dict[str, Any]:
    contents = body.get("contents")
    if isinstance(contents, list):
        out["message_count"] = len(contents)
        out["image_count"] = sum(
            _count_images_in_content(c.get("parts"))
            for c in contents
            if isinstance(c, dict)
        )
    if body.get("systemInstruction") or body.get("system_instruction"):
        out["has_system_prompt"] = True

    gen = body.get("generationConfig")
    if isinstance(gen, dict):
        _extract_gemini_generation_fields(gen, out, record_requested_max=True)
        tc = gen.get("thinkingConfig") or gen.get("thinking_config")
        if isinstance(tc, dict) and tc:
            level = _clean_level(tc.get("thinkingLevel") or tc.get("thinking_level"))
            budget = _int_or_none(
                tc.get("thinkingBudget") if "thinkingBudget" in tc else tc.get("thinking_budget")
            )
            inc = _bool_or_none(
                tc.get("includeThoughts") if "includeThoughts" in tc else tc.get("include_thoughts")
            )
            req_think: dict[str, Any] = {"raw_field": "thinkingConfig"}
            if level:
                req_think["level"] = level
                req_think["enabled"] = True
            if budget is not None:
                req_think["budget"] = budget
                req_think["enabled"] = budget != 0
            if inc is not None:
                req_think["include_thoughts"] = inc
            out["requested_thinking"] = req_think

    _extract_gemini_tools_and_config(body, out)
    return out


def _extract_responses_client_params(body: dict[str, Any], out: dict[str, Any]) -> None:
    inp = body.get("input")
    has_sys = bool(body.get("instructions"))
    img_count = 0
    if isinstance(inp, str):
        out["message_count"] = 1
    elif isinstance(inp, list):
        out["message_count"] = len(inp)
        for item in inp:
            if not isinstance(item, dict):
                continue
            if item.get("role") in {"system", "developer"}:
                has_sys = True
            if item.get("type") in {"input_image", "image_url"}:
                img_count += 1
            else:
                img_count += _count_images_in_content(item.get("content"))
    if has_sys:
        out["has_system_prompt"] = True
    if img_count:
        out["image_count"] = img_count

    max_out = _pos_int_or_none(
        body.get("max_output_tokens")
        or body.get("max_completion_tokens")
        or body.get("max_tokens")
    )
    if max_out is not None:
        out["requested_max_output_tokens"] = max_out
        out["max_output_tokens"] = max_out

    if fmt := _normalize_response_format(body.get("text")):
        out["response_format"] = fmt

    reasoning = body.get("reasoning")
    if isinstance(reasoning, dict) and reasoning:
        req_think: dict[str, Any] = {"raw_field": "reasoning.effort"}
        effort = _clean_level(reasoning.get("effort"))
        if effort:
            req_think["level"] = effort
            req_think["enabled"] = effort not in {"none", "off", "disabled"}
        if reasoning.get("summary") is not None:
            req_think["include_thoughts"] = True
        if len(req_think) > 1:
            out["requested_thinking"] = req_think


def _extract_chat_thinking_fields(source_get) -> dict[str, Any]:
    req_think: dict[str, Any] = {}
    effort = _clean_level(source_get("reasoning_effort"))
    budget = _int_or_none(source_get("thinking_budget"))
    enable_th = _bool_or_none(source_get("enable_thinking"))
    expose = _bool_or_none(source_get("expose_reasoning"))
    if effort:
        req_think["level"] = effort
        req_think["enabled"] = effort not in {"none", "off", "disabled"}
        req_think["raw_field"] = "reasoning_effort"
    if budget is not None:
        req_think["budget"] = budget
        req_think["enabled"] = budget != 0
        req_think["raw_field"] = "thinking_budget"
    if enable_th is not None:
        req_think.setdefault("enabled", enable_th)
        req_think.setdefault("raw_field", "enable_thinking")
    if expose is not None:
        req_think["include_thoughts"] = expose
    return req_think


def _extract_chat_or_claude_client_params(
    body: dict[str, Any], out: dict[str, Any], protocol: str
) -> None:
    messages = body.get("messages")
    has_sys = bool(body.get("system")) if protocol == "Claude" else False
    img_count = 0
    if isinstance(messages, list):
        out["message_count"] = len(messages)
        for msg in messages:
            if not isinstance(msg, dict):
                continue
            if msg.get("role") in {"system", "developer"}:
                has_sys = True
            img_count += _count_images_in_content(msg.get("content"))
    if has_sys:
        out["has_system_prompt"] = True
    if img_count:
        out["image_count"] = img_count

    max_out = _pos_int_or_none(
        body.get("max_completion_tokens")
        or body.get("max_tokens")
        or body.get("max_output_tokens")
    )
    if max_out is not None:
        out["requested_max_output_tokens"] = max_out
        out["max_output_tokens"] = max_out

    if fmt := _normalize_response_format(body.get("response_format")):
        out["response_format"] = fmt

    if protocol == "Claude":
        thinking = body.get("thinking")
        if isinstance(thinking, dict) and thinking:
            ttype = _clean_level(thinking.get("type"))
            budget = _int_or_none(thinking.get("budget_tokens"))
            req_think: dict[str, Any] = {"raw_field": "thinking"}
            if ttype == "enabled":
                req_think["enabled"] = True
                if budget is not None:
                    req_think["budget"] = budget
            elif ttype == "disabled":
                req_think["enabled"] = False
                req_think["budget"] = 0
            if len(req_think) > 1:
                out["requested_thinking"] = req_think
    else:
        req_think = _extract_chat_thinking_fields(body.get)
        if req_think:
            out["requested_thinking"] = req_think


def _extract_common_openai_params(
    body: dict[str, Any], out: dict[str, Any], model: str
) -> None:
    for key in ("temperature", "top_p", "top_k", "presence_penalty", "frequency_penalty"):
        if key in body:
            val = _num_or_none(body.get(key))
            if val is not None:
                out[key] = val

    if (cand := _pos_int_or_none(body.get("n"))) is not None:
        out["candidate_count"] = cand
    if (seed := _int_or_none(body.get("seed"))) is not None:
        out["seed"] = seed
    stop_raw = body.get("stop") if "stop" in body else body.get("stop_sequences")
    if (stop_cnt := _count_stop_sequences(stop_raw)) is not None:
        out["stop_count"] = stop_cnt

    if isinstance(body.get("tools"), list) and body["tools"]:
        out["tools_count"] = len(body["tools"])
    tc_raw = body.get("tool_choice")
    if tc_norm := _normalize_tool_choice(tc_raw):
        out["tool_choice"] = tc_norm
    if isinstance(body.get("parallel_tool_calls"), bool):
        out["parallel_tool_calls"] = body["parallel_tool_calls"]
    elif isinstance(tc_raw, dict) and isinstance(tc_raw.get("disable_parallel_tool_use"), bool):
        out["parallel_tool_calls"] = not tc_raw["disable_parallel_tool_use"]

    if model and not out.get("requested_thinking"):
        low_model = model.lower()
        if low_model.endswith("-nothinking"):
            out["requested_thinking"] = {"enabled": False, "budget": 0, "raw_field": "suffix"}
        elif low_model.endswith("-max"):
            out["requested_thinking"] = {"enabled": True, "level": "high", "raw_field": "suffix"}


def extract_client_request_params(body: Any, path: str = "") -> dict:
    """从客户端原始 JSON 请求体提取元信息，兼容 Chat / Responses / Claude / Gemini / Embedding。"""
    if not isinstance(body, dict):
        return {}

    protocol = protocol_label_from_path(path)
    out: dict[str, Any] = {"protocol": protocol}
    if api_ver := _extract_api_version(path):
        out["api_version"] = api_ver

    model = (
        body.get("model")
        if isinstance(body.get("model"), str)
        else _extract_gemini_model_from_path(path)
    )
    if "stream" in body and isinstance(body.get("stream"), bool):
        out["stream_requested"] = body["stream"]
    elif ":streamGenerateContent" in path:
        out["stream_requested"] = True
    elif ":generateContent" in path:
        out["stream_requested"] = False

    if model and model.lower().endswith("-search"):
        out["search_enabled"] = True

    if protocol == "Embedding":
        return _extract_embedding_params(body, out)
    if protocol == "Gemini":
        return _extract_gemini_client_params(body, out)

    if protocol == "Responses":
        _extract_responses_client_params(body, out)
    else:
        _extract_chat_or_claude_client_params(body, out, protocol)

    _extract_common_openai_params(body, out, model or "")
    return out


def extract_request_object_params(request: Any) -> dict:
    """从 Pydantic / adapter 请求对象补全元信息（兼容超过 256KB 的大请求体）。"""
    if request is None:
        return {}
    if getattr(request, "format_type", None) == "gemini" and getattr(request, "payload", None) is not None:
        payload = request.payload
        try:
            body = payload.model_dump(exclude_none=True, by_alias=True)
        except Exception:
            body = {}
        body["stream"] = bool(getattr(request, "stream", False))
        if getattr(request, "model", None):
            body["model"] = request.model
        ver = getattr(request, "api_version", None)
        action = "streamGenerateContent" if body["stream"] else "generateContent"
        path = f"/{ver or 'v1beta'}/models/{getattr(request, 'model', '')}:{action}"
        res = extract_client_request_params(body, path)
        if ver:
            res["api_version"] = ver
        return res

    source_proto = getattr(request, "source_protocol", None)
    proto = protocol_label_from_path("", source_protocol=source_proto) if source_proto else "Chat"
    out: dict[str, Any] = {"protocol": proto}
    model = getattr(request, "model", "") or ""
    if model.lower().endswith("-search"):
        out["search_enabled"] = True
    if getattr(request, "stream", None) is not None:
        out["stream_requested"] = bool(request.stream)

    messages = getattr(request, "messages", None)
    if isinstance(messages, list):
        out["message_count"] = len(messages)
        has_sys = False
        imgs = 0
        for m in messages:
            role = m.get("role") if isinstance(m, dict) else getattr(m, "role", None)
            content = m.get("content") if isinstance(m, dict) else getattr(m, "content", None)
            if role in {"system", "developer"}:
                has_sys = True
            imgs += _count_images_in_content(content)
        if has_sys:
            out["has_system_prompt"] = True
        if imgs:
            out["image_count"] = imgs

    if (max_tok := _pos_int_or_none(getattr(request, "max_tokens", None))) is not None:
        out["requested_max_output_tokens"] = max_tok
        out["max_output_tokens"] = max_tok

    for attr in ("temperature", "top_p", "top_k", "presence_penalty", "frequency_penalty"):
        val = _num_or_none(getattr(request, attr, None))
        if val is not None:
            out[attr] = val

    if (n_val := _pos_int_or_none(getattr(request, "n", None))) is not None:
        out["candidate_count"] = n_val
    if (seed := _int_or_none(getattr(request, "seed", None))) is not None:
        out["seed"] = seed
    if (stop_cnt := _count_stop_sequences(getattr(request, "stop", None))) is not None:
        out["stop_count"] = stop_cnt
    if fmt := _normalize_response_format(getattr(request, "response_format", None)):
        out["response_format"] = fmt

    tools = getattr(request, "tools", None)
    if isinstance(tools, list) and tools:
        out["tools_count"] = len(tools)
    if tc_norm := _normalize_tool_choice(getattr(request, "tool_choice", None)):
        out["tool_choice"] = tc_norm
    if isinstance(getattr(request, "parallel_tool_calls", None), bool):
        out["parallel_tool_calls"] = request.parallel_tool_calls

    req_think = _extract_chat_thinking_fields(lambda k: getattr(request, k, None))
    if req_think:
        out["requested_thinking"] = req_think
    return out
