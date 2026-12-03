"""全部环境变量配置（密码 / 密钥 / 轮换 / 缓存 / prefill / PVP 等）。"""
import logging
import os
import pathlib

from app.config.schema import (
    env_bool,
    env_csv_list,
    env_csv_set,
    env_float,
    env_int,
    env_json_dict,
    env_str,
)

# 标记本模块受 app.config.schema 显式白名单管理（persistence.py 据此启用严格白名单持久化）
_SCHEMA_MANAGED = True

# ---------- 基础鉴权与密钥池 ----------

# Fail-closed: 未设置 PASSWORD 时默认为空串，入站鉴权拒绝所有请求直到显式配置密码。
PASSWORD = env_str("PASSWORD", "", strip_quotes=True)
WEB_PASSWORD = env_str("WEB_PASSWORD", PASSWORD, strip_quotes=True)
GEMINI_API_KEYS = env_str("GEMINI_API_KEYS", "")

# Key rotation strategy: "fill" (sticky, default) or "polling" (round-robin).
KEY_ROTATION_STRATEGY = env_str("KEY_ROTATION_STRATEGY", "fill", strip_space=True).lower()

# 假流式默认关闭（固定间隔心跳与分块特征易暴露代理），按需显式开启。
FAKE_STREAMING = env_bool("FAKE_STREAMING", False)

# 配置持久化存储目录（中性路径默认，不暴露上游项目名）
STORAGE_DIR = env_str("STORAGE_DIR", "/data/settings/")
ENABLE_STORAGE = env_bool("ENABLE_STORAGE", False)

# ---------- 并发 / 重试 / 缓存 ----------

CONCURRENT_REQUESTS = env_int("CONCURRENT_REQUESTS", 1, min_value=1)
INCREASE_CONCURRENT_ON_FAILURE = env_int("INCREASE_CONCURRENT_ON_FAILURE", 0, min_value=0)
MAX_CONCURRENT_REQUESTS = env_int("MAX_CONCURRENT_REQUESTS", 3, min_value=1)

CACHE_EXPIRY_TIME = env_int("CACHE_EXPIRY_TIME", 21600, min_value=0)  # 默认 6 小时
MAX_CACHE_ENTRIES = env_int("MAX_CACHE_ENTRIES", 500, min_value=0)
CALCULATE_CACHE_ENTRIES = env_int("CALCULATE_CACHE_ENTRIES", 6, min_value=0)
PRECISE_CACHE = env_bool("PRECISE_CACHE", False)

# ---------- 面板日志与会话 ----------

# 运行日志保留时长（小时，默认 24；0 表示不按时间清理，仅依赖环形缓冲与每日 15:00 清空）
LOG_RETENTION_HOURS = env_float("LOG_RETENTION_HOURS", 24.0, min_value=0.0)
DASHBOARD_SESSION_TTL_DAYS = env_int("DASHBOARD_SESSION_TTL_DAYS", 30, min_value=1)

# ---------- 调试抓包（完整无截断，仅支持下载导出与清理） ----------

DEBUG_MODE = env_bool("DEBUG_MODE", False)
DEBUG_MAX_RECORDS = env_int("DEBUG_MAX_RECORDS", 100, min_value=1)
DEBUG_MAX_TOTAL_MB = env_int("DEBUG_MAX_TOTAL_MB", 200, min_value=10)
DEBUG_CAPTURE_DIR = env_str("DEBUG_CAPTURE_DIR", "", strip_space=True)

# ---------- Vertex AI ----------

ENABLE_VERTEX = env_bool("ENABLE_VERTEX", False)
GOOGLE_CREDENTIALS_JSON = env_str("GOOGLE_CREDENTIALS_JSON", "")
ENABLE_VERTEX_EXPRESS = env_bool("ENABLE_VERTEX_EXPRESS", False)
VERTEX_EXPRESS_API_KEY = env_str("VERTEX_EXPRESS_API_KEY", "")

# ---------- 联网搜索与伪装 ----------

search = {
    "search_mode": env_bool("SEARCH_MODE", False),
    "search_prompt": env_str(
        "SEARCH_PROMPT",
        "（使用搜索工具联网搜索，需要在content中结合搜索内容）",
        strip_quotes=True,
    ),
}

RANDOM_STRING = env_bool("RANDOM_STRING", True)
RANDOM_STRING_LENGTH = env_int("RANDOM_STRING_LENGTH", 5, min_value=1)

# ---------- Prefill / model-turn 结尾兼容补丁 ----------
# 新世代模型（3.5-flash-lite 与 3.6+/4+/*-latest）拒绝以 model turn 结尾的请求。
# 判断逻辑与共享常量见 app/features/prefill/detector.py（兼容重导出于 app/utils/model_mapping.py）。
_DEFAULT_PREFILL_PROMPT = (
    "Continue the immediately preceding assistant response. "
    "Output only its continuation; do not repeat, explain, or restart it."
)
PREFILL_FIX = env_bool("PREFILL_FIX", True)
PREFILL_FIX_PROMPT = (
    env_str("PREFILL_FIX_PROMPT", _DEFAULT_PREFILL_PROMPT, strip_space=True, strip_quotes=True)
    or _DEFAULT_PREFILL_PROMPT
)
PREFILL_FIX_STRIP_ECHO = env_bool("PREFILL_FIX_STRIP_ECHO", True)
PREFILL_FIX_MODELS = env_csv_list("PREFILL_FIX_MODELS")
PREFILL_FIX_EXCLUDE_MODELS = env_csv_list("PREFILL_FIX_EXCLUDE_MODELS")

