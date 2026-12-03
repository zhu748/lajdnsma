"""Model alias selection helpers + compatibility re-exports for prefill detector."""
from __future__ import annotations

from fnmatch import fnmatchcase
from typing import Any

# Prefill 检测与改写原语已归入领域包 app.features.prefill.detector，
# 此处保留完整兼容重导出以便历史引用方与回归测试平滑过渡。
from app.features.prefill.detector import (  # noqa: F401
    DEFAULT_PREFILL_FIX_PROMPT,
    PREFILL_FALLBACK_INSTRUCTION_PREFIX,
    _strip_model_decorations,
    _turn_is_nonempty,
    build_prefill_fallback_instruction,
    build_prefill_user_turn,
    extract_trailing_model_prefill,
    last_nonempty_turn_role,
    needs_model_turn_fix,
)


def select_alias_model(model: str, aliases: Any) -> str:
    """Return exact alias target first, then first matching wildcard target."""
    if not isinstance(aliases, dict):
        return ""

    exact_match = aliases.get(model, "")
    if exact_match:
        return exact_match

    for alias_pattern, target_model in aliases.items():
        if "*" in alias_pattern and fnmatchcase(model, alias_pattern):
            return target_model

    return ""
