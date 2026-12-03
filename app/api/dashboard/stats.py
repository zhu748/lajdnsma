"""面板统计聚合端点：GET /dashboard-data 与 POST /reset-stats。"""
from datetime import datetime

from fastapi import Depends, HTTPException, Query
from app.utils.request_registry import request_registry
from app.utils.logging import get_log_feed, clear_all_logs

from app.api.dashboard import runtime
from app.api.dashboard.auth import require_body_password, require_dashboard_token
from app.services import GeminiClient
from app.utils import log_manager
from app.utils.debug_capture import debug_capture_store
from app.utils.logging import vertex_log_manager
from app.utils.api_key import get_key_block
from app.utils.pvp import sanitize_pvp_selector
from app.utils.stats import api_stats_manager
import app.config.settings as settings


@runtime.dashboard_router.get("/dashboard-data")
async def get_dashboard_data(summary: bool = Query(False), _: None = Depends(require_dashboard_token)):
    """聚合返回统计 / 日志 / 配置 / 模型列表（面板主数据源）。"""
    # 先清理过期数据，确保统计数据是最新的
    await api_stats_manager.maybe_cleanup()
    # Perf: 此处曾对每次 dashboard 轮询调用 response_cache_manager.
    # clean_expired() —— 该方法持有全局缓存锁做全量扫描，而 maintenance.py
    # 的每分钟定时任务已经在做同样的清理。高频轮询 + 锁全量扫描会把所有
    # 请求的缓存热路径挂起，故移除；maybe_cleanup 内部按小时级节流，保留。
    runtime.active_requests_manager.clean_completed()

    # 使用统计系统获取调用与 Token 消耗数据
    now = datetime.now()
    last_24h_calls = api_stats_manager.get_calls_last_24h()
    hourly_calls = api_stats_manager.get_calls_last_hour(now)
    minute_calls = api_stats_manager.get_calls_last_minute(now)
    last_24h_tokens = api_stats_manager.get_tokens_last_24h()
    hourly_tokens = api_stats_manager.get_tokens_last_hour(now)
    minute_tokens = api_stats_manager.get_tokens_last_minute(now)
    time_series_data, tokens_time_series = api_stats_manager.get_time_series_data(30, now)
    api_key_stats = api_stats_manager.get_api_key_stats(runtime.key_manager.api_keys)

    # 401/403 自动禁用登记（app/utils/api_key.py，持久化在 settings 里）。
    # 统计条目里只有 key# 哈希标识，这里按同样的 hash 口径建映射后合并，
    # 面板才能在密钥行上标注「403 已禁用」并提供「启用」入口。
    block_map = {}
    for api_key in runtime.key_manager.api_keys:
        block = get_key_block(api_key)
        if block:
            block_map["key#" + str(hash(api_key) & 0xFFFFFF)] = block
    for entry in api_key_stats:
        block = block_map.get(entry.get("api_key"))
        entry["disabled"] = bool(block)
        entry["disabled_status"] = block.get("status") if block else None
        entry["disabled_at"] = block.get("at") if block else None
        entry["disabled_reason"] = block.get("reason") if block else None
    disabled_key_count = len(block_map)

    # 网关校验/请求摘要与 Vertex 运行日志同时可见，切换模式不能隐藏错误。
    recent_logs = [] if summary else sorted(
        log_manager.get_recent_logs(500) + vertex_log_manager.get_recent_logs(500),
        key=lambda entry: (entry.get("timestamp", ""), entry.get("created_ns", 0)),
    )[-500:]

    # 缓存与活跃请求统计
    total_cache = runtime.response_cache_manager.cur_cache_num
    active_count = len(runtime.active_requests_manager.active_requests)
    active_done = sum(
        1 for task in runtime.active_requests_manager.active_requests.values() if task.done()
    )
    active_pending = active_count - active_done

    # 凭证数量
    credentials_count = 0
    if runtime.credential_manager is not None:
        credentials_count = runtime.credential_manager.get_total_credentials()

    data = {
        "monitor": None if summary else request_registry.snapshot(),
        "stats_period_started_at": api_stats_manager.period_started_at,
        "key_count": len(runtime.key_manager.api_keys),
        "disabled_key_count": disabled_key_count,
        "model_count": len(GeminiClient.AVAILABLE_MODELS),
        "available_models": GeminiClient.AVAILABLE_MODELS,
        "responses_default_model": settings.RESPONSES_DEFAULT_MODEL,
        "responses_model_aliases": settings.RESPONSES_MODEL_ALIASES,
        "claude_default_model": settings.CLAUDE_DEFAULT_MODEL,
        "claude_model_aliases": settings.CLAUDE_MODEL_ALIASES,
        "retry_count": settings.MAX_RETRY_NUM,
        "credentials_count": credentials_count,
        "last_24h_calls": last_24h_calls,
        "hourly_calls": hourly_calls,
        "minute_calls": minute_calls,
        "last_24h_tokens": last_24h_tokens,
        "hourly_tokens": hourly_tokens,
        "minute_tokens": minute_tokens,
        "calls_time_series": time_series_data,
        "tokens_time_series": tokens_time_series,
        "current_time": datetime.now().strftime("%H:%M:%S"),
        "logs": recent_logs,
        "api_key_stats": api_key_stats,
        # 配置信息
        "max_requests_per_minute": settings.MAX_REQUESTS_PER_MINUTE,
        "max_requests_per_day_per_ip": settings.MAX_REQUESTS_PER_DAY_PER_IP,
        # 版本信息
        "local_version": settings.version["local_version"],
        "remote_version": settings.version["remote_version"],
        "has_update": settings.version["has_update"],
        # 流式响应配置
        "fake_streaming": settings.FAKE_STREAMING,
        "fake_streaming_interval": settings.FAKE_STREAMING_INTERVAL,
        # 随机字符串配置
        "random_string": settings.RANDOM_STRING,
        "random_string_length": settings.RANDOM_STRING_LENGTH,
        # 联网搜索配置
        "search_mode": settings.search["search_mode"],
        "search_prompt": settings.search["search_prompt"],
        # 思考配置（总闸 / 最高档 / 按模型等级，见 app/utils/thinking.py）
        "enable_thinking": settings.ENABLE_THINKING,
        "max_thinking": getattr(settings, "MAX_THINKING", True),
        "max_thinking_model_levels": getattr(settings, "MAX_THINKING_MODEL_LEVELS", {}),
        # 缓存信息
        "cache_entries": total_cache,
        "cache_expiry_time": settings.CACHE_EXPIRY_TIME,
        "max_cache_entries": settings.MAX_CACHE_ENTRIES,
        # 活跃请求池信息
        "active_count": active_count,
        "active_done": active_done,
        "active_pending": active_pending,
        # 并发请求配置
        "concurrent_requests": settings.CONCURRENT_REQUESTS,
        "increase_concurrent_on_failure": settings.INCREASE_CONCURRENT_ON_FAILURE,
        "max_concurrent_requests": settings.MAX_CONCURRENT_REQUESTS,
        # Key rotation strategy: "fill" (sticky, default) or "polling" (round-robin)
        "key_rotation_strategy": getattr(settings, "KEY_ROTATION_STRATEGY", "fill"),
        # 启用 vertex
        "enable_vertex": settings.ENABLE_VERTEX,
        # Vertex Express 配置
        "enable_vertex_express": settings.ENABLE_VERTEX_EXPRESS,
        "vertex_express_api_key": bool(settings.VERTEX_EXPRESS_API_KEY),  # 只返回是否设置的状态
        "google_credentials_json": bool(settings.GOOGLE_CREDENTIALS_JSON),  # 只返回是否设置的状态
        # 最大重试次数
        "max_retry_num": settings.MAX_RETRY_NUM,
        # 空响应重试次数限制
        "max_empty_responses": settings.MAX_EMPTY_RESPONSES,
        # Round 8（PVP 模式）：指定 key 持续重试
        "pvp_mode": getattr(settings, "PVP_MODE", False),
        # 选择器经 sanitize 后存储/回显：完整密钥只会以尾片段形式出现，
        # 不经由本接口泄露（与 GEMINI_API_KEYS 不回传同一安全决策）。
        "pvp_key": sanitize_pvp_selector(getattr(settings, "PVP_KEY", "")),
        "pvp_max_retries": getattr(settings, "PVP_MAX_RETRIES", 50),
        # 调试模式（完整无截断抓包；此处仅回传开关状态与计数元数据）
        "debug_mode": bool(getattr(settings, "DEBUG_MODE", False)),
        "debug_max_records": int(getattr(settings, "DEBUG_MAX_RECORDS", 100)),
        "debug_max_total_mb": int(getattr(settings, "DEBUG_MAX_TOTAL_MB", 200)),
        "debug_capture_count": debug_capture_store.count(),
        "debug_capture_bytes": debug_capture_store.total_bytes(),
    }
    if summary:
        fields = {'key_count', 'disabled_key_count', 'model_count', 'available_models', 'credentials_count',
                  'last_24h_calls', 'hourly_calls', 'minute_calls', 'last_24h_tokens', 'hourly_tokens', 'minute_tokens',
                  'calls_time_series', 'tokens_time_series', 'api_key_stats', 'enable_vertex', 'cache_entries',
                  'stats_period_started_at', 'debug_mode', 'debug_max_records', 'debug_max_total_mb',
                  'debug_capture_count', 'debug_capture_bytes'}
        return {key: value for key, value in data.items() if key in fields}
    return data



