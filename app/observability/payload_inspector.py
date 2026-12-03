"""统一多协议响应载荷观测器（Gemini / OpenAI Chat / OpenAI Responses / Anthropic Messages）。

供 request_reporting 与 debug_capture 共用：
- 一次实现，消除两份镜像 observe() 导致的高复杂度与字段漂移；
- 无状态轻量提取，供 RequestReport.observe_attempt 在热路径零对象膨胀地消费。
"""
from __future__ import annotations

from dataclasses import dataclass, field
from typing import Any


def extract_usage_tokens(usage: Any, *, native: bool = False) -> dict[str, int]:
    """从标准 OpenAI/Anthropic 或原生 Gemini usageMetadata 提取非负整型 token 计数。"""
    if not isinstance(usage, dict):
        return {}
    details = usage.get("completion_tokens_details") or usage.get("output_tokens_details") or {}
    if not isinstance(details, dict):
        details = {}

    if native:
        raw = {
            "input_tokens": usage.get("promptTokenCount", usage.get("prompt_token_count")),
            "output_tokens": usage.get("candidatesTokenCount", usage.get("candidates_token_count")),
            "reasoning_tokens": usage.get("thoughtsTokenCount", usage.get("thoughts_token_count")),
            "total_tokens": usage.get("totalTokenCount", usage.get("total_token_count")),
        }
        if isinstance(raw["output_tokens"], int) and isinstance(raw["reasoning_tokens"], int):
            raw["output_tokens"] = raw["output_tokens"] + raw["reasoning_tokens"]
    else:
        raw = {
            "input_tokens": usage.get("prompt_tokens", usage.get("input_tokens")),
            "output_tokens": usage.get("completion_tokens", usage.get("output_tokens")),
            "reasoning_tokens": details.get("reasoning_tokens"),
            "total_tokens": usage.get("total_tokens"),
        }

    return {
        k: v
        for k, v in raw.items()
        if isinstance(v, int) and not isinstance(v, bool) and v >= 0
    }


@dataclass
class PayloadObservation:
    """单帧/单条多协议响应的结构化观测结果。"""

    model: str = ""
    terminal_failure: bool = False
    finish_reason: str = ""
    raw_usage: dict[str, Any] | None = None
    tokens: dict[str, int] = field(default_factory=dict)
    # 每项为 (text, is_thinking, replace)
    text_ops: list[tuple[str, bool, bool]] = field(default_factory=list)
    tool_ids: list[Any] = field(default_factory=list)
    # 供完整抓包使用的细粒度工具记录
    complete_tools: list[dict[str, Any]] = field(default_factory=list)
    openai_tool_deltas: list[tuple[int, int, dict[str, Any]]] = field(default_factory=list)
    anthropic_tool_starts: list[tuple[int, dict[str, Any]]] = field(default_factory=list)
    anthropic_tool_deltas: list[tuple[int, str]] = field(default_factory=list)
    preserve_thinking_if_empty: bool = False

    def merge_tokens(self, new_tokens: dict[str, int]) -> None:
        for k, v in new_tokens.items():
            prev = self.tokens.get(k)
            self.tokens[k] = max(prev or 0, v)

    @property
    def has_text(self) -> bool:
        return any(text and not is_thinking for text, is_thinking, _ in self.text_ops)

    @property
    def has_meaningful_content(self) -> bool:
        return bool(
            any(text for text, _, _ in self.text_ops)
            or self.tool_ids
            or self.complete_tools
            or self.openai_tool_deltas
            or self.anthropic_tool_starts
        )


def _extract_content_blocks(
    obs: PayloadObservation, content: Any, *, replace: bool
) -> None:
    if isinstance(content, str):
        obs.text_ops.append((content, False, replace))
        return
    if not isinstance(content, list):
        return

    texts: list[str] = []
    thinkings: list[str] = []
    for part in content:
        if not isinstance(part, dict):
            continue
        ptype = part.get("type")
        if ptype in {"text", "output_text"}:
            t = part.get("text")
            if isinstance(t, str):
                texts.append(t)
        elif ptype == "thinking":
            th = part.get("thinking")
            if isinstance(th, str):
                thinkings.append(th)
        elif ptype in {"tool_use", "function_call"}:
            obs.tool_ids.append(part.get("id") or part.get("name") or "tool")
            obs.complete_tools.append(part)

    obs.text_ops.append(("".join(texts), False, replace))
    obs.text_ops.append(("".join(thinkings), True, replace))


def _inspect_gemini_candidates(obs: PayloadObservation, candidates: list[Any]) -> None:
    for candidate in candidates:
        if not isinstance(candidate, dict):
            continue
        parts = (candidate.get("content") or {}).get("parts") or []
        cand_idx = candidate.get("index", 0)
        for index, part in enumerate(parts):
            if not isinstance(part, dict):
                continue
            text = part.get("text")
            if isinstance(text, str) and text:
                obs.text_ops.append((text, bool(part.get("thought")), False))
            fc = part.get("functionCall") or part.get("function_call")
            if isinstance(fc, dict):
                obs.tool_ids.append((cand_idx, index, fc.get("name")))
                obs.complete_tools.append(fc)
        finish = candidate.get("finishReason") or candidate.get("finish_reason")
        if finish:
            obs.finish_reason = str(finish)


