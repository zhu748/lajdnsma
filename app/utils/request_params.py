"""请求生成参数与上下文元数据提取工具（全协议适配，零正文内容、零密钥）。

提取客户端入站参数与发往上游的实际生效配置：
- 思考强度配置：reasoning_effort / thinking_budget / thinking.budget_tokens / thinkingLevel / includeThoughts / 覆盖决策来源
- 输出上限与采样：max_tokens / max_completion_tokens / max_output_tokens / maxOutputTokens / temperature / top_p / top_k / seed / n
- 输入形态与能力：protocol / api_version / stream_requested / message_count / has_system_prompt / image_count / tools_count / tool_choice / parallel_tool_calls / search_enabled / prefill_fixed / response_format / cache_key_prefix
"""

import math
from typing import Any


def protocol_label_from_path(path: str = "", source_protocol: str | None = None) -> str:
    if source_protocol:
        low = str(source_protocol).strip().lower()
        if low == "responses":
            return "Responses"
        if low == "claude":
            return "Claude"
        if low == "gemini":
            return "Gemini"
        if low == "embedding":
            return "Embedding"
        if low == "chat":
            return "Chat"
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
    model = path.split("/models/", 1)[-1].split(":", 1)[0].strip()
    return model


def _count_images_in_content(content: Any) -> int:
    if isinstance(content, list):
        total = 0
        for part in content:
            if not isinstance(part, dict):
                continue
            ptype = part.get("type")
            if ptype in {"image_url", "input_image", "image"}:
                total += 1
            elif "inlineData" in part or "inline_data" in part:
                inline = part.get("inlineData") or part.get("inline_data")
                if isinstance(inline, dict) and str(inline.get("mimeType") or inline.get("mime_type") or "").startswith("image/"):
                    total += 1
            elif "fileData" in part or "file_data" in part:
                fd = part.get("fileData") or part.get("file_data")
                if isinstance(fd, dict) and str(fd.get("mimeType") or fd.get("mime_type") or "").startswith("image/"):
                    total += 1
            elif "image_url" in part:
                total += 1
        return total
    return 0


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
    eff = params.get("effective_thinking")
    if isinstance(eff, dict) and eff:
        label = format_thinking_label(eff)
        if label:
            return label
    req = params.get("requested_thinking")
    if isinstance(req, dict) and req:
        label = format_thinking_label(req)
        if label:
            return label
    return ""


