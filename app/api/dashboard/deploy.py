"""部署信息端点：GET /deploy-info（当前分支 / 提交 + 与 GitHub 上游的比对）。

替代了原先面板上的语义版本号显示——自建部署关心的是"跑的是哪个分支、
是不是最新"，而不是 version.txt 里的数字。
"""

from fastapi import Depends, Query

from app.api.dashboard import runtime
from app.api.dashboard.auth import require_dashboard_token
from app.utils.deploy_info import deploy_payload


@runtime.dashboard_router.get("/deploy-info")
async def get_deploy_info(
    check: bool = Query(False, description="true 时绕过 60 秒缓存，强制比对上游"),
    _: None = Depends(require_dashboard_token),
):
    """返回本机部署分支 / 提交，以及 GitHub 上游分支的最新提交与领先落后关系。"""
    return await deploy_payload(force=check)
