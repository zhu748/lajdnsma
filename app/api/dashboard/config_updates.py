"""配置热更新端点：POST /update-config。

采用声明式工厂 + 专用副作用 handler 组合：
- 简单标量配置（int / bool / str）由工厂函数统一生成，避免重复样板；
- 带副作用的配置（Vertex 同步、模型刷新、密钥池、PVP、调试抓包、GitHub Token 等）
  保留独立小 handler；
- 公共类型校验收敛为 _bool_setting / _int_setting / _float_setting / _str_setting。
"""
import asyncio
import math
import re

from fastapi import Depends, HTTPException

from app.api.dashboard import runtime
from app.api.dashboard.auth import require_body_password
from app.api.dashboard.model_mapping import (
    _validate_claude_model_mapping,
    _validate_responses_model_mapping,
)
from app.config.persistence import save_settings
from app.observability.redaction import format_key_hex_id
from app.services import GeminiClient
from app.utils import deploy_info
from app.utils.debug_capture import debug_capture_store
from app.utils.logging import log
from app.utils.pvp import resolve_pvp_key, sanitize_pvp_selector
from app.vertex.credentials_manager import prepare_json_credentials
from app.vertex.model_loader import refresh_models_config_cache
from app.vertex.vertex_ai_init import reset_client_pool
import app.config.settings as settings
import app.vertex.config as app_config


# ---------------------------------------------------------------------------
# 类型校验助手与声明式 handler 工厂
# ---------------------------------------------------------------------------


def _bool_setting(config_value) -> bool:
    if not isinstance(config_value, bool):
        raise HTTPException(status_code=422, detail="参数类型错误：应为布尔值")
    return config_value


def _int_setting(config_value, *, err_msg: str, min_allowed: int) -> int:
    """Accept integer values without silently truncating floats or booleans."""
    try:
        if isinstance(config_value, bool) or not isinstance(config_value, (int, str, float)):
            raise ValueError(err_msg)
        if isinstance(config_value, float) and (
            not math.isfinite(config_value) or not config_value.is_integer()
        ):
            raise ValueError(err_msg)
        value = int(config_value)
        if value < min_allowed:
            raise ValueError(err_msg)
        return value
    except (TypeError, ValueError, OverflowError):
        raise HTTPException(status_code=422, detail=f"参数类型错误：{err_msg}，应为整数") from None


def _float_setting(config_value, *, err_msg: str) -> float:
    try:
        if isinstance(config_value, bool) or not isinstance(config_value, (int, str, float)):
            raise ValueError(err_msg)
        value = float(config_value)
        if not math.isfinite(value) or value <= 0:
            raise ValueError(err_msg)
        return value
    except (TypeError, ValueError, OverflowError):
        raise HTTPException(
            status_code=422, detail=f"参数类型错误：{err_msg}，应为有限数字"
        ) from None


def _str_setting(config_value, *, err_msg: str = "参数类型错误：应为字符串") -> str:
    if not isinstance(config_value, str):
        raise HTTPException(status_code=422, detail=err_msg)
    return config_value


def _make_int_handler(attr: str, label: str, *, err_msg: str, min_allowed: int = 1):
    async def _handler(config_value):
        value = _int_setting(config_value, err_msg=err_msg, min_allowed=min_allowed)
        setattr(settings, attr, value)
        log("info", f"{label}已更新为：{value}")

    return _handler


def _make_bool_handler(attr: str, label: str):
    async def _handler(config_value):
        value = _bool_setting(config_value)
        setattr(settings, attr, value)
        log("info", f"{label}已更新为：{value}")

    return _handler


async def _refresh_available_models(
    keys,
    *,
    probe_msg: str,
    success_msg: str,
    empty_msg: str | None = None,
    error_msg: str = "刷新可用模型列表时发生错误: {error}",
):
    """遍历 keys 逐个尝试拉取可用模型列表，成功即停。"""
    try:
        for key in keys:
            key_id = format_key_hex_id(key).removeprefix("key#")
            log("info", probe_msg.format(key_id=key_id))
            all_models = await GeminiClient.list_available_models(key)
            GeminiClient.AVAILABLE_MODELS = [
                model.replace("models/", "") for model in all_models
            ]
            if GeminiClient.AVAILABLE_MODELS:
                log("info", success_msg.format(count=len(GeminiClient.AVAILABLE_MODELS)))
                return
        if empty_msg:
            log("warning", empty_msg)
    except Exception as e:
        log("warning", error_msg.format(error=str(e)))