@runtime.dashboard_router.post("/reset-stats")
async def reset_stats(password_data: dict = Depends(require_body_password)):
    """重置 API 调用统计数据。"""
    try:
        await api_stats_manager.reset()
        request_registry.reset()
        return {"status": "success", "message": "API调用统计数据已重置"}
    except HTTPException:
        raise
    except Exception as e:
        raise HTTPException(status_code=500, detail=f"重置失败：{str(e)}")


@runtime.dashboard_router.post("/clear-logs")
async def clear_logs(password_data: dict = Depends(require_body_password)):
    """手动清空面板运行日志。

    自动策略（定时淘汰 + 环形缓冲满时淘汰）之外的手动出口：
    清空两个 LogManager 与 /api/logs 增量 feed，并轮换 feed 实例 ID
    让前端丢弃本地缓存。运行中的请求与统计数据不受影响。
    """
    try:
        clear_all_logs(reason="面板手动清空：运行日志已清空")
        return {"status": "success", "message": "运行日志已清空"}
    except HTTPException:
        raise
    except Exception as e:
        raise HTTPException(status_code=500, detail=f"清空日志失败：{str(e)}")


@runtime.dashboard_router.get("/runtime-data")
async def get_runtime_data(after: int = Query(0, ge=0), _: None = Depends(require_dashboard_token)):
    """Lightweight per-process request snapshot; no config or key aggregation."""
    return request_registry.snapshot(after)


@runtime.dashboard_router.get("/logs")
async def get_logs(after: int = Query(0, ge=0), _: None = Depends(require_dashboard_token)):
    """Bounded incremental feed with restart and eviction detection."""
    return get_log_feed(after)
