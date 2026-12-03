"""管理面板 API 的运行时装配层。

`dashboard_router` 与四个运行时全局引用（key_manager / 缓存 / 活跃请求 /
凭证管理器）集中在此。端点模块必须通过 `runtime.<attr>` 属性访问，
避免在 `init_dashboard_router` 注入前被 import 期冻结为 None。
"""
from fastapi import APIRouter

dashboard_router = APIRouter(prefix="/api", tags=["dashboard"])

key_manager = None
response_cache_manager = None
active_requests_manager = None
credential_manager = None


def init_dashboard_router(key_mgr, cache_mgr, active_req_mgr, cred_mgr=None):
    """注入运行时全局引用并返回面板路由器。"""
    global key_manager, response_cache_manager, active_requests_manager, credential_manager
    key_manager = key_mgr
    response_cache_manager = cache_mgr
    active_requests_manager = active_req_mgr
    credential_manager = cred_mgr
    return dashboard_router


__all__ = [
    "dashboard_router",
    "init_dashboard_router",
    "key_manager",
    "response_cache_manager",
    "active_requests_manager",
    "credential_manager",
]
