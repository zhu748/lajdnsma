"""管理面板端点的统一鉴权依赖。

历史版本中 8 个端点各自手写密码校验样板（Header/Query 两处逐字重复、
body 三段校验六处重复，且中英文错误消息混用），现统一为两个可复用的
FastAPI 依赖：

- require_dashboard_token: 适用于 GET 端点，从 Authorization: Bearer
  头、?password= 查询参数或 HttpOnly 签名会话 Cookie 取凭证；
- require_body_password:   适用于 POST 端点，优先校验 JSON body 的
  password 字段，省略时回退校验 Authorization 头或同源 HttpOnly
  签名会话 Cookie，通过后原样返回 body 供端点继续取用。

持久会话采用无状态 HMAC-SHA256 签名令牌（绑定 WEB_PASSWORD + 过期时间），
无需服务端存储，服务重启仍保持有效，修改 WEB_PASSWORD 时自动失效。
"""
import hashlib
import hmac
import secrets
import time
from typing import Optional
from urllib.parse import urlparse

from fastapi import Header, HTTPException, Query, Request

import app.config.settings as settings
from app.utils.auth import extract_bearer_token, verify_web_password

DASHBOARD_SESSION_COOKIE = "hajimi_session"
_SESSION_TOKEN_PREFIX = "hjs1"
_EPHEMERAL_SESSION_TTL_SECONDS = 12 * 3600


def _session_signing_key() -> Optional[bytes]:
    """从当前 WEB_PASSWORD 派生会话签名密钥（未配置密码时 fail-closed）。"""
    secret = getattr(settings, "WEB_PASSWORD", "")
    if not isinstance(secret, str) or not secret:
        return None
    try:
        return hashlib.sha256(
            f"hajimi-dashboard-session-v1:{secret}".encode("utf-8")
        ).digest()
    except UnicodeError:
        return None


def session_ttl_seconds(remember: bool = True) -> int:
    if not remember:
        return _EPHEMERAL_SESSION_TTL_SECONDS
    try:
        days = max(1, int(getattr(settings, "DASHBOARD_SESSION_TTL_DAYS", 30)))
    except (TypeError, ValueError):
        days = 30
    return days * 86400


def issue_session_token(*, remember: bool = True) -> tuple[str, int]:
    """签发无状态面板会话令牌，返回 (token, ttl_seconds)。"""
    key = _session_signing_key()
    if key is None:
        raise HTTPException(status_code=503, detail="管理密码未配置")
    ttl = session_ttl_seconds(remember)
    expires_at = int(time.time()) + ttl
    nonce = secrets.token_hex(16)
    payload = f"{_SESSION_TOKEN_PREFIX}.{expires_at}.{nonce}"
    signature = hmac.new(key, payload.encode("ascii"), hashlib.sha256).hexdigest()
    return f"{payload}.{signature}", ttl


def verify_session_token(token: Optional[str]) -> bool:
    """校验无状态面板会话令牌（签名 + 过期时间，常量时间比对）。"""
    if not isinstance(token, str) or not token:
        return False
    key = _session_signing_key()
    if key is None:
        return False
    parts = token.split(".")
    if len(parts) != 4:
        return False
    prefix, expires_raw, nonce, signature = parts
    if prefix != _SESSION_TOKEN_PREFIX or len(nonce) < 16 or len(signature) != 64:
        return False
    try:
        expires_at = int(expires_raw)
    except ValueError:
        return False
    if expires_at <= int(time.time()):
        return False
    payload = f"{prefix}.{expires_raw}.{nonce}"
    expected = hmac.new(key, payload.encode("ascii"), hashlib.sha256).hexdigest()
    return hmac.compare_digest(signature, expected)


def verify_dashboard_credential(candidate: Optional[str]) -> bool:
    """接受管理密码或服务端签发的有效面板会话令牌。"""
    return bool(verify_web_password(candidate) or verify_session_token(candidate))


