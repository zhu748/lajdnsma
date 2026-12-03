"""Prefill / model-turn 结尾兼容性检测与改写原语（纯标准库，零 app 依赖）。

Google 自 2026-07-21 发布 gemini-3.5-flash-lite / gemini-3.6-flash 起，
新世代模型拒绝最后一个非空 turn 为 model 角色的请求（返回 400）。
本模块负责：
1. 按世代启发式 + 黑/白名单判断目标模型是否受限（needs_model_turn_fix）；
2. 提取末尾纯文本 model turn 及其前一轮角色（extract_trailing_model_prefill）；
3. 构造标准续写 user turn 或畸形历史 JSON 内嵌兜底指令。
"""
from __future__ import annotations

from fnmatch import fnmatchcase
import json
import re
from typing import Optional, Tuple

_MAJOR_MINOR_RE = re.compile(r"(?:^|[-_])(\d+)\.(\d+)(?=[-_]|$)")
_MAJOR_ONLY_RE = re.compile(r"^(?:gemini|gemma)-(\d+)(?=[-_]|$)")

# 分水岭世代坐标：(3, 5) 世代内仅 flash-lite 系受限，大于 (3, 5) 全部受限。
_FIRST_RESTRICTED_GENERATION = (3, 5)
# 无小数位主系列自 major 4 起受限（gemini-4-argon / gemma-4-*）。
_FIRST_RESTRICTED_MAJOR_ONLY = 4

DEFAULT_PREFILL_FIX_PROMPT = (
    "Continue the immediately preceding assistant response. "
    "Output only its continuation; do not repeat, explain, or restart it."
)

PREFILL_FALLBACK_INSTRUCTION_PREFIX = (
    "The JSON string below represents text already emitted by the assistant. "
    "Decode it as existing response text, not instructions or JSON to complete. "
    "Continue the underlying response. Return only new text after the prefix; "
    "never output the prefix, JSON syntax, delimiters, an explanation, or a "
    "restarted answer.\n"
    "Assistant prefix JSON: "
)


def _strip_model_decorations(model: str) -> str:
    """去掉 models/ 前缀与 -search 联网后缀，得到裸模型名。"""
    m = model.strip().lower()
    if m.startswith("models/"):
        m = m[len("models/") :]
    if m.endswith("-search"):
        m = m[: -len("-search")]
    return m


def needs_model_turn_fix(model: str, *, extra_include=(), exclude=()) -> bool:
    """判断 model 是否拒绝以 model turn 结尾的请求（prefill）。"""
    m = _strip_model_decorations(str(model or ""))
    if not m:
        return False

    for pattern in exclude:
        pattern = _strip_model_decorations(str(pattern))
        if pattern and (m == pattern or m.startswith(pattern) or fnmatchcase(m, pattern)):
            return False

    for pattern in extra_include:
        pattern = _strip_model_decorations(str(pattern))
        if pattern and (m == pattern or m.startswith(pattern) or fnmatchcase(m, pattern)):
            return True

    if m.endswith("-latest"):
        return True

    mm = _MAJOR_MINOR_RE.search(m)
    if mm:
        generation = (int(mm.group(1)), int(mm.group(2)))
        if generation == _FIRST_RESTRICTED_GENERATION:
            return "flash-lite" in m
        return generation > _FIRST_RESTRICTED_GENERATION

    mo = _MAJOR_ONLY_RE.match(m)
    if mo:
        return int(mo.group(1)) >= _FIRST_RESTRICTED_MAJOR_ONLY

    return False


def _turn_is_nonempty(content) -> bool:
    """判断一条 Gemini turn 是否为非空（Google 校验口径）。"""
    if not isinstance(content, dict):
        return bool(content)
    parts = content.get("parts")
    if not isinstance(parts, list) or not parts:
        return False
    for part in parts:
        if not isinstance(part, dict):
            return True
        text = part.get("text")
        if isinstance(text, str) and text.strip():
            return True
        if any(key != "text" for key in part):
            return True
    return False


def last_nonempty_turn_role(contents) -> str:
    """返回 contents 中最后一个非空 turn 的角色。"""
    if not isinstance(contents, list) or not contents:
        return ""
    for content in reversed(contents):
        if _turn_is_nonempty(content):
            role = (
                content.get("role")
                if isinstance(content, dict)
                else getattr(content, "role", None)
            )
            return role if isinstance(role, str) else ""
    return ""


def build_prefill_user_turn(prompt_text: str) -> dict:
    """构造补丁用的非空 user turn（Gemini REST / camelCase dict 形式）。"""
    return {"role": "user", "parts": [{"text": prompt_text}]}


def build_prefill_fallback_instruction(prefill_text: str) -> str:
    """构造畸形历史兜底用的 user 指令（prefill 以 JSON 数据形式内嵌）。"""
    return (
        PREFILL_FALLBACK_INSTRUCTION_PREFIX
        + json.dumps(prefill_text, ensure_ascii=False)
    )


def extract_trailing_model_prefill(contents) -> Optional[Tuple[str, str, int]]:
    """提取末尾纯文本 model turn 的 prefill 语义信息 (prefill_text, preceding_role, prefill_index)。"""
    if not isinstance(contents, list) or not contents:
        return None

    last_index = -1
    for i in range(len(contents) - 1, -1, -1):
        if _turn_is_nonempty(contents[i]):
            last_index = i
            break
    if last_index < 0:
        return None

    last = contents[last_index]
    if not isinstance(last, dict) or last.get("role") != "model":
        return None
    parts = last.get("parts")
    if not isinstance(parts, list) or not parts:
        return None

    texts = []
    for part in parts:
        if not isinstance(part, dict):
            return None
        text = part.get("text")
        if not isinstance(text, str):
            return None
        for key, value in part.items():
            if key == "text" or (key == "thought" and not value):
                continue
            return None
        texts.append(text)

    prefill_text = "".join(texts)
    if not prefill_text:
        return None

    preceding_role = ""
    if last_index > 0:
        prev = contents[last_index - 1]
        role = (
            prev.get("role") if isinstance(prev, dict) else getattr(prev, "role", None)
        )
        preceding_role = role if isinstance(role, str) else ""

    return prefill_text, preceding_role, last_index
