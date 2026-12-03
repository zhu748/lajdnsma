"""Prefill 回显剥离（响应侧跨 chunk 状态机，纯标准库，零 app 依赖）。"""
from __future__ import annotations

import contextvars
from typing import Dict, List, Optional, Tuple

_FINISH_REASON_UNSPECIFIED = "FINISH_REASON_UNSPECIFIED"
_MAX_CANDIDATE_INDEX = 1 << 30

_current_prefill_echo: contextvars.ContextVar[Optional[str]] = contextvars.ContextVar(
    "lajdnsma_prefill_echo", default=None
)


def set_current_prefill_echo(prefill: Optional[str]) -> None:
    """记录当前请求的 prefill 原文（None 表示未命中补丁）。"""
    _current_prefill_echo.set(prefill)


def get_current_prefill_echo() -> Optional[str]:
    return _current_prefill_echo.get()


class _CandidateState:
    __slots__ = ("matched", "decided")

    def __init__(self) -> None:
        self.matched = 0
        self.decided = False


class PrefillEchoStreamFilter:
    """跨 chunk 剥离被模型回显的 prefill 前缀（按 candidate index 独立维护状态）。"""

    def __init__(self, prefill: str) -> None:
        self.prefill = prefill or ""
        self._primary = _CandidateState()
        self._primary_seen = False
        self._others: Dict[int, _CandidateState] = {}
        self._other_order: List[int] = []

    def _state(self, index: int) -> _CandidateState:
        if index == 0:
            self._primary_seen = True
            return self._primary
        state = self._others.get(index)
        if state is None:
            state = _CandidateState()
            self._others[index] = state
            self._other_order.append(index)
        return state

    def filter_text(self, text: str, final: bool = False, index: int = 0) -> str:
        """过滤一段文本：完整匹配则剥离前缀，失配立即放行暂存，未决则暂存或于 final 时释放。"""
        if not self.prefill:
            return text

        state = self._state(index)
        if state.decided:
            return text

        previously_matched = state.matched
        remaining = self.prefill[previously_matched:]
        matched_now = _common_prefix_length(text, remaining)

        if matched_now == len(remaining):
            state.matched += matched_now
            state.decided = True
            return text[matched_now:]

        if matched_now < len(text):
            out = self.prefill[:previously_matched] + text if previously_matched else text
            state.matched = 0
            state.decided = True
            return out

        state.matched += matched_now
        if not final:
            return ""
        out = self.prefill[: state.matched]
        state.matched = 0
        state.decided = True
        return out

    def finalize_text(self, index: int = 0) -> str:
        """单候选便利方法：流结束时释放仍处于未决状态的暂存前缀。"""
        return self.filter_text("", final=True, index=index)

    def _filter_candidate_parts(self, candidate: dict, index: int) -> None:
        content = candidate.get("content")
        if not isinstance(content, dict):
            return
        parts = content.get("parts")
        if not isinstance(parts, list):
            return
        for raw_part in parts:
            if not isinstance(raw_part, dict) or raw_part.get("thought"):
                continue
            text = raw_part.get("text")
            if isinstance(text, str) and text:
                raw_part["text"] = self.filter_text(text, final=False, index=index)

    def filter_gemini_chunk(self, chunk: dict) -> None:
        """原地过滤一个流式 GenerateContentResponse dict。"""
        if not self.prefill or not isinstance(chunk, dict):
            return
        candidates = chunk.get("candidates")
        if not isinstance(candidates, list):
            return
        for position, candidate in enumerate(candidates):
            if not isinstance(candidate, dict):
                continue
            index = _candidate_filter_index(candidate, position)
            self._filter_candidate_parts(candidate, index)
            finish = candidate.get("finishReason")
            if finish and finish != _FINISH_REASON_UNSPECIFIED:
                tail = self.filter_text("", final=True, index=index)
                if tail:
                    _append_ordinary_text(candidate, tail)

    def filter_complete_response(self, data: dict) -> None:
        """一次性过滤完整（非流式）响应 dict：逐候选剥离 + 最终释放。"""
        if not self.prefill or not isinstance(data, dict):
            return
        candidates = data.get("candidates")
        if not isinstance(candidates, list):
            return
        for position, candidate in enumerate(candidates):
            if not isinstance(candidate, dict):
                continue
            index = _candidate_filter_index(candidate, position)
            self._filter_candidate_parts(candidate, index)
            tail = self.filter_text("", final=True, index=index)
            if tail:
                _append_ordinary_text(candidate, tail)

    def finalize_gemini(self) -> List[Tuple[int, str]]:
        """流整体结束时（无 finishReason 帧）逐候选释放未决暂存。"""
        if not self.prefill:
            return []
        tails: List[Tuple[int, str]] = []
        if self._primary_seen:
            text = self.filter_text("", final=True, index=0)
            if text:
                tails.append((0, text))
        for index in self._other_order:
            text = self.filter_text("", final=True, index=index)
            if text:
                tails.append((index, text))
        return tails


def _common_prefix_length(left: str, right: str) -> int:
    limit = min(len(left), len(right))
    for i in range(limit):
        if left[i] != right[i]:
            return i
    return limit


def _candidate_filter_index(candidate: dict, fallback: int) -> int:
    index = candidate.get("index")
    if isinstance(index, bool):
        return fallback
    if isinstance(index, int) and 0 <= index <= _MAX_CANDIDATE_INDEX:
        return index
    if isinstance(index, float) and index.is_integer() and 0 <= index <= _MAX_CANDIDATE_INDEX:
        return int(index)
    return fallback


def _append_ordinary_text(candidate: dict, text: str) -> None:
    if not text:
        return
    content = candidate.get("content")
    if not isinstance(content, dict):
        content = {"role": "model"}
        candidate["content"] = content
    parts = content.get("parts")
    if not isinstance(parts, list):
        parts = []
        content["parts"] = parts
    parts.append({"text": text})


def build_tail_chunk(tails: List[Tuple[int, str]]) -> Optional[dict]:
    """把 finalize 释放的 [(index, text)] 合成一个新的最小流式 chunk。"""
    if not tails:
        return None
    return {
        "candidates": [
            {
                "content": {"role": "model", "parts": [{"text": text}]},
                "index": index,
            }
            for index, text in tails
        ]
    }