def is_secure_request(request: Request) -> bool:
    """判断当前请求是否经由 HTTPS（含常见反向代理头）。"""
    if not isinstance(request, Request):
        return False
    forwarded = request.headers.get("x-forwarded-proto", "")
    if forwarded:
        first = forwarded.split(",", 1)[0].strip().lower()
        if first == "https":
            return True
    return request.url.scheme == "https"


def _verify_same_origin_for_cookie_post(request: Request) -> bool:
    """Cookie 鉴权的写操作做基础同源校验，防御跨站请求伪造。"""
    sec_fetch_site = request.headers.get("sec-fetch-site", "").strip().lower()
    if sec_fetch_site == "cross-site":
        return False
    origin = request.headers.get("origin", "").strip()
    if origin:
        if origin.lower() == "null":
            return False
        origin_host = urlparse(origin).netloc.lower()
        forwarded_host = request.headers.get("x-forwarded-host", "").split(",", 1)[0].strip().lower()
        expected_host = forwarded_host or request.headers.get("host", "").strip().lower() or request.url.netloc.lower()
        if expected_host and origin_host != expected_host:
            return False
    return True


def _extract_token(authorization: Optional[str], password: Optional[str]) -> Optional[str]:
    """从 Bearer 头或查询参数中提取面板口令。"""
    token = None
    if isinstance(authorization, str) and authorization:
        token = extract_bearer_token(authorization) or authorization
    if not token and isinstance(password, str) and password:
        token = password
    return token


def _extract_request_credential(
    request: Optional[Request],
    authorization: Optional[str],
    password: Optional[str],
) -> Optional[str]:
    token = _extract_token(authorization, password)
    if not token and isinstance(request, Request):
        token = request.cookies.get(DASHBOARD_SESSION_COOKIE)
    return token


def has_valid_dashboard_session(
    request: Optional[Request],
    authorization: Optional[str] = None,
    password: Optional[str] = None,
) -> bool:
    token = _extract_request_credential(request, authorization, password)
    return verify_dashboard_credential(token)


async def require_dashboard_token(
    request: Request = None,
    authorization: Optional[str] = Header(None, alias="Authorization"),
    password: Optional[str] = Query(None),
) -> None:
    """GET 端点鉴权：Bearer 头、?password= 或 HttpOnly 会话 Cookie。

    Hardening（沿用原注释）：此前面板数据/进度端点无鉴权，任何人都能
    拉取统计、日志、密钥池规模——这些信息组合起来可唯一指纹识别本代理。
    """
    token = _extract_request_credential(request, authorization, password)
    if not token:
        raise HTTPException(status_code=401, detail="Authentication required")
    if not verify_dashboard_credential(token):
        raise HTTPException(status_code=401, detail="Authentication failed")


async def require_body_password(
    body: dict,
    request: Request = None,
    authorization: Optional[str] = Header(None, alias="Authorization"),
) -> dict:
    """POST 端点鉴权：校验 body.password，未传时回退至会话头或同源 Cookie。"""
    if not isinstance(body, dict):
        raise HTTPException(status_code=422, detail="请求体格式错误：应为JSON对象")
    password = body.get("password")
    if password is not None and password != "":
        if not isinstance(password, str):
            raise HTTPException(status_code=422, detail="密码参数类型错误：应为字符串")
        if not verify_dashboard_credential(password):
            raise HTTPException(status_code=401, detail="密码错误")
        return body

    if isinstance(authorization, str) and authorization:
        token = _extract_token(authorization, None)
        if not verify_dashboard_credential(token):
            raise HTTPException(status_code=401, detail="密码错误")
        return body

    if isinstance(request, Request):
        cookie_token = request.cookies.get(DASHBOARD_SESSION_COOKIE)
        if cookie_token:
            if not verify_session_token(cookie_token):
                raise HTTPException(status_code=401, detail="会话已过期，请重新登录")
            if not _verify_same_origin_for_cookie_post(request):
                raise HTTPException(status_code=403, detail="跨站请求已被拒绝")
            return body

    raise HTTPException(status_code=400, detail="缺少密码参数")