def _inspect_openai_choices(
    obs: PayloadObservation, choices: list[Any], *, stream: bool
) -> None:
    for choice in choices:
        if not isinstance(choice, dict):
            continue
        choice_idx = choice.get("index", 0)
        is_delta = "delta" in choice
        msg = choice.get("delta") if is_delta else choice.get("message")
        replace = not (is_delta or stream)
        if isinstance(msg, dict):
            extra_google = (msg.get("extra_content") or {}).get("google") or {}
            is_extra_thought = (
                isinstance(extra_google, dict) and extra_google.get("thought") is True
            )
            if is_extra_thought and isinstance(msg.get("content"), str):
                obs.text_ops.append((msg["content"], True, replace))
            else:
                _extract_content_blocks(obs, msg.get("content"), replace=replace)

            reasoning_text = msg.get("reasoning_content")
            if isinstance(reasoning_text, str):
                obs.text_ops.append((reasoning_text, True, replace))

            for pos, call in enumerate(msg.get("tool_calls") or []):
                if not isinstance(call, dict):
                    continue
                call_idx = call.get("index", pos)
                obs.tool_ids.append((choice_idx, call_idx))
                if is_delta or stream:
                    obs.openai_tool_deltas.append((choice_idx, call_idx, call))
                else:
                    obs.complete_tools.append(call)
        if choice.get("finish_reason"):
            obs.finish_reason = str(choice["finish_reason"])


def _inspect_responses_object(obs: PayloadObservation, payload: dict[str, Any]) -> None:
    content_parts: list[dict[str, Any]] = []
    reasoning: list[str] = []
    for item in payload.get("output") or []:
        if not isinstance(item, dict):
            continue
        itype = item.get("type")
        if itype == "message":
            content_parts.extend(item.get("content") or [])
        elif itype == "reasoning":
            reasoning.extend(
                str(part.get("text", ""))
                for part in item.get("summary") or []
                if isinstance(part, dict) and part.get("text")
            )
        elif itype == "function_call":
            obs.tool_ids.append(item.get("call_id") or item.get("id") or "tool")
            obs.complete_tools.append(item)

    obs.preserve_thinking_if_empty = True
    _extract_content_blocks(obs, content_parts, replace=True)
    if reasoning:
        obs.text_ops.append(("".join(reasoning), True, True))
    finish = (payload.get("incomplete_details") or {}).get("reason") or payload.get("status")
    if finish:
        obs.finish_reason = str(finish)


def inspect_payload(
    payload: Any, *, stream: bool = False, _into: PayloadObservation | None = None
) -> PayloadObservation:
    """解析任意受支持协议（Gemini / OpenAI / Responses / Claude）的单帧或完整响应。"""
    obs = _into if _into is not None else PayloadObservation()
    if not isinstance(payload, dict):
        return obs

    if isinstance(payload.get("model"), str):
        obs.model = payload["model"]
    if (
        payload.get("error")
        or payload.get("type") == "error"
        or payload.get("status") == "failed"
    ):
        obs.terminal_failure = True

    if isinstance(payload.get("usage"), dict):
        obs.raw_usage = payload["usage"]
        obs.merge_tokens(extract_usage_tokens(payload["usage"], native=False))
    native_usage = payload.get("usageMetadata") or payload.get("usage_metadata")
    if isinstance(native_usage, dict):
        obs.raw_usage = obs.raw_usage or native_usage
        obs.merge_tokens(extract_usage_tokens(native_usage, native=True))

    if payload.get("candidates"):
        _inspect_gemini_candidates(obs, payload["candidates"])
    if payload.get("choices"):
        _inspect_openai_choices(obs, payload["choices"], stream=stream)

    kind = payload.get("type", "")
    if kind == "response.output_text.delta":
        if isinstance(payload.get("delta"), str):
            obs.text_ops.append((payload["delta"], False, False))
    elif kind == "response.reasoning_summary_text.delta":
        if isinstance(payload.get("delta"), str):
            obs.text_ops.append((payload["delta"], True, False))
    elif kind in {"response.completed", "response.incomplete", "response.failed"}:
        inspect_payload(payload.get("response"), stream=False, _into=obs)
    elif kind == "content_block_start":
        block = payload.get("content_block") or {}
        if isinstance(block, dict) and block.get("type") == "tool_use":
            idx = payload.get("index", 0)
            obs.tool_ids.append(block.get("id") or idx)
            obs.anthropic_tool_starts.append((idx, block))
    elif kind == "content_block_delta":
        delta = payload.get("delta") or {}
        if isinstance(delta, dict):
            if isinstance(delta.get("text"), str):
                obs.text_ops.append((delta["text"], False, False))
            if isinstance(delta.get("thinking"), str):
                obs.text_ops.append((delta["thinking"], True, False))
            if isinstance(delta.get("partial_json"), str):
                idx = payload.get("index")
                if idx is not None:
                    obs.anthropic_tool_deltas.append((idx, delta["partial_json"]))
    elif kind == "message_start":
        inspect_payload(payload.get("message"), stream=False, _into=obs)
    elif kind == "message_delta":
        stop = (payload.get("delta") or {}).get("stop_reason")
        if stop:
            obs.finish_reason = str(stop)
    elif kind == "message":
        _extract_content_blocks(obs, payload.get("content"), replace=True)
        if payload.get("stop_reason"):
            obs.finish_reason = str(payload["stop_reason"])

    if payload.get("object") == "response":
        _inspect_responses_object(obs, payload)

    return obs
