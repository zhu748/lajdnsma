"""统一密钥脱敏与标识格式化（全仓唯一真相源，预编译正则）。"""
from __future__ import annotations

import re
from typing import Any
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

SENSITIVE_HEADERS = frozenset({
    "authorization",
    "proxy-authorization",
    "x-api-key",
    "x-goog-api-key",
    "cookie",
    "set-cookie",
})

SENSITIVE_QUERY_KEYS = frozenset({
    "key",
    "api_key",
    "apikey",
    "token",
    "access_token",
    "password",
})

_RE_AUTH_HEADER = re.compile(r"(?i)((?:Bearer|Basic)\s+)[^\s\"'<>]+")
_RE_SECRET_KEYS = re.compile(
    r"(?:AIza[A-Za-z0-9_-]{30,}|AQ\.[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,})"
)
_RE_QUERY_SECRET = re.compile(r"(?i)([?&](?:key|api_key|token|password)=)[^&\s]+")
_RE_PRIVATE_KEY = re.compile(
    r"-----BEGIN (?:RSA )?PRIVATE KEY-----.*?(?:-----END (?:RSA )?PRIVATE KEY-----|$)",
    flags=re.DOTALL,
)
_RE_GOOGLE_API_KEY = re.compile(
    r"(AIza[A-Za-z0-9\-_]{35})|(AQ\.[A-Za-z0-9_-]{20,})"
)


def format_key_id(api_key: str | None) -> str:
    """面板统计与结构化日志使用的密钥标识（十进制 24-bit 哈希，保持面板契约兼容）。"""
    if not api_key:
        return ""
    return "key#" + str(hash(api_key) & 0xFFFFFF)


def format_key_hex_id(api_key: str | None) -> str:
    """运维文本日志使用的密钥标识（6 位十六进制 24-bit 哈希）。"""
    if not api_key:
        return "key#unknown"
    return f"key#{hash(api_key) & 0xFFFFFF:06x}"


def redact_log_text(value: Any) -> str:
    """对日志文本中的 Bearer/Basic、Google/GitHub 密钥、敏感查询参数与私钥统一脱敏。"""
    text = str(value)
    text = _RE_AUTH_HEADER.sub(r"\1[已隐藏]", text)
    text = _RE_SECRET_KEYS.sub("[密钥已隐藏]", text)
    text = _RE_QUERY_SECRET.sub(r"\1[已隐藏]", text)
    text = _RE_PRIVATE_KEY.sub("[私钥已隐藏]", text)
    return text


def sanitize_key_string(text: str) -> str:
    """将上游错误字符串中的 Google API Key 替换为不可逆哈希标识，不泄露前缀。"""
    def _replace(match: re.Match[str]) -> str:
        key = match.group(1) or match.group(2)
        return format_key_hex_id(key)

    return _RE_GOOGLE_API_KEY.sub(_replace, text)


def sanitize_headers(headers: Any) -> dict[str, str]:
    """保留非敏感请求/响应头，敏感凭据头统一脱敏为 [REDACTED]。"""
    if not headers:
        return {}
    items = headers.items() if isinstance(headers, dict) else headers
    result: dict[str, str] = {}
    for raw_k, raw_v in items:
        key = raw_k.decode("latin-1") if isinstance(raw_k, (bytes, bytearray)) else str(raw_k)
        val = raw_v.decode("latin-1") if isinstance(raw_v, (bytes, bytearray)) else str(raw_v)
        result[key] = "[REDACTED]" if key.lower() in SENSITIVE_HEADERS else val
    return result


def sanitize_url(url: str) -> str:
    """仅对 URL 查询串中的敏感参数脱敏，不截断路径或其它参数。"""
    if not isinstance(url, str) or not url:
        return ""
    try:
        parts = urlsplit(url)
        if not parts.query:
            return url
        pairs = parse_qsl(parts.query, keep_blank_values=True)
        redacted = [
            (k, "[REDACTED]" if k.lower() in SENSITIVE_QUERY_KEYS else v)
            for k, v in pairs
        ]
        return urlunsplit((parts.scheme, parts.netloc, parts.path, urlencode(redacted), parts.fragment))
    except Exception:
        return url
