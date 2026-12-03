"""远程 vertexModels.json 的拉取 / 解析 / 缓存（full-jitter 退避重试）。"""
import asyncio
import json
from typing import Dict, List, Optional
from urllib.parse import urlparse

import httpx

import app.vertex.config as app_config
from app.config import settings
from app.utils.http_client import get_async_client
from app.utils.logging import vertex_log
from app.utils.stealth import full_jitter_backoff
from app.vertex.model_names import EXPRESS_PREFIX

_model_cache: Optional[Dict[str, List[str]]] = None
_cache_lock = asyncio.Lock()


def _validate_models_payload(data) -> Optional[str]:
    """校验远程模型配置 JSON 结构，合法返回 None，否则返回错误说明。"""
    if not isinstance(data, dict):
        return f"模型配置不是有效的JSON对象: {type(data)}"
    for field in ("vertex_models", "vertex_express_models"):
        if field not in data:
            return f"模型配置缺少'{field}'字段"
        if not isinstance(data[field], list):
            return f"'{field}'不是列表: {type(data[field])}"
    return None


async def fetch_and_parse_models_config() -> Optional[Dict[str, List[str]]]:
    """拉取并解析远程模型配置 JSON；失败时返回 None（避免误覆写已有缓存）。"""
    models_config_url = (
        settings.MODELS_CONFIG_URL
        if getattr(settings, "MODELS_CONFIG_URL", None)
        else app_config.MODELS_CONFIG_URL
    )
    if not models_config_url:
        vertex_log("error", "未配置模型配置地址 MODELS_CONFIG_URL")
        return {"vertex_models": [], "vertex_express_models": []}

    host = urlparse(models_config_url).netloc or "unknown"
    vertex_log("info", f"正在从 {host} 获取模型配置")

    max_retries = 3
    for retry in range(max_retries):
        error_reason = ""
        try:
            client = await get_async_client()
            response = await client.get(models_config_url, timeout=30.0)
            response.raise_for_status()
            data = response.json()
            validation_error = _validate_models_payload(data)
            if validation_error is None:
                vertex_log(
                    "info",
                    f"成功获取和解析模型配置。找到 {len(data['vertex_models'])} 个标准模型和 "
                    f"{len(data['vertex_express_models'])} 个Express模型。",
                )
                return {
                    "vertex_models": data["vertex_models"],
                    "vertex_express_models": [
                        f"{EXPRESS_PREFIX}{model_name}"
                        for model_name in data["vertex_express_models"]
                    ],
                }
            error_reason = validation_error
        except httpx.RequestError as e:
            error_reason = f"HTTP请求失败: {e}"
        except json.JSONDecodeError as e:
            error_reason = f"JSON解析失败: {e}"
        except Exception as e:
            error_reason = f"获取/解析模型配置异常: {e}"

        vertex_log("error", f"{error_reason} ({retry + 1}/{max_retries})")
        if retry < max_retries - 1:
            delay = full_jitter_backoff(retry + 1, base=1.0, cap=4.0)
            vertex_log("info", f"将在{delay:.2f}秒后重试...")
            await asyncio.sleep(delay)

    vertex_log("error", f"模型配置在 {max_retries} 次尝试后仍然失败，放弃刷新")
    return None


async def get_models_config() -> Dict[str, List[str]]:
    """返回缓存的 Vertex 模型配置；首次为空时尝试拉取，失败则回退空结构。"""
    global _model_cache
    async with _cache_lock:
        if _model_cache is None:
            vertex_log("info", "模型缓存为空，正在获取配置")
            _model_cache = await fetch_and_parse_models_config()
            if _model_cache is None:
                vertex_log("warning", "模型配置获取或解析失败，使用默认空配置")
                _model_cache = {"vertex_models": [], "vertex_express_models": []}
    return _model_cache


async def get_vertex_models() -> List[str]:
    config = await get_models_config()
    return config.get("vertex_models", [])


async def get_vertex_express_models() -> List[str]:
    config = await get_models_config()
    return config.get("vertex_express_models", [])


async def refresh_models_config_cache() -> bool:
    """强制刷新模型配置缓存，失败时保留旧缓存并返回 False。"""
    global _model_cache
    vertex_log("info", "正在刷新模型配置缓存")
    async with _cache_lock:
        new_config = await fetch_and_parse_models_config()
        if new_config is not None:
            _model_cache = new_config
            vertex_log("info", "模型配置缓存刷新成功")
            return True
        vertex_log("error", "模型配置缓存刷新失败")
        return False
