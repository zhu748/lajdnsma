"""Compatibility re-export for app.features.prefill.echo_filter."""
from app.features.prefill.echo_filter import (  # noqa: F401
    PrefillEchoStreamFilter,
    _FINISH_REASON_UNSPECIFIED,
    _MAX_CANDIDATE_INDEX,
    _append_ordinary_text,
    _candidate_filter_index,
    _common_prefix_length,
    build_tail_chunk,
    get_current_prefill_echo,
    set_current_prefill_echo,
)

__all__ = [
    "PrefillEchoStreamFilter",
    "build_tail_chunk",
    "get_current_prefill_echo",
    "set_current_prefill_echo",
]