# ---------------------------------------------------------------------------
# 带副作用或自定义逻辑的专用 handler
# ---------------------------------------------------------------------------


async def _update_fake_streaming(config_value):
    value = _bool_setting(config_value)
    settings.FAKE_STREAMING = value
    log("info", f"假流式请求已更新为：{value}")
    try:
        app_config.update_config("FAKE_STREAMING", value)
        log("info", f"已同步更新Vertex中的假流式设置为：{value}")
    except Exception as e:
        log("warning", f"更新Vertex假流式设置时出错: {str(e)}")


async def _update_fake_streaming_interval(config_value):
    value = _float_setting(config_value, err_msg="假流式间隔必须大于0")
    settings.FAKE_STREAMING_INTERVAL = value
    log("info", f"假流式间隔已更新为：{value}")
    try:
        app_config.update_config("FAKE_STREAMING_INTERVAL", value)
        log("info", f"已同步更新Vertex中的假流式间隔设置为：{value}")
    except Exception as e:
        log("warning", f"更新Vertex假流式间隔设置时出错: {str(e)}")


async def _update_search_mode(config_value):
    value = _bool_setting(config_value)
    settings.search["search_mode"] = value
    log("info", f"联网搜索模式已更新为：{value}")
    try:
        runtime.key_manager._reset_key_stack()
    except Exception as e:
        log("warning", f"刷新可用模型列表时发生错误: {str(e)}")
    await _refresh_available_models(
        runtime.key_manager.api_keys,
        probe_msg="使用API密钥 key#{key_id} 刷新可用模型列表",
        success_msg="可用模型列表已更新，当前模型数量：{count}",
        empty_msg="没有可用的API密钥，无法刷新可用模型列表",
    )


async def _update_search_prompt(config_value):
    value = _str_setting(config_value)
    settings.search["search_prompt"] = value
    log("info", f"联网搜索提示已更新为：{value}")


async def _update_vertex_express_api_key(config_value):
    value = _str_setting(config_value)
    # 空字符串或 "true"（前端占位态）保留原密钥
    if not value or value.lower() == "true":
        log("info", "Vertex Express API Key未更新，因为值为空或为'true'")
        return

    app_config.update_config("VERTEX_EXPRESS_API_KEY", value)
    log(
        "info",
        f"Vertex Express API Key已更新，共{len(app_config.VERTEX_EXPRESS_API_KEY_VAL)}个有效密钥",
    )
    try:
        refresh_success = await refresh_models_config_cache()
        if refresh_success:
            log("info", "更新Express API Key后成功刷新模型配置")
        else:
            log(
                "warning",
                "更新Express API Key后刷新模型配置失败，将使用默认模型或现有缓存",
            )
    except Exception as e:
        log("warning", f"尝试刷新模型配置时出错: {str(e)}")


async def _update_google_credentials_json(config_value):
    value = _str_setting(
        config_value, err_msg="参数类型错误：Google Credentials JSON 应为字符串"
    ).strip()
    if not value or value.lower() == "true":
        return {"status": "success", "message": "Google Credentials JSON 未更新，保留原凭证"}
    manager = runtime.credential_manager
    if manager is None:
        raise HTTPException(status_code=503, detail="凭证管理器尚未初始化")
    try:
        prepared = await asyncio.to_thread(prepare_json_credentials, value)
    except ValueError as exc:
        raise HTTPException(status_code=422, detail=str(exc)) from None

    manager.replace_json_string_credentials(prepared)
    app_config.update_config("GOOGLE_CREDENTIALS_JSON", value)
    reset_client_pool()
    log("info", f"Google Credentials JSON 已更新，共 {len(prepared)} 个凭证")


_VALID_THINKING_LEVELS = frozenset(
    {"minimal", "low", "medium", "high", "off", "none", "disable", "disabled", "dynamic", "auto"}
)


async def _update_max_thinking_model_levels(config_value):
    if not isinstance(config_value, dict):
        raise HTTPException(
            status_code=422,
            detail="参数类型错误：max_thinking_model_levels 应为 JSON 对象（模型名 → 等级）",
        )
    cleaned = {}
    for k, v in config_value.items():
        key = str(k).strip()
        if not key:
            continue
        if isinstance(v, bool) or not isinstance(v, (str, int, float)):
            raise HTTPException(
                status_code=422,
                detail=(
                    f"模型 {key} 的思考等级值无效："
                    "应为 minimal/low/medium/high、off、dynamic 或数字"
                ),
            )
        if isinstance(v, str) and v.strip().lower() in _VALID_THINKING_LEVELS:
            cleaned[key] = v.strip().lower()
        else:
            cleaned[key] = _int_setting(
                v, err_msg=f"模型 {key} 的 budget 必须为不小于 -1 的整数", min_allowed=-1
            )
    settings.MAX_THINKING_MODEL_LEVELS = cleaned
    log("info", f"按模型思考等级已更新，共 {len(cleaned)} 项")


