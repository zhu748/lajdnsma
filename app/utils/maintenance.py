"""全局 / 异步异常钩子与 APScheduler 定时清理。"""
import sys
import asyncio
import traceback

from apscheduler.schedulers.asyncio import AsyncIOScheduler
from app.utils.logging import clear_all_logs, log, purge_expired_logs
from app.utils.stats import api_stats_manager
from zoneinfo import ZoneInfo
from app.config import persistence


def _format_exception_tail(exc_type, exc_value, exc_traceback, *, max_frames: int = 8, max_chars: int = 800) -> str:
    """格式化精简堆栈尾部，控制面板日志体积。"""
    tb_lines = traceback.format_exception(exc_type, exc_value, exc_traceback)
    tail = "".join(tb_lines[-max_frames:]) if tb_lines else ""
    return tail[-max_chars:] if len(tail) > max_chars else tail


def handle_exception(exc_type, exc_value, exc_traceback):
    """全局未捕获异常钩子：记录脱敏信息与精简堆栈。"""
    if issubclass(exc_type, KeyboardInterrupt):
        sys.__excepthook__(exc_type, exc_value, exc_traceback)
        return
    from app.utils.error_handling import translate_error

    error_message = translate_error(str(exc_value))
    tail = _format_exception_tail(exc_type, exc_value, exc_traceback, max_frames=8, max_chars=800)
    log(
        "error",
        f"未捕获的异常: {error_message}",
        status_code=500,
        error_message=tail or error_message,
    )


def _async_exception_handler(loop, context):
    """asyncio 事件循环未处理异常钩子，统一路由到面板日志。"""
    exception = context.get("exception")
    message = context.get("message", "Unhandled error in event loop")
    detail = ""
    if exception is not None:
        try:
            from app.utils.error_handling import translate_error

            translated = translate_error(str(exception))
            tail = _format_exception_tail(
                type(exception), exception, exception.__traceback__, max_frames=5, max_chars=600
            )
            detail = (translated + " | " + tail).strip(" |")
        except Exception:
            pass
    log(
        "error",
        f"asyncio 未处理异常: {message}",
        status_code=500,
        error_message=detail,
    )


def install_async_exception_handler():
    """把 _async_exception_handler 挂到当前运行的事件循环上（幂等）。"""
    try:
        loop = asyncio.get_running_loop()
        loop.set_exception_handler(_async_exception_handler)
    except RuntimeError:
        pass


_scheduler: AsyncIOScheduler | None = None


def schedule_cache_cleanup(response_cache_manager, active_requests_manager):
    """注册缓存、活跃请求、统计与日志保留定时维护任务。"""
    global _scheduler
    beijing_tz = ZoneInfo("Asia/Shanghai")
    _scheduler = AsyncIOScheduler(timezone=beijing_tz)

    _scheduler.add_job(response_cache_manager.clean_expired, "interval", minutes=1)
    _scheduler.add_job(active_requests_manager.clean_completed, "interval", seconds=30)
    _scheduler.add_job(active_requests_manager.clean_long_running, "interval", minutes=5, args=[620])
    _scheduler.add_job(api_stats_manager.cleanup, "interval", minutes=5)
    _scheduler.add_job(api_call_stats_clean, "cron", hour=15, minute=0)
    _scheduler.add_job(purge_expired_logs, "interval", minutes=30)

    _scheduler.start()
    return _scheduler


async def shutdown_scheduler():
    """Stop the background scheduler and stats worker cleanly."""
    if _scheduler is not None and _scheduler.running:
        _scheduler.shutdown(wait=False)
    try:
        api_stats_manager.shutdown()
    except Exception as e:
        log("error", f"关闭统计后台线程失败：{str(e)}")


async def api_call_stats_clean():
    """每天定时重置 API 调用统计、请求记录与面板运行日志。"""
    try:
        log("info", "开始重置API调用统计数据")
        await api_stats_manager.reset()
        from app.utils.request_registry import request_registry

        request_registry.reset()
        request_registry.clear_history()
        clear_all_logs(reason="每日定时清理：运行日志已清空")
        log("info", "API调用统计数据已成功重置")
        persistence.save_settings()
    except Exception as e:
        log("error", f"重置API调用统计数据时发生错误: {str(e)}")
        raise
