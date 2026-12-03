"""上游实际生效参数提取（Gemini REST / Vertex google-genai / Vertex OpenAI Direct）。"""
from __future__ import annotations

from typing import Any

from app.observability.request_params.schema import (
    _bool_or_none,
    _build_effective_thinking,
    _clean_level,
    _count_stop_sequences,
    _extract_gemini_generation_fields,
    _extract_gemini_tools_and_config,
    _int_or_none,
    _normalize_response_format,
    _normalize_tool_choice,
    _num_or_none,
    _pos_int_or_none,
)


def _apply_effective_thinking_from_tc(
    tc: Any, thinking_source: str | None, out: dict[str, Any]
) -> None:
    if isinstance(tc, dict) and tc:
        level = _clean_level(tc.get("thinkingLevel") or tc.get("thinking_level"))
        budget = _int_or_none(
            tc.get("thinkingBudget") if "thinkingBudget" in tc else tc.get("thinking_budget")
        )
        inc = _bool_or_none(
            tc.get("includeThoughts") if "includeThoughts" in tc else tc.get("include_thoughts")
        )
        eff = _build_effective_thinking(level, budget, inc, thinking_source)
        if eff:
            out["effective_thinking"] = eff
    elif thinking_source:
        mode = "unsupported" if thinking_source == "不支持思考" else "default"
        out["effective_thinking"] = {"mode": mode, "source": thinking_source}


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
        _extract_gemini_generation_fields(gen, out, record_requested_max=False)
        tc = gen.get("thinkingConfig") or gen.get("thinking_config")
        _apply_effective_thinking_from_tc(tc, thinking_source, out)

    _extract_gemini_tools_and_config(data, out)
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

    _extract_gemini_generation_fields(generation_config, out, record_requested_max=False)
    _apply_effective_thinking_from_tc(
        generation_config.get("thinking_config"), thinking_source, out
    )
    _extract_gemini_tools_and_config(generation_config, out)
    return out


def extract_openai_direct_upstream_params(openai_params: Any) -> dict:
    """从 Vertex OpenAI Direct 上游参数字典提取实际生效参数。"""
    if not isinstance(openai_params, dict):
        return {}
    out: dict[str, Any] = {}
    if (max_tok := _pos_int_or_none(openai_params.get("max_tokens"))) is not None:
        out["max_output_tokens"] = max_tok
    for attr in ("temperature", "top_p"):
        val = _num_or_none(openai_params.get(attr))
        if val is not None:
            out[attr] = val
    if (cand := _pos_int_or_none(openai_params.get("n"))) is not None:
        out["candidate_count"] = cand
    if (seed := _int_or_none(openai_params.get("seed"))) is not None:
        out["seed"] = seed
    if (stop_cnt := _count_stop_sequences(openai_params.get("stop"))) is not None:
        out["stop_count"] = stop_cnt
    if fmt := _normalize_response_format(openai_params.get("response_format")):
        out["response_format"] = fmt
    if isinstance(openai_params.get("tools"), list) and openai_params["tools"]:
        out["tools_count"] = len(openai_params["tools"])
    if tc_norm := _normalize_tool_choice(openai_params.get("tool_choice")):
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
