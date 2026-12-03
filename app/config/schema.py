"""配置项声明式契约、安全环境变量解析与持久化白名单（纯标准库，零外部依赖）。"""
from __future__ import annotations

from dataclasses import dataclass
import json
import math
import os
from typing import Any


_TRUE_VALUES = frozenset({"true", "1", "yes"})


def env_bool(name: str, default: bool = False) -> bool:
    raw = os.environ.get(name)
    if raw is None:
        return default
    return raw.strip().lower() in _TRUE_VALUES


def env_str(name: str, default: str = "", *, strip_quotes: bool = False, strip_space: bool = False) -> str:
    raw = os.environ.get(name, default)
    if strip_space:
        raw = raw.strip()
    if strip_quotes:
        raw = raw.strip('"')
    return raw


def env_int(
    name: str,
    default: int,
    *,
    min_value: int | None = None,
    max_value: int | None = None,
) -> int:
    raw = os.environ.get(name)
    if raw is None or not raw.strip():
        return default
    try:
        value = int(raw.strip())
    except ValueError:
        return default
    if min_value is not None and value < min_value:
        value = min_value
    if max_value is not None and value > max_value:
        value = max_value
    return value


def env_float(
    name: str,
    default: float,
    *,
    min_value: float | None = None,
    max_value: float | None = None,
) -> float:
    raw = os.environ.get(name)
    if raw is None or not raw.strip():
        return default
    try:
        value = float(raw.strip())
    except ValueError:
        return default
    if not math.isfinite(value):
        return default
    if min_value is not None and value < min_value:
        value = min_value
    if max_value is not None and value > max_value:
        value = max_value
    return value


def env_csv_list(name: str, default: str = "") -> list[str]:
    return [item.strip() for item in os.environ.get(name, default).split(",") if item.strip()]


def env_csv_set(name: str, default: str = "", *, lower: bool = False) -> set[str]:
    items = env_csv_list(name, default)
    return {item.lower() if lower else item for item in items}


def env_json_dict(name: str, *, strip_keys: bool = False) -> dict[str, Any]:
    raw = os.environ.get(name, "{}") or "{}"
    try:
        parsed = json.loads(raw)
    except json.JSONDecodeError:
        return {}
    if not isinstance(parsed, dict):
        return {}
    if strip_keys:
        return {str(k).strip(): v for k, v in parsed.items() if str(k).strip()}
    return parsed


@dataclass(frozen=True, slots=True)
class SettingSpec:
    name: str
    kind: str  # "bool" | "int" | "float" | "str" | "list" | "dict" | "set" | "object"
    persist: bool = True
    min_value: int | float | None = None
    max_value: int | float | None = None

    def validate_loaded(self, value: Any) -> tuple[bool, Any]:
        """校验并规范化从 settings.json 读入的持久化值，防止坏数据污染运行态。"""
        if self.kind == "bool":
            return (True, value) if isinstance(value, bool) else (False, None)
        if self.kind == "int":
            if isinstance(value, bool) or not isinstance(value, int):
                return False, None
            if self.min_value is not None and value < self.min_value:
                return False, None
            if self.max_value is not None and value > self.max_value:
                return False, None
            return True, value
        if self.kind == "float":
            if isinstance(value, bool) or not isinstance(value, (int, float)):
                return False, None
            fval = float(value)
            if not math.isfinite(fval):
                return False, None
            if self.min_value is not None and fval < self.min_value:
                return False, None
            if self.max_value is not None and fval > self.max_value:
                return False, None
            return True, fval
        if self.kind == "str":
            return (True, value) if isinstance(value, str) else (False, None)
        if self.kind == "list":
            return (True, value) if isinstance(value, list) else (False, None)
        if self.kind == "dict":
            return (True, value) if isinstance(value, dict) else (False, None)
        return False, None