async def _update_gemini_api_keys(config_value):
    if not isinstance(config_value, str):
        raise HTTPException(
            status_code=422, detail="参数类型错误：API密钥应为逗号分隔的字符串"
        )
    normalized = config_value.replace("\n", ",").replace("\r", ",")
    new_keys = [key.strip() for key in normalized.split(",") if key.strip()]
    if not new_keys:
        raise HTTPException(status_code=400, detail="未提供有效的API密钥")

    current_keys = [
        key.strip()
        for key in (settings.GEMINI_API_KEYS.split(",") if settings.GEMINI_API_KEYS else [])
        if key.strip()
    ]
    settings.GEMINI_API_KEYS = ",".join(list(set(current_keys + new_keys)))

    added_key_count = 0
    for key in new_keys:
        if key not in runtime.key_manager.api_keys:
            runtime.key_manager.api_keys.append(key)
            added_key_count += 1
    runtime.key_manager._reset_key_stack()

    if not GeminiClient.AVAILABLE_MODELS:
        await _refresh_available_models(
            new_keys,
            probe_msg="使用新添加的API密钥 key#{key_id} 获取可用模型列表",
            success_msg="成功获取可用模型列表，共 {count} 个模型",
            error_msg="获取可用模型列表时发生错误: {error}",
        )
    log(
        "info",
        f"已添加 {added_key_count} 个新API密钥，当前共有 {len(runtime.key_manager.api_keys)} 个",
    )


async def _update_key_rotation_strategy(config_value):
    if not isinstance(config_value, str):
        raise HTTPException(
            status_code=422,
            detail="参数类型错误：key_rotation_strategy 应为字符串 'fill' 或 'polling'",
        )
    normalized = config_value.strip().lower()
    if normalized not in ("fill", "polling"):
        raise HTTPException(
            status_code=422,
            detail=f"不支持的 key_rotation_strategy 值：{config_value}（仅支持 'fill' 或 'polling'）",
        )
    settings.KEY_ROTATION_STRATEGY = normalized
    runtime.key_manager._reset_key_stack()
    desc = "固定使用一个密钥直到额度耗尽" if normalized == "fill" else "轮询使用全部密钥"
    log("info", f"密钥轮换策略已更新为：{normalized} （{desc}）")


async def _update_pvp_mode(config_value):
    if not isinstance(config_value, bool):
        raise HTTPException(
            status_code=422, detail="参数类型错误：pvp_mode 应为布尔值"
        )
    settings.PVP_MODE = config_value
    log("info", f"PVP 模式已更新为：{config_value}")
    if config_value and not str(getattr(settings, "PVP_KEY", "") or "").strip():
        log(
            "warning",
            "PVP 模式已开启但未指定 Key（pvp_key 为空），"
            "本次开启不会生效；请在面板填写指定 Key",
        )


async def _update_pvp_key(config_value):
    if not isinstance(config_value, str):
        raise HTTPException(status_code=422, detail="参数类型错误：pvp_key 应为字符串")
    selector = sanitize_pvp_selector(config_value)
    settings.PVP_KEY = selector
    if not selector:
        log("info", "PVP 指定密钥已清空（PVP 模式将不再生效）")
        return
    try:
        resolved = resolve_pvp_key(runtime.key_manager, force=True)
    except Exception:
        resolved = None
    if resolved:
        log("info", f"PVP 指定密钥已设置，匹配到 {format_key_hex_id(resolved)}")
    else:
        log(
            "warning",
            "PVP 指定密钥已保存，但当前密钥池未匹配到该标识；"
            "密钥池变化后自动生效，期间回退正常轮换策略",
        )


def _make_model_mapping_handler(validator, default_attr: str, aliases_attr: str, label: str, *, is_aliases: bool):
    async def _handler(config_value):
        if is_aliases:
            _, aliases = validator(getattr(settings, default_attr), config_value)
            setattr(settings, aliases_attr, aliases)
            log("info", f"{label} 模型别名已更新，共 {len(aliases)} 条")
        else:
            value, _ = validator(config_value, getattr(settings, aliases_attr))
            setattr(settings, default_attr, value)
            log("info", f"{label} 默认模型已更新为：{value or '自动选择'}")

    return _handler


