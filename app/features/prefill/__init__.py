"""Prefill 兼容特性：model-turn 结尾检测/改写 + 响应侧回显剥离。"""
from app.features.prefill.detector import (
    DEFAULT_PREFILL_FIX_PROMPT,
    PREFILL_FALLBACK_INSTRUCTION_PREFIX,
    build_prefill_fallback_instruction,
    build_prefill_user_turn,
    extract_trailing_model_prefill,
    last_nonempty_turn_role,
    needs_model_turn_fix,
)
from app.features.prefill.echo_filter import (
    PrefillEchoStreamFilter,
    build_tail_chunk,
    get_current_prefill_echo,
    set_current_prefill_echo,
)

__all__ = [
    "DEFAULT_PREFILL_FIX_PROMPT",
    "PREFILL_FALLBACK_INSTRUCTION_PREFIX",
    "PrefillEchoStreamFilter",
    "build_prefill_fallback_instruction",
    "build_prefill_user_turn",
    "build_tail_chunk",
    "extract_trailing_model_prefill",
    "get_current_prefill_echo",
    "last_nonempty_turn_role",
    "needs_model_turn_fix",
    "set_current_prefill_echo",
]
