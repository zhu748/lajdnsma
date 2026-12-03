"""Gemini REST 响应包装器：单次遍历提取正文、思考、工具调用与安全 usageMetadata（纯标准库）。"""
from __future__ import annotations

import json
from typing import Any, Dict, List, Optional


class GeminiResponseWrapper:
    """轻量包装单次 Gemini REST 响应（流式分片或非流式整包）。"""

    def __init__(self, data: Dict[Any, Any]):
        self._data = data
        self._model = "gemini"
        self._json_dumps: Optional[str] = None

        candidates = data.get("candidates") if isinstance(data, dict) else None
        first_candidate = (
            candidates[0]
            if isinstance(candidates, list) and candidates and isinstance(candidates[0], dict)
            else None
        )
        self._finish_reason: Optional[str] = (
            first_candidate.get("finishReason") if first_candidate else None
        )

        # 单次遍历 parts 同时提取 text / thoughts / function_call，消除重复遍历。
        text_parts: List[str] = []
        thought_parts: List[str] = []
        function_calls: List[Dict[str, Any]] = []

        content = first_candidate.get("content") if first_candidate else None
        parts = content.get("parts") if isinstance(content, dict) else None
        if isinstance(parts, list):
            for part in parts:
                if not isinstance(part, dict):
                    continue
                if part.get("thought"):
                    thought_text = part.get("text", "")
                    if isinstance(thought_text, str):
                        thought_parts.append(thought_text)
                elif "text" in part and isinstance(part["text"], str):
                    text_parts.append(part["text"])

                if "functionCall" in part and isinstance(part["functionCall"], dict):
                    function_call = dict(part["functionCall"])
                    thought_signature = part.get("thoughtSignature") or part.get(
                        "thought_signature"
                    )
                    if thought_signature:
                        function_call["extra_content"] = {
                            "google": {"thought_signature": thought_signature}
                        }
                    function_calls.append(function_call)

        self._text: str = "".join(text_parts)
        self._thoughts: Optional[str] = "".join(thought_parts) if thought_parts else None
        self._function_call: Optional[List[Dict[str, Any]]] = (
            function_calls if function_calls else None
        )

        usage = data.get("usageMetadata") if isinstance(data, dict) else None
        if not isinstance(usage, dict):
            usage = {}
        self._prompt_token_count: Optional[int] = usage.get("promptTokenCount")
        self._candidates_token_count: Optional[int] = usage.get("candidatesTokenCount")
        self._total_token_count: Optional[int] = usage.get("totalTokenCount")
        self._thoughts_token_count: Optional[int] = usage.get("thoughtsTokenCount")

    def set_model(self, model: str) -> None:
        self._model = model

    @property
    def data(self) -> Dict[Any, Any]:
        return self._data

    @property
    def text(self) -> str:
        return self._text

    @property
    def finish_reason(self) -> Optional[str]:
        return self._finish_reason

    @property
    def prompt_token_count(self) -> Optional[int]:
        return self._prompt_token_count

    @property
    def candidates_token_count(self) -> Optional[int]:
        return self._candidates_token_count

    @property
    def total_token_count(self) -> Optional[int]:
        return self._total_token_count

    @property
    def thoughts_token_count(self) -> Optional[int]:
        return self._thoughts_token_count

    @property
    def thoughts(self) -> Optional[str]:
        return self._thoughts

    @property
    def json_dumps(self) -> str:
        if self._json_dumps is None:
            self._json_dumps = json.dumps(self._data, indent=4, ensure_ascii=False)
        return self._json_dumps

    @property
    def model(self) -> str:
        return self._model

    @property
    def function_call(self) -> Optional[List[Dict[str, Any]]]:
        return self._function_call
