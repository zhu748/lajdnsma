"""Vertex 配置视图：镜像主配置 settings 并提供热更新与 Express key 解析。"""
import os
from urllib.parse import urlparse

from app.config import settings
from app.utils.logging import vertex_log


def _parse_express_keys(raw: str | None) -> list[str]:
    if not raw:
        return []
    return [key.strip() for key in str(raw).split(",") if key.strip()]


if not hasattr(settings, "CREDENTIALS_DIR"):
    settings.CREDENTIALS_DIR = os.path.join(settings.STORAGE_DIR, "credentials")

CREDENTIALS_DIR = settings.CREDENTIALS_DIR
API_KEY = getattr(settings, "PASSWORD", "")
GOOGLE_CREDENTIALS_JSON = getattr(settings, "GOOGLE_CREDENTIALS_JSON", "")
PROJECT_ID = os.environ.get("VERTEX_PROJECT_ID", "")
LOCATION = os.environ.get("VERTEX_LOCATION", "us-central1")

default_models_config_url = (
    "https://raw.githubusercontent.com/gzzhongqi/vertex2openai/refs/heads/main/vertexModels.json"
)
MODELS_CONFIG_URL = os.environ.get("VERTEX_MODELS_CONFIG_URL", default_models_config_url)
VERTEX_EXPRESS_API_KEY_VAL = _parse_express_keys(getattr(settings, "VERTEX_EXPRESS_API_KEY", ""))
FAKE_STREAMING_ENABLED = bool(getattr(settings, "FAKE_STREAMING", False))
FAKE_STREAMING_INTERVAL_SECONDS = float(getattr(settings, "FAKE_STREAMING_INTERVAL", 1.0))

try:
    _models_host = urlparse(MODELS_CONFIG_URL).netloc or "unknown"
except Exception:
    _models_host = "unknown"
vertex_log(
    "debug",
    f"Vertex 配置已初始化：凭证目录={CREDENTIALS_DIR}，模型源={_models_host}，"
    f"Express 密钥={len(VERTEX_EXPRESS_API_KEY_VAL)}，伪流式={FAKE_STREAMING_ENABLED}",
)


def resolve_express_api_keys() -> list[str]:
    """解析可用的 Vertex Express API Key 列表（settings 优先，其次模块镜像）。"""
    keys = _parse_express_keys(getattr(settings, "VERTEX_EXPRESS_API_KEY", ""))
    if keys:
        return keys
    return list(VERTEX_EXPRESS_API_KEY_VAL)


def reload_config() -> None:
    """重新从主 settings 同步 Vertex 镜像配置（在持久化设置加载后调用）。"""
    global GOOGLE_CREDENTIALS_JSON, VERTEX_EXPRESS_API_KEY_VAL, API_KEY
    global FAKE_STREAMING_ENABLED, FAKE_STREAMING_INTERVAL_SECONDS

    GOOGLE_CREDENTIALS_JSON = getattr(settings, "GOOGLE_CREDENTIALS_JSON", "")
    VERTEX_EXPRESS_API_KEY_VAL = _parse_express_keys(getattr(settings, "VERTEX_EXPRESS_API_KEY", ""))
    API_KEY = getattr(settings, "PASSWORD", "")
    FAKE_STREAMING_ENABLED = bool(getattr(settings, "FAKE_STREAMING", False))
    FAKE_STREAMING_INTERVAL_SECONDS = float(getattr(settings, "FAKE_STREAMING_INTERVAL", 1.0))

    vertex_log(
        "debug",
        f"Vertex 配置已重载：Express 密钥={len(VERTEX_EXPRESS_API_KEY_VAL)}，"
        f"伪流式={FAKE_STREAMING_ENABLED}（间隔 {FAKE_STREAMING_INTERVAL_SECONDS}s）",
    )


def update_config(name: str, value) -> None:
    """更新 Vertex 配置（写主 settings 并同步镜像全局变量，不再污染进程 os.environ）。"""
    global API_KEY, GOOGLE_CREDENTIALS_JSON, PROJECT_ID, LOCATION
    global MODELS_CONFIG_URL, VERTEX_EXPRESS_API_KEY_VAL
    global FAKE_STREAMING_ENABLED, FAKE_STREAMING_INTERVAL_SECONDS

    if name == "VERTEX_API_KEY":
        settings.PASSWORD = value
        API_KEY = value
        vertex_log("info", "API 密钥已更新")
    elif name == "GOOGLE_CREDENTIALS_JSON":
        settings.GOOGLE_CREDENTIALS_JSON = value
        GOOGLE_CREDENTIALS_JSON = value
        vertex_log("info", "Google JSON 凭证已更新")
    elif name == "VERTEX_PROJECT_ID":
        PROJECT_ID = value
        vertex_log("info", f"项目编号已更新为：{value}")
    elif name == "VERTEX_LOCATION":
        LOCATION = value
        vertex_log("info", f"服务区域已更新为：{value}")
    elif name == "VERTEX_MODELS_CONFIG_URL":
        MODELS_CONFIG_URL = value
        vertex_log("info", "模型配置地址已更新")
    elif name == "VERTEX_EXPRESS_API_KEY":
        settings.VERTEX_EXPRESS_API_KEY = value
        VERTEX_EXPRESS_API_KEY_VAL = _parse_express_keys(value)
        vertex_log(
            "info",
            f"Vertex Express 密钥已更新，当前共 {len(VERTEX_EXPRESS_API_KEY_VAL)} 个",
        )
    elif name == "FAKE_STREAMING":
        settings.FAKE_STREAMING = bool(value)
        FAKE_STREAMING_ENABLED = bool(value)
        vertex_log("info", f"伪流式开关已更新为：{FAKE_STREAMING_ENABLED}")
    elif name == "FAKE_STREAMING_INTERVAL":
        settings.FAKE_STREAMING_INTERVAL = float(value)
        FAKE_STREAMING_INTERVAL_SECONDS = float(value)
        vertex_log("info", f"伪流式保活间隔已更新为：{FAKE_STREAMING_INTERVAL_SECONDS} 秒")
    else:
        vertex_log("warning", f"未知配置项：{name}")
