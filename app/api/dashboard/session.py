"""面板持久登录会话端点：登录签发 HttpOnly Cookie / 退出清理 / 会话状态探测。"""
from typing import Optional

from fastapi import Header, HTTPException, Request, Response

from app.api.dashboard import runtime
from app.api.dashboard.auth import (
    DASHBOARD_SESSION_COOKIE,
    has_valid_dashboard_session,
    is_secure_request,
    issue_session_token,
)
from app.utils.auth import verify_web_password


@runtime.dashboard_router.post("/auth/login")
async def login_dashboard(body: dict, request: Request, response: Response):
    """校验管理密码并签发 HttpOnly 持久会话 Cookie（同浏览器关闭重开免重输）。"""
    if not isinstance(body, dict):
        raise HTTPException(status_code=422, detail="请求体格式错误：应为JSON对象")
    password = body.get("password")
    if not password:
        raise HTTPException(status_code=400, detail="请输入密码")
    if not isinstance(password, str):
        raise HTTPException(status_code=422, detail="密码参数类型错误：应为字符串")
    remember = body.get("remember", True)
    if not isinstance(remember, bool):
        raise HTTPException(status_code=422, detail="参数类型错误：remember 应为布尔值")
    if not verify_web_password(password):
        raise HTTPException(status_code=401, detail="密码验证失败")

    token, ttl = issue_session_token(remember=remember)
    response.headers["Cache-Control"] = "no-store"
    cookie_kwargs = {
        "key": DASHBOARD_SESSION_COOKIE,
        "value": token,
        "httponly": True,
        "samesite": "lax",
        "path": "/",
        "secure": is_secure_request(request),
    }
    if remember:
        cookie_kwargs["max_age"] = ttl
    response.set_cookie(**cookie_kwargs)
    return {
        "status": "success",
        "remember": remember,
        "expires_in": ttl,
        # 仅作 Cookie 被第三方 iframe 拦截时的客户端回退凭据（限时签名令牌，非明文密码）。
        "session_token": token,
    }


@runtime.dashboard_router.post("/auth/logout")
async def logout_dashboard(request: Request, response: Response):
    """注销面板持久会话，立即清除浏览器端 HttpOnly Cookie。"""
    response.headers["Cache-Control"] = "no-store"
    response.delete_cookie(
        key=DASHBOARD_SESSION_COOKIE,
        path="/",
        httponly=True,
        samesite="lax",
        secure=is_secure_request(request),
    )
    return {"status": "success"}


@runtime.dashboard_router.get("/auth/session")
async def check_dashboard_session(
    request: Request,
    response: Response,
    authorization: Optional[str] = Header(None, alias="Authorization"),
):
    """探测当前请求是否持有有效面板会话（无副作用、不泄露内部配置）。"""
    response.headers["Cache-Control"] = "no-store"
    return {
        "authenticated": has_valid_dashboard_session(
            request, authorization=authorization
        )
    }
