"""AI Studio 重试批次状态机（非流式 / 保活非流式 / 伪流式 / 真流式共享引擎）。"""
from __future__ import annotations

import asyncio
from typing import Callable, List, Optional

import app.config.settings as settings
from app.utils.api_key_selection import effective_max_retries, select_valid_api_keys
from app.utils.empty_response import build_empty_limit_response, log_empty_response_limit
from app.utils.error_handling import should_retry_same_key
from app.utils.response_loop_helpers import log_concurrency_increase
from app.utils.retry_state import (
    compute_inter_batch_backoff,
    decrease_concurrency,
    elevate_pvp_backoff,
    increase_concurrency,
    next_batch_size,
    reached_empty_response_limit,
    should_continue_retry,
)


class RetryLoopState:
    """统一管理批间退避、密钥亲和重试、并发调优与空响应上限。

    所有 AI Studio 路径（非流式、非流式保活、伪流式、真流式）均由本状态机驱动，
    消除原先 4 份高度重复的 while 循环样板代码。
    """

    def __init__(
        self,
        *,
        key_manager,
        model: str,
        select_request_type: str,
        empty_log_request_type: Optional[str] = None,
        concurrency_request_type: Optional[str] = None,
        concurrency_label: Optional[str] = None,
        fixed_batch_size: Optional[int] = None,
        adjust_concurrency_on_failure: bool = True,
        select_keys_fn: Callable = select_valid_api_keys,
        backoff_fn: Callable = compute_inter_batch_backoff,
        max_retries_fn: Callable = effective_max_retries,
    ):
        self.key_manager = key_manager
        self.model = model
        self.select_request_type = select_request_type
        self.empty_log_request_type = empty_log_request_type or select_request_type
        self.concurrency_request_type = concurrency_request_type or select_request_type
        self.concurrency_label = concurrency_label
        self.fixed_batch_size = fixed_batch_size
        self.adjust_concurrency_on_failure = adjust_concurrency_on_failure
        self._select_keys_fn = select_keys_fn
        self._backoff_fn = backoff_fn

        self.current_concurrent = settings.CONCURRENT_REQUESTS
        self.max_retry_num = max_retries_fn()
        self.current_try_num = 0
        self.empty_response_count = 0
        self.failed_batches = 0
        self.preferred_keys: Optional[List[str]] = None

    def can_continue(self) -> bool:
        return should_continue_retry(
            self.current_try_num,
            self.max_retry_num,
            self.empty_response_count,
            settings.MAX_EMPTY_RESPONSES,
        )

    async def next_batch_keys(self) -> List[str]:
        """执行批间退避（首批零延迟）并选择下一批可用密钥。"""
        if self.failed_batches:
            await asyncio.sleep(
                await elevate_pvp_backoff(self._backoff_fn(self.failed_batches))
            )

        batch_num = (
            self.fixed_batch_size
            if self.fixed_batch_size is not None
            else next_batch_size(
                self.current_try_num, self.max_retry_num, self.current_concurrent
            )
        )
        valid_keys = await self._select_keys_fn(
            key_manager=self.key_manager,
            batch_num=batch_num,
            request_type=self.select_request_type,
            model=self.model,
            preferred_keys=self.preferred_keys,
        )
        if not valid_keys:
            return []
        self.current_try_num += len(valid_keys)
        return valid_keys

    def record_batch_failure(
        self,
        valid_keys: List[str],
        *,
        empty_response_count: Optional[int] = None,
    ) -> bool:
        """记录批次失败并更新亲和密钥与并发度；达到空响应上限时返回 True。"""
        if empty_response_count is not None:
            self.empty_response_count = empty_response_count
        self.failed_batches += 1
        self.preferred_keys = [k for k in valid_keys if should_retry_same_key(k)] or None

        if reached_empty_response_limit(
            self.empty_response_count, settings.MAX_EMPTY_RESPONSES
        ):
            log_empty_response_limit(
                self.empty_response_count,
                settings.MAX_EMPTY_RESPONSES,
                self.empty_log_request_type,
                self.model,
            )
            return True

        if self.adjust_concurrency_on_failure and valid_keys:
            if settings.INCREASE_CONCURRENT_ON_FAILURE > 0:
                self.current_concurrent = increase_concurrency(
                    self.current_concurrent,
                    settings.INCREASE_CONCURRENT_ON_FAILURE,
                    settings.MAX_CONCURRENT_REQUESTS,
                )
            else:
                self.current_concurrent = decrease_concurrency(self.current_concurrent, 1)
            extra_kwargs = (
                {"label": self.concurrency_label} if self.concurrency_label else {}
            )
            log_concurrency_increase(
                request_type=self.concurrency_request_type,
                model=self.model,
                current_concurrent=self.current_concurrent,
                **extra_kwargs,
            )
        return False

    def build_empty_limit_error(self, *, is_gemini: bool, stream: bool):
        return build_empty_limit_response(
            is_gemini=is_gemini, model=self.model, stream=stream
        )