def default_request_params(path: str = "") -> dict:
    return {
        "protocol": protocol_label_from_path(path),
        "api_version": _extract_api_version(path),
        "stream_requested": (
            True if ":streamGenerateContent" in path else False if ":generateContent" in path else None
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
            # 实际生效配置以最后一次真实构建为准（如覆盖、防呆换算或模型默认覆盖掉先前值）
            if value:
                result["effective_thinking"] = {k: v for k, v in value.items() if v is not None}
        elif key in {"search_enabled", "prefill_fixed"}:
            result[key] = bool(result.get(key)) or bool(value)
        elif key == "image_count":
            if isinstance(value, int) and not isinstance(value, bool):
                result[key] = max(int(result.get(key) or 0), value)
        elif key == "tools_count":
            if isinstance(value, int) and not isinstance(value, bool) and (value > 0 or not result.get(key)):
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

    if result.get("max_output_tokens") is None and result.get("requested_max_output_tokens") is not None:
        result["max_output_tokens"] = result["requested_max_output_tokens"]

    result["thinking_label"] = _compute_thinking_label(result)
    return result


def extract_client_request_params(body: Any, path: str = "") -> dict:
    """从客户端原始 JSON 请求体提取元信息，兼容 Chat / Responses / Claude / Gemini / Embedding。"""
    if not isinstance(body, dict):
        return {}

    protocol = protocol_label_from_path(path)
    out: dict[str, Any] = {
        "protocol": protocol,
    }
    api_ver = _extract_api_version(path)
    if api_ver:
        out["api_version"] = api_ver

    model = body.get("model") if isinstance(body.get("model"), str) else _extract_gemini_model_from_path(path)
    if "stream" in body and isinstance(body.get("stream"), bool):
        out["stream_requested"] = body["stream"]
    elif ":streamGenerateContent" in path:
        out["stream_requested"] = True
    elif ":generateContent" in path:
        out["stream_requested"] = False

    if model and model.lower().endswith("-search"):
        out["search_enabled"] = True

    if protocol == "Embedding":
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

    if protocol == "Gemini":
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
            max_out = _pos_int_or_none(gen.get("maxOutputTokens") or gen.get("max_output_tokens"))
            if max_out is not None:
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
            schema = gen.get("responseJsonSchema") or gen.get("response_json_schema") or gen.get("responseSchema")
            if isinstance(mime, str) and mime:
                out["response_format"] = "json_schema" if schema is not None else mime

            tc = gen.get("thinkingConfig") or gen.get("thinking_config")
            if isinstance(tc, dict) and tc:
                level = _clean_level(tc.get("thinkingLevel") or tc.get("thinking_level"))
                budget = _int_or_none(tc.get("thinkingBudget") if "thinkingBudget" in tc else tc.get("thinking_budget"))
                inc = _bool_or_none(tc.get("includeThoughts") if "includeThoughts" in tc else tc.get("include_thoughts"))
                req_think = {"raw_field": "thinkingConfig"}
                if level:
                    req_think["level"] = level
                    req_think["enabled"] = True
                if budget is not None:
                    req_think["budget"] = budget
                    req_think["enabled"] = budget != 0
                if inc is not None:
                    req_think["include_thoughts"] = inc
                out["requested_thinking"] = req_think

        tools = body.get("tools")
        if isinstance(tools, list):
            fn_count = 0
            for tool in tools:
                if not isinstance(tool, dict):
                    continue
                if "googleSearch" in tool or "google_search" in tool:
                    out["search_enabled"] = True
                decls = tool.get("functionDeclarations") or tool.get("function_declarations") or []
                if isinstance(decls, list):
                    fn_count += len(decls)
            if fn_count:
                out["tools_count"] = fn_count

        tcfg = body.get("toolConfig") or body.get("tool_config")
        if isinstance(tcfg, dict):
            fcfg = tcfg.get("functionCallingConfig") or tcfg.get("function_calling_config")
            if isinstance(fcfg, dict):
                tc_label = _normalize_tool_choice(fcfg)
                if tc_label:
                    out["tool_choice"] = tc_label
        return out

    # Chat / Responses / Claude
    if protocol == "Responses":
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

        max_out = _pos_int_or_none(body.get("max_output_tokens") or body.get("max_completion_tokens") or body.get("max_tokens"))
        if max_out is not None:
            out["requested_max_output_tokens"] = max_out
            out["max_output_tokens"] = max_out

        fmt = _normalize_response_format(body.get("text"))
        if fmt:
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
    else:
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
            body.get("max_completion_tokens") or body.get("max_tokens") or body.get("max_output_tokens")
        )
        if max_out is not None:
            out["requested_max_output_tokens"] = max_out
            out["max_output_tokens"] = max_out

        fmt = _normalize_response_format(body.get("response_format"))
        if fmt:
            out["response_format"] = fmt

        if protocol == "Claude":
            thinking = body.get("thinking")
            if isinstance(thinking, dict) and thinking:
                ttype = _clean_level(thinking.get("type"))
                budget = _int_or_none(thinking.get("budget_tokens"))
                req_think = {"raw_field": "thinking"}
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
            req_think = {}
            effort = _clean_level(body.get("reasoning_effort"))
            budget = _int_or_none(body.get("thinking_budget"))
            enable_th = _bool_or_none(body.get("enable_thinking"))
            expose = _bool_or_none(body.get("expose_reasoning"))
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
            if req_think:
                out["requested_thinking"] = req_think

    # Common OpenAI / Claude parameters
    for src_key, dst_key in (
        ("temperature", "temperature"),
        ("top_p", "top_p"),
        ("top_k", "top_k"),
        ("presence_penalty", "presence_penalty"),
        ("frequency_penalty", "frequency_penalty"),
    ):
        if src_key in body:
            val = _num_or_none(body.get(src_key))
            if val is not None:
                out[dst_key] = val

    cand = _pos_int_or_none(body.get("n"))
    if cand is not None:
        out["candidate_count"] = cand
    seed = _int_or_none(body.get("seed"))
    if seed is not None:
        out["seed"] = seed
    stop_cnt = _count_stop_sequences(body.get("stop") if "stop" in body else body.get("stop_sequences"))
    if stop_cnt is not None:
        out["stop_count"] = stop_cnt

    if isinstance(body.get("tools"), list) and body["tools"]:
        out["tools_count"] = len(body["tools"])
    tc_raw = body.get("tool_choice")
    tc_norm = _normalize_tool_choice(tc_raw)
    if tc_norm:
        out["tool_choice"] = tc_norm
    if isinstance(body.get("parallel_tool_calls"), bool):
        out["parallel_tool_calls"] = body["parallel_tool_calls"]
    elif isinstance(tc_raw, dict) and isinstance(tc_raw.get("disable_parallel_tool_use"), bool):
        out["parallel_tool_calls"] = not tc_raw["disable_parallel_tool_use"]

    # Vertex 模型后缀快速提示（客户端直传后缀时）
    if model:
        low_model = model.lower()
        if low_model.endswith("-nothinking") and not out.get("requested_thinking"):
            out["requested_thinking"] = {"enabled": False, "budget": 0, "raw_field": "suffix"}
        elif low_model.endswith("-max") and not out.get("requested_thinking"):
            out["requested_thinking"] = {"enabled": True, "level": "high", "raw_field": "suffix"}

    return out


def extract_request_object_params(request: Any) -> dict:
    """从 Pydantic / adapter 请求对象补全元信息（兼容超过 256KB 的大请求体）。"""
    if request is None:
        return {}
    # Gemini native AIRequest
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
        path = f"/{ver or 'v1beta'}/models/{getattr(request, 'model', '')}:{'streamGenerateContent' if body['stream'] else 'generateContent'}"
        res = extract_client_request_params(body, path)
        if ver:
            res["api_version"] = ver
        return res

    # ChatCompletionRequest / OpenAIRequest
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

    max_tok = _pos_int_or_none(getattr(request, "max_tokens", None))
    if max_tok is not None:
        out["requested_max_output_tokens"] = max_tok
        out["max_output_tokens"] = max_tok

    for attr, dst in (
        ("temperature", "temperature"),
        ("top_p", "top_p"),
        ("top_k", "top_k"),
        ("presence_penalty", "presence_penalty"),
        ("frequency_penalty", "frequency_penalty"),
    ):
        val = _num_or_none(getattr(request, attr, None))
        if val is not None:
            out[dst] = val

    n_val = _pos_int_or_none(getattr(request, "n", None))
    if n_val is not None:
        out["candidate_count"] = n_val
    seed = _int_or_none(getattr(request, "seed", None))
    if seed is not None:
        out["seed"] = seed
    stop_cnt = _count_stop_sequences(getattr(request, "stop", None))
    if stop_cnt is not None:
        out["stop_count"] = stop_cnt
    fmt = _normalize_response_format(getattr(request, "response_format", None))
    if fmt:
        out["response_format"] = fmt

    tools = getattr(request, "tools", None)
    if isinstance(tools, list) and tools:
        out["tools_count"] = len(tools)
    tc_norm = _normalize_tool_choice(getattr(request, "tool_choice", None))
    if tc_norm:
        out["tool_choice"] = tc_norm
    if isinstance(getattr(request, "parallel_tool_calls", None), bool):
        out["parallel_tool_calls"] = request.parallel_tool_calls

    req_think = {}
    effort = _clean_level(getattr(request, "reasoning_effort", None))
    budget = _int_or_none(getattr(request, "thinking_budget", None))
    enable_th = _bool_or_none(getattr(request, "enable_thinking", None))
    expose = _bool_or_none(getattr(request, "expose_reasoning", None))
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
    if req_think:
        out["requested_thinking"] = req_think

    return out


def extract_gemini_upstream_params(
    data: Any,
    *,
    model: str = "",
    api_version: str | None = None,
    thinking_source: str | None = None,
    prefill_fixed: bool = False,
) -> dict:
    """从最终发往 generativelanguage.googleapis.com 的 REST JSON payload 提取实际生效参数。"""
    if not isinstance(data, dict):
        return {}
    out: dict[str, Any] = {}
    if api_version:
        out["api_version"] = api_version
    if prefill_fixed:
        out["prefill_fixed"] = True

    gen = data.get("generationConfig") or data.get("generation_config") or {}
    if isinstance(gen, dict):
        max_out = _pos_int_or_none(gen.get("maxOutputTokens") or gen.get("max_output_tokens"))
        if max_out is not None:
            out["max_output_tokens"] = max_out
        for src, dst in (
            ("temperature", "temperature"),
            ("topP", "top_p"),
            ("top_p", "top_p"),
            ("topK", "top_k"),
            ("top_k", "top_k"),
            ("presencePenalty", "presence_penalty"),
            ("frequencyPenalty", "frequency_penalty"),
        ):
            val = _num_or_none(gen.get(src))
            if val is not None:
                out[dst] = val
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
        schema = gen.get("responseJsonSchema") or gen.get("response_json_schema") or gen.get("responseSchema")
        if isinstance(mime, str) and mime:
            out["response_format"] = "json_schema" if schema is not None else mime

        tc = gen.get("thinkingConfig") or gen.get("thinking_config")
        if isinstance(tc, dict) and tc:
            level = _clean_level(tc.get("thinkingLevel") or tc.get("thinking_level"))
            budget = _int_or_none(tc.get("thinkingBudget") if "thinkingBudget" in tc else tc.get("thinking_budget"))
            inc = _bool_or_none(tc.get("includeThoughts") if "includeThoughts" in tc else tc.get("include_thoughts"))
            eff: dict[str, Any] = {}
            if level:
                eff["level"] = level
                eff["mode"] = "level"
                eff["enabled"] = True
            elif budget is not None:
                eff["budget"] = budget
                eff["mode"] = "off" if budget == 0 else "dynamic" if budget == -1 else "budget"
                eff["enabled"] = budget != 0
            if inc is not None:
                eff["include_thoughts"] = inc
            if thinking_source:
                eff["source"] = thinking_source
            if eff:
                out["effective_thinking"] = eff
        elif thinking_source:
            mode = "unsupported" if thinking_source == "不支持思考" else "default"
            out["effective_thinking"] = {"mode": mode, "source": thinking_source}

    tools = data.get("tools") or []
    if isinstance(tools, list):
        fn_count = 0
        for tool in tools:
            if not isinstance(tool, dict):
                continue
            if "google_search" in tool or "googleSearch" in tool:
                out["search_enabled"] = True
            decls = tool.get("function_declarations") or tool.get("functionDeclarations") or []
            if isinstance(decls, list):
                fn_count += len(decls)
        if fn_count:
            out["tools_count"] = fn_count

    tcfg = data.get("tool_config") or data.get("toolConfig")
    if isinstance(tcfg, dict):
        fcfg = tcfg.get("function_calling_config") or tcfg.get("functionCallingConfig")
        tc_norm = _normalize_tool_choice(fcfg)
        if tc_norm:
            out["tool_choice"] = tc_norm

    return out


def extract_vertex_upstream_params(
    generation_config: Any,
    *,
    model: str = "",
    thinking_source: str | None = None,
    prefill_fixed: bool = False,
) -> dict:
    """从 Vertex AI google-genai SDK snake_case generation_config 提取实际生效参数。"""
    if not isinstance(generation_config, dict):
        return {}
    out: dict[str, Any] = {}
    if prefill_fixed:
        out["prefill_fixed"] = True

    max_out = _pos_int_or_none(generation_config.get("max_output_tokens"))
    if max_out is not None:
        out["max_output_tokens"] = max_out
    for src, dst in (
        ("temperature", "temperature"),
        ("top_p", "top_p"),
        ("top_k", "top_k"),
        ("presence_penalty", "presence_penalty"),
        ("frequency_penalty", "frequency_penalty"),
    ):
        val = _num_or_none(generation_config.get(src))
        if val is not None:
            out[dst] = val
    cand = _pos_int_or_none(generation_config.get("candidate_count"))
    if cand is not None:
        out["candidate_count"] = cand
    seed = _int_or_none(generation_config.get("seed"))
    if seed is not None:
        out["seed"] = seed
    stop_cnt = _count_stop_sequences(generation_config.get("stop_sequences"))
    if stop_cnt is not None:
        out["stop_count"] = stop_cnt
    mime = generation_config.get("response_mime_type")
    schema = generation_config.get("response_json_schema")
    if isinstance(mime, str) and mime:
        out["response_format"] = "json_schema" if schema is not None else mime

    tc = generation_config.get("thinking_config")
    if isinstance(tc, dict) and tc:
        level = _clean_level(tc.get("thinking_level"))
        budget = _int_or_none(tc.get("thinking_budget"))
        inc = _bool_or_none(tc.get("include_thoughts"))
        eff: dict[str, Any] = {}
        if level:
            eff["level"] = level
            eff["mode"] = "level"
            eff["enabled"] = True
        elif budget is not None:
            eff["budget"] = budget
            eff["mode"] = "off" if budget == 0 else "dynamic" if budget == -1 else "budget"
            eff["enabled"] = budget != 0
        if inc is not None:
            eff["include_thoughts"] = inc
        if thinking_source:
            eff["source"] = thinking_source
        if eff:
            out["effective_thinking"] = eff
    elif thinking_source:
        mode = "unsupported" if thinking_source == "不支持思考" else "default"
        out["effective_thinking"] = {"mode": mode, "source": thinking_source}

    tools = generation_config.get("tools") or []
    if isinstance(tools, list):
        fn_count = 0
        for tool in tools:
            gs = tool.get("google_search") if isinstance(tool, dict) else getattr(tool, "google_search", None)
            if gs is not None:
                out["search_enabled"] = True
            decls = tool.get("function_declarations") if isinstance(tool, dict) else getattr(tool, "function_declarations", None)
            if isinstance(decls, list):
                fn_count += len(decls)
        if fn_count:
            out["tools_count"] = fn_count

    tcfg = generation_config.get("tool_config")
    if isinstance(tcfg, dict):
        fcfg = tcfg.get("function_calling_config")
        tc_norm = _normalize_tool_choice(fcfg)
        if tc_norm:
            out["tool_choice"] = tc_norm

    return out


def extract_openai_direct_upstream_params(openai_params: Any) -> dict:
    """从 Vertex OpenAI Direct 上游参数字典提取实际生效参数。"""
    if not isinstance(openai_params, dict):
        return {}
    out: dict[str, Any] = {}
    max_tok = _pos_int_or_none(openai_params.get("max_tokens"))
    if max_tok is not None:
        out["max_output_tokens"] = max_tok
    for attr in ("temperature", "top_p"):
        val = _num_or_none(openai_params.get(attr))
        if val is not None:
            out[attr] = val
    cand = _pos_int_or_none(openai_params.get("n"))
    if cand is not None:
        out["candidate_count"] = cand
    seed = _int_or_none(openai_params.get("seed"))
    if seed is not None:
        out["seed"] = seed
    stop_cnt = _count_stop_sequences(openai_params.get("stop"))
    if stop_cnt is not None:
        out["stop_count"] = stop_cnt
    fmt = _normalize_response_format(openai_params.get("response_format"))
    if fmt:
        out["response_format"] = fmt
    if isinstance(openai_params.get("tools"), list) and openai_params["tools"]:
        out["tools_count"] = len(openai_params["tools"])
    tc_norm = _normalize_tool_choice(openai_params.get("tool_choice"))
    if tc_norm:
        out["tool_choice"] = tc_norm
    if isinstance(openai_params.get("parallel_tool_calls"), bool):
        out["parallel_tool_calls"] = openai_params["parallel_tool_calls"]
    effort = _clean_level(openai_params.get("reasoning_effort"))
    if effort:
        out["effective_thinking"] = {
            "level": effort,
            "mode": "off" if effort in {"none", "off", "disabled"} else "level",
            "enabled": effort not in {"none", "off", "disabled"},
            "source": "请求透传",
        }
    return out