async def _update_debug_mode(config_value):
    value = _bool_setting(config_value)
    settings.DEBUG_MODE = value
    if value:
        log("info", "调试模式已开启：将完整记录上游请求与模型回复（仅支持下载导出）")
    else:
        log("info", "调试模式已关闭")


def _make_debug_limit_handler(
    attr: str,
    *,
    err_msg: str,
    min_allowed: int,
    max_allowed: int,
    max_err_msg: str,
    log_label: str,
    unit: str,
):
    async def _handler(config_value):
        value = _int_setting(config_value, err_msg=err_msg, min_allowed=min_allowed)
        if value > max_allowed:
            raise HTTPException(status_code=422, detail=max_err_msg)
        setattr(settings, attr, value)
        removed = await asyncio.to_thread(debug_capture_store.apply_retention_limits)
        suffix = f"（已按新上限清理 {removed} 条旧记录）" if removed else ""
        log("info", f"{log_label}已更新为：{value} {unit}{suffix}")

    return _handler


async def _update_github_token(config_value):
    token = _str_setting(config_value, err_msg="参数类型错误：GitHub Token 应为字符串").strip()
    if token:
        if any(ch.isspace() for ch in token):
            raise HTTPException(
                status_code=422, detail="参数格式错误：GitHub Token 不能包含空格或换行"
            )
        if not re.fullmatch(r"[A-Za-z0-9_-]+", token):
            raise HTTPException(
                status_code=422,
                detail="参数格式错误：GitHub Token 只能包含字母、数字、下划线和连字符",
            )
        if not 20 <= len(token) <= 255:
            raise HTTPException(
                status_code=422, detail="参数格式错误：GitHub Token 长度应在 20 到 255 之间"
            )

    source = deploy_info.save_github_token(token)
    hint = deploy_info.mask_token(deploy_info.github_token())
    if not token:
        log("info", "GitHub Token 已清除（上游比对将退回匿名调用，可能被限流）")
        message = "GitHub Token 已清除"
    elif source == "env":
        log("info", f"GitHub Token 已保存（{hint}），但环境变量优先，当前生效的是环境变量里的值")
        message = "GitHub Token 已保存；当前生效的是环境变量中的 token"
    else:
        log("info", f"GitHub Token 已保存（{hint}，来源 {source}）")
        message = "GitHub Token 已保存"

    return {
        "status": "success",
        "message": message,
        "github_token_set": bool(deploy_info.github_token()),
        "github_token_hint": hint,
        "github_token_source": source,
    }


# ---------------------------------------------------------------------------
# 注册表与端点
# ---------------------------------------------------------------------------