# ---------- 思考配置（见 app/utils/thinking.py） ----------

ENABLE_THINKING = env_bool("ENABLE_THINKING", True)
MAX_THINKING = env_bool("MAX_THINKING", True)
MAX_THINKING_MODEL_LEVELS = env_json_dict("MAX_THINKING_MODEL_LEVELS", strip_keys=True)
MAX_EMPTY_RESPONSES = env_int("MAX_EMPTY_RESPONSES", 5, min_value=0)

# ---------- PVP 模式（指定单 Key 持续重试，见 app/utils/pvp.py） ----------
# 长度 >= 20 且不含 "#" 视为完整密钥，仅保留尾 6 位，防止 settings.json 落盘明文。
PVP_MODE = env_bool("PVP_MODE", False)
_raw_pvp_key = env_str("PVP_KEY", "", strip_space=True)
PVP_KEY = (
    _raw_pvp_key
    if len(_raw_pvp_key) < 20 or "#" in _raw_pvp_key
    else _raw_pvp_key[-6:]
)
PVP_MAX_RETRIES = env_int("PVP_MAX_RETRIES", 50, min_value=1)

# ---------- 访问限制与模型过滤 ----------

MAX_RETRY_NUM = env_int("MAX_RETRY_NUM", 15, min_value=1)
MAX_REQUESTS_PER_MINUTE = env_int("MAX_REQUESTS_PER_MINUTE", 30, min_value=1)
MAX_REQUESTS_PER_DAY_PER_IP = env_int("MAX_REQUESTS_PER_DAY_PER_IP", 600, min_value=1)
API_KEY_DAILY_LIMIT = env_int("API_KEY_DAILY_LIMIT", 100, min_value=0)

BLOCKED_MODELS = env_csv_set("BLOCKED_MODELS")
WHITELIST_MODELS = env_csv_set("WHITELIST_MODELS")
WHITELIST_USER_AGENT = env_csv_set("WHITELIST_USER_AGENT", lower=True)

PUBLIC_MODE = env_bool("PUBLIC_MODE", False)
DASHBOARD_URL = env_str("DASHBOARD_URL", "")
GITHUB_TOKEN = env_str("GITHUB_TOKEN", "", strip_space=True) or env_str(
    "GITHUB_READ_TOKEN", "", strip_space=True
)

# ---------- 协议模型映射（Claude / Responses） ----------

CLAUDE_DEFAULT_MODEL = env_str("CLAUDE_DEFAULT_MODEL", "", strip_space=True)
CLAUDE_MODEL_ALIASES = env_json_dict("CLAUDE_MODEL_ALIASES")

RESPONSES_DEFAULT_MODEL = env_str("RESPONSES_DEFAULT_MODEL", "", strip_space=True)
RESPONSES_MODEL_ALIASES = env_json_dict("RESPONSES_MODEL_ALIASES")
RESPONSES_STATELESS_COMPAT = env_bool("RESPONSES_STATELESS_COMPAT", True)

# ---------- CORS ----------

ALLOWED_ORIGINS_STR = env_str("ALLOWED_ORIGINS", "")
ALLOWED_ORIGINS = [
    origin.strip() for origin in ALLOWED_ORIGINS_STR.split(",") if origin.strip()
]

# ---------- 运行时状态与流式保活 ----------

BASE_DIR = pathlib.Path(__file__).parent.parent
INVALID_API_KEYS = env_str("INVALID_API_KEYS", "")
DISABLED_API_KEYS = env_str("DISABLED_API_KEYS", "")

# API 调用统计占位对象（保留以兼容旧测试签名；实际统计见 app/utils/stats.py）
api_call_stats = {"calls": []}

FAKE_STREAMING_INTERVAL = env_float("FAKE_STREAMING_INTERVAL", 1.0, min_value=0.05)
NONSTREAM_KEEPALIVE_ENABLED = env_bool("NONSTREAM_KEEPALIVE_ENABLED", False)
NONSTREAM_KEEPALIVE_INTERVAL = env_float("NONSTREAM_KEEPALIVE_INTERVAL", 5.0, min_value=0.1)


def _configure_uvicorn_loggers() -> None:
    """默认静默高频 uvicorn.access，保留 WARNING+ 的 uvicorn.error 便于排障。"""
    if os.environ.get("DISABLE_UVICORN_LOG", "1").lower() != "false":
        logging.getLogger("uvicorn.access").disabled = True
        logging.getLogger("uvicorn.error").setLevel(logging.WARNING)


_configure_uvicorn_loggers()