_SPECS: tuple[SettingSpec, ...] = (
    # ---- 敏感凭据与环境专属（永不持久化到 settings.json） ----
    SettingSpec("PASSWORD", "str", persist=False),
    SettingSpec("WEB_PASSWORD", "str", persist=False),
    SettingSpec("GEMINI_API_KEYS", "str", persist=False),
    SettingSpec("INVALID_API_KEYS", "str", persist=False),
    SettingSpec("GOOGLE_CREDENTIALS_JSON", "str", persist=False),
    SettingSpec("VERTEX_EXPRESS_API_KEY", "str", persist=False),
    SettingSpec("GITHUB_TOKEN", "str", persist=False),
    SettingSpec("STORAGE_DIR", "str", persist=False),
    SettingSpec("ENABLE_STORAGE", "bool", persist=False),
    SettingSpec("BASE_DIR", "object", persist=False),
    SettingSpec("CREDENTIALS_DIR", "str", persist=False),
    SettingSpec("WHITELIST_MODELS", "set", persist=False),
    SettingSpec("BLOCKED_MODELS", "set", persist=False),
    SettingSpec("WHITELIST_USER_AGENT", "set", persist=False),
    SettingSpec("PUBLIC_MODE", "bool", persist=False),
    SettingSpec("DASHBOARD_URL", "str", persist=False),
    SettingSpec("DEBUG_CAPTURE_DIR", "str", persist=False),
    SettingSpec("DASHBOARD_SESSION_TTL_DAYS", "int", persist=False),
    SettingSpec("ALLOWED_ORIGINS", "list", persist=False),
    SettingSpec("ALLOWED_ORIGINS_STR", "str", persist=False),
    SettingSpec("api_call_stats", "dict", persist=False),
    # ---- 可持久化运行配置（显式白名单） ----
    SettingSpec("KEY_ROTATION_STRATEGY", "str", persist=True),
    SettingSpec("FAKE_STREAMING", "bool", persist=True),
    SettingSpec("FAKE_STREAMING_INTERVAL", "float", persist=True, min_value=0.0001),
    SettingSpec("NONSTREAM_KEEPALIVE_ENABLED", "bool", persist=True),
    SettingSpec("NONSTREAM_KEEPALIVE_INTERVAL", "float", persist=True, min_value=0.0001),
    SettingSpec("CONCURRENT_REQUESTS", "int", persist=True, min_value=1),
    SettingSpec("INCREASE_CONCURRENT_ON_FAILURE", "int", persist=True, min_value=0),
    SettingSpec("MAX_CONCURRENT_REQUESTS", "int", persist=True, min_value=1),
    SettingSpec("CACHE_EXPIRY_TIME", "int", persist=True, min_value=0),
    SettingSpec("MAX_CACHE_ENTRIES", "int", persist=True, min_value=0),
    SettingSpec("CALCULATE_CACHE_ENTRIES", "int", persist=True, min_value=0),
    SettingSpec("PRECISE_CACHE", "bool", persist=True),
    SettingSpec("LOG_RETENTION_HOURS", "float", persist=True, min_value=0.0),
    SettingSpec("DEBUG_MODE", "bool", persist=True),
    SettingSpec("DEBUG_MAX_RECORDS", "int", persist=True, min_value=1, max_value=10000),
    SettingSpec("DEBUG_MAX_TOTAL_MB", "int", persist=True, min_value=10, max_value=10240),
    SettingSpec("ENABLE_VERTEX", "bool", persist=True),
    SettingSpec("ENABLE_VERTEX_EXPRESS", "bool", persist=True),
    SettingSpec("search", "dict", persist=True),
    SettingSpec("RANDOM_STRING", "bool", persist=True),
    SettingSpec("RANDOM_STRING_LENGTH", "int", persist=True, min_value=1),
    SettingSpec("PREFILL_FIX", "bool", persist=True),
    SettingSpec("PREFILL_FIX_PROMPT", "str", persist=True),
    SettingSpec("PREFILL_FIX_STRIP_ECHO", "bool", persist=True),
    SettingSpec("PREFILL_FIX_MODELS", "list", persist=True),
    SettingSpec("PREFILL_FIX_EXCLUDE_MODELS", "list", persist=True),
    SettingSpec("ENABLE_THINKING", "bool", persist=True),
    SettingSpec("MAX_THINKING", "bool", persist=True),
    SettingSpec("MAX_THINKING_MODEL_LEVELS", "dict", persist=True),
    SettingSpec("MAX_EMPTY_RESPONSES", "int", persist=True, min_value=0),
    SettingSpec("PVP_MODE", "bool", persist=True),
    SettingSpec("PVP_KEY", "str", persist=True),
    SettingSpec("PVP_MAX_RETRIES", "int", persist=True, min_value=1),
    SettingSpec("MAX_RETRY_NUM", "int", persist=True, min_value=1),
    SettingSpec("MAX_REQUESTS_PER_MINUTE", "int", persist=True, min_value=1),
    SettingSpec("MAX_REQUESTS_PER_DAY_PER_IP", "int", persist=True, min_value=1),
    SettingSpec("API_KEY_DAILY_LIMIT", "int", persist=True, min_value=0),
    SettingSpec("CLAUDE_DEFAULT_MODEL", "str", persist=True),
    SettingSpec("CLAUDE_MODEL_ALIASES", "dict", persist=True),
    SettingSpec("RESPONSES_DEFAULT_MODEL", "str", persist=True),
    SettingSpec("RESPONSES_MODEL_ALIASES", "dict", persist=True),
    SettingSpec("RESPONSES_STATELESS_COMPAT", "bool", persist=True),
    SettingSpec("DISABLED_API_KEYS", "str", persist=True),
)

SETTINGS_SPECS: dict[str, SettingSpec] = {spec.name: spec for spec in _SPECS}
PERSISTABLE_SETTINGS: frozenset[str] = frozenset(
    spec.name for spec in _SPECS if spec.persist
)
EXCLUDED_SETTINGS: list[str] = [spec.name for spec in _SPECS if not spec.persist]


def validate_persisted_value(name: str, value: Any) -> tuple[bool, Any]:
    spec = SETTINGS_SPECS.get(name)
    if spec is None:
        return True, value
    if not spec.persist:
        return False, None
    return spec.validate_loaded(value)