CONFIG_HANDLERS = {
    # 限流 / 并发 / 重试
    "max_requests_per_minute": _make_int_handler(
        "MAX_REQUESTS_PER_MINUTE", "每分钟请求限制", err_msg="每分钟请求限制必须大于0", min_allowed=1
    ),
    "max_requests_per_day_per_ip": _make_int_handler(
        "MAX_REQUESTS_PER_DAY_PER_IP", "每IP每日请求限制", err_msg="每IP每日请求限制必须大于0", min_allowed=1
    ),
    "concurrent_requests": _make_int_handler(
        "CONCURRENT_REQUESTS", "并发请求数", err_msg="并发请求数必须大于0", min_allowed=1
    ),
    "increase_concurrent_on_failure": _make_int_handler(
        "INCREASE_CONCURRENT_ON_FAILURE", "失败时增加的并发数", err_msg="失败时增加的并发数不能为负数", min_allowed=0
    ),
    "max_concurrent_requests": _make_int_handler(
        "MAX_CONCURRENT_REQUESTS", "最大并发请求数", err_msg="最大并发请求数必须大于0", min_allowed=1
    ),
    "max_retry_num": _make_int_handler(
        "MAX_RETRY_NUM", "最大重试次数", err_msg="最大重试次数必须大于0", min_allowed=1
    ),
    "max_empty_responses": _make_int_handler(
        "MAX_EMPTY_RESPONSES", "空响应重试次数", err_msg="空响应重试次数不能为负数", min_allowed=0
    ),
    # 流式 / 随机字符串 / 联网搜索 / 调试模式
    "fake_streaming": _update_fake_streaming,
    "fake_streaming_interval": _update_fake_streaming_interval,
    "random_string": _make_bool_handler("RANDOM_STRING", "随机字符串"),
    "random_string_length": _make_int_handler(
        "RANDOM_STRING_LENGTH", "随机字符串长度", err_msg="随机字符串长度必须大于0", min_allowed=1
    ),
    "search_mode": _update_search_mode,
    "search_prompt": _update_search_prompt,
    "debug_mode": _update_debug_mode,
    "debug_max_records": _make_debug_limit_handler(
        "DEBUG_MAX_RECORDS",
        err_msg="调试会话保存数量必须为大于 0 的整数",
        min_allowed=1,
        max_allowed=10000,
        max_err_msg="参数超出范围：调试会话保存数量不能超过 10000",
        log_label="调试会话保存数量上限",
        unit="条",
    ),
    "debug_max_total_mb": _make_debug_limit_handler(
        "DEBUG_MAX_TOTAL_MB",
        err_msg="调试抓包容量上限必须为不小于 10 的整数（MB）",
        min_allowed=10,
        max_allowed=10240,
        max_err_msg="参数超出范围：调试抓包容量上限不能超过 10240 MB",
        log_label="调试抓包容量上限",
        unit="MB",
    ),
    # Vertex
    "enable_vertex": _make_bool_handler("ENABLE_VERTEX", "Vertex AI "),
    "enable_vertex_express": _make_bool_handler("ENABLE_VERTEX_EXPRESS", "Vertex Express"),
    "vertex_express_api_key": _update_vertex_express_api_key,
    "google_credentials_json": _update_google_credentials_json,
    # 思考
    "enable_thinking": _make_bool_handler("ENABLE_THINKING", "思考功能总开关"),
    "max_thinking": _make_bool_handler("MAX_THINKING", "最高思考强度"),
    "max_thinking_model_levels": _update_max_thinking_model_levels,
    # 密钥池 / 轮换 / PVP
    "gemini_api_keys": _update_gemini_api_keys,
    "key_rotation_strategy": _update_key_rotation_strategy,
    "pvp_mode": _update_pvp_mode,
    "pvp_key": _update_pvp_key,
    "pvp_max_retries": _make_int_handler(
        "PVP_MAX_RETRIES", "PVP 最大重试次数", err_msg="PVP 最大重试次数必须大于等于 1", min_allowed=1
    ),
    # 模型映射
    "responses_default_model": _make_model_mapping_handler(
        _validate_responses_model_mapping, "RESPONSES_DEFAULT_MODEL", "RESPONSES_MODEL_ALIASES", "Responses", is_aliases=False
    ),
    "responses_model_aliases": _make_model_mapping_handler(
        _validate_responses_model_mapping, "RESPONSES_DEFAULT_MODEL", "RESPONSES_MODEL_ALIASES", "Responses", is_aliases=True
    ),
    "claude_default_model": _make_model_mapping_handler(
        _validate_claude_model_mapping, "CLAUDE_DEFAULT_MODEL", "CLAUDE_MODEL_ALIASES", "Claude", is_aliases=False
    ),
    "claude_model_aliases": _make_model_mapping_handler(
        _validate_claude_model_mapping, "CLAUDE_DEFAULT_MODEL", "CLAUDE_MODEL_ALIASES", "Claude", is_aliases=True
    ),
    # 部署信息（GitHub 上游比对）
    "github_token": _update_github_token,
}


@runtime.dashboard_router.post("/update-config")
async def update_config(config_data: dict = Depends(require_body_password)):
    """更新配置项（按 CONFIG_HANDLERS 注册表分派）。"""
    config_key = config_data.get("key")
    config_value = config_data.get("value")

    if not isinstance(config_key, str) or not config_key:
        raise HTTPException(status_code=400, detail="配置项键名必须为非空字符串")

    handler = CONFIG_HANDLERS.get(config_key)
    if handler is None:
        raise HTTPException(status_code=400, detail=f"不支持的配置项：{config_key}")

    try:
        custom_response = await handler(config_value)
        if custom_response is not None:
            return custom_response
        save_settings()
        return {"status": "success", "message": f"配置项 {config_key} 已更新"}
    except HTTPException:
        raise
    except Exception as e:
        log("error", f"更新配置项 {config_key} 失败: {e}")
        raise HTTPException(status_code=500, detail="更新配置失败，请查看服务端日志")
