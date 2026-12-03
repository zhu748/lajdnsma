"""部署信息：当前运行的分支 / 提交，以及与 GitHub 上游的领先落后关系。

面板原先显示 version.txt 里的语义版本号，但自建部署更关心"这台上跑的是哪个
分支、是不是最新"。分支与提交的取值顺序：

1. 构建期注入的环境变量（Dockerfile 里 ARG → ENV，镜像内没有 .git）；
2. 源码目录里的 .git（直接 uvicorn 运行）；
3. 都没有时退回默认分支，并把 commit 标成未知。

上游比对走 GitHub REST API：未登录只有 60 次/小时，所以结果缓存 60 秒，
只有面板上显式「检查」才绕过缓存，并保留 10 秒最小间隔防连点。
"""

from __future__ import annotations

import os
import re
import subprocess
import time
from datetime import datetime, timezone
from pathlib import Path

from app.utils.logging import log

# 默认上游仓库：镜像里没有 .git 时，面板仍需要知道去哪儿比对。
DEFAULT_REPO = "zhu748/lajdnsma"
DEFAULT_BRANCH = "main"

_GITHUB_API_BASE = os.environ.get("GITHUB_API_BASE", "https://api.github.com").rstrip("/")

# 仓库根目录：app/utils/deploy_info.py → parents[2]
_REPO_ROOT = Path(__file__).resolve().parents[2]

_CACHE_TTL = 60.0  # 正常刷新的缓存寿命
_MIN_INTERVAL = 10.0  # 强制刷新也至少间隔这么久，避免连点打爆限流

_local_cache: dict | None = None
_upstream_cache: dict | None = None
_upstream_at = 0.0
_last_error = ""


def _git(*args: str) -> str:
    """Run a git command in the repo root; empty string on any failure."""
    try:
        result = subprocess.run(
            ["git", "-C", str(_REPO_ROOT), *args],
            capture_output=True,
            text=True,
            timeout=3,
        )
        return result.stdout.strip() if result.returncode == 0 else ""
    except Exception:
        return ""


def _slug_from_remote(url: str) -> str:
    """Extract owner/repo from an https or ssh GitHub remote URL."""
    if not url:
        return ""
    match = re.search(r"github\.com[:/]+([^/\s]+)/([^/\s]+?)(?:\.git)?$", url.strip())
    if not match:
        return ""
    return f"{match.group(1)}/{match.group(2)}"


def local_build_info() -> dict:
    """Which branch / commit is this process running.

    Cached after the first call: the values cannot change without a restart.
    """
    global _local_cache
    if _local_cache is not None:
        return _local_cache

    env_branch = os.environ.get("DEPLOY_BRANCH", "").strip()
    env_commit = os.environ.get("DEPLOY_COMMIT", "").strip()
    git_branch = _git("rev-parse", "--abbrev-ref", "HEAD")
    git_commit = _git("rev-parse", "HEAD")

    # 来源按"谁提供了值"判定：构建期注入优先于 .git，方便在容器里核对镜像
    # 是否真的带了 BUILD_COMMIT，而不是误报成本地仓库的分支。
    if env_branch or env_commit:
        source = "build"
    elif git_branch and git_branch != "HEAD":
        source = "git"
    else:
        source = "default"

    branch = env_branch or (git_branch if git_branch != "HEAD" else "") or DEFAULT_BRANCH
    commit = env_commit or git_commit
    commit_time = _git("log", "-1", "--format=%cI") if commit and not env_commit else ""

    repo = os.environ.get("DEPLOY_REPO", "").strip()
    if not repo:
        repo = _slug_from_remote(_git("remote", "get-url", "origin")) or DEFAULT_REPO

    _local_cache = {
        "repo": repo,
        "branch": branch,
        "commit": commit,
        "commit_short": commit[:7] if commit else "",
        "commit_time": commit_time,
        "source": source,
    }
    log(
        "info",
        f"部署信息: 分支 {branch}, 提交 {commit[:7] or '未知'}（来源 {source}）, 上游仓库 {repo}",
    )
    return _local_cache


def _github_headers() -> dict:
    headers = {
        "Accept": "application/vnd.github+json",
        "X-GitHub-Api-Version": "2022-11-28",
        "User-Agent": "hajimi-gateway",
    }
    token = os.environ.get("GITHUB_TOKEN", "").strip() or os.environ.get(
        "GITHUB_READ_TOKEN", ""
    ).strip()
    if token:
        headers["Authorization"] = f"Bearer {token}"
    return headers


async def _github_get(path: str) -> dict | None:
    """GET a GitHub API path, returning parsed JSON or None on failure."""
    global _last_error
    try:
        # 客户端是懒加载的共享连接池：代理配置异常时构造阶段就会抛，
        # 因此连客户端获取一起放进 try，让面板降级而不是 500。
        from app.utils.http_client import get_async_client

        client = await get_async_client()
        response = await client.get(
            f"{_GITHUB_API_BASE}{path}",
            headers=_github_headers(),
            timeout=6.0,
        )
    except Exception as exc:  # 网络不可达 / DNS / 超时 / 代理配置异常
        log("warning", f"部署信息: 访问 GitHub API 失败（{path}）: {exc}")
        _last_error = f"无法访问 GitHub（{type(exc).__name__}），请检查网络或代理"
        return None
    if response.status_code == 200:
        try:
            return response.json()
        except Exception:
            _last_error = "GitHub 返回的内容无法解析"
            return None
    if response.status_code == 404:
        log("warning", f"部署信息: GitHub API 404（{path}）——分支或仓库不存在")
        _last_error = "上游仓库或分支不存在（HTTP 404），请确认 DEPLOY_REPO / DEPLOY_BRANCH"
        return None
    log(
        "warning",
        f"部署信息: GitHub API 返回 HTTP {response.status_code}（{path}）",
    )
    if response.status_code in (403, 429):
        # 匿名调用按出口 IP 限流，共享 IP 很容易被拒；配 token 即可恢复。
        _last_error = (
            f"GitHub API 返回 HTTP {response.status_code}（匿名调用被限流），"
            "配置 GITHUB_TOKEN 可提高额度"
        )
    else:
        _last_error = f"GitHub API 返回 HTTP {response.status_code}"
    return None


def _now_iso() -> str:
    return datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds")


async def check_upstream(force: bool = False) -> dict:
    """Compare the local commit with the GitHub branch head.

    Returns a dict with the upstream commit and the ahead/behind relationship.
    Network failures degrade to ``status: "unknown"`` plus an ``error`` string
    instead of raising — the panel should still show the local branch.
    """
    global _upstream_cache, _upstream_at, _last_error

    now = time.monotonic()
    if _upstream_cache is not None:
        # 普通轮询吃 60 秒缓存；显式「检查」只受 10 秒最小间隔约束。
        age = now - _upstream_at
        if age < (_MIN_INTERVAL if force else _CACHE_TTL):
            return _upstream_cache

    local = local_build_info()
    repo, branch = local["repo"], local["branch"]

    payload: dict = {
        "status": "unknown",
        "up_to_date": None,
        "commit": "",
        "commit_short": "",
        "commit_time": "",
        "message": "",
        "ahead_by": 0,
        "behind_by": 0,
        "error": "",
        "checked_at": _now_iso(),
    }

    _last_error = ""
    head = await _github_get(f"/repos/{repo}/commits/{branch}")
    if not head:
        payload["error"] = _last_error or "无法读取 GitHub 上游分支，请检查网络或仓库地址"
        _upstream_cache, _upstream_at = payload, now
        return payload

    payload["commit"] = head.get("sha", "")
    payload["commit_short"] = payload["commit"][:7]
    commit_info = head.get("commit") or {}
    payload["commit_time"] = (
        (commit_info.get("committer") or {}).get("date", "")
        or (commit_info.get("author") or {}).get("date", "")
    )
    payload["message"] = (commit_info.get("message") or "").splitlines()[0][:120]

    local_commit = local["commit"]
    if not local_commit:
        payload["error"] = "本地提交未知（镜像未注入 DEPLOY_COMMIT），仅能显示上游最新提交"
        _upstream_cache, _upstream_at = payload, now
        return payload

    if local_commit == payload["commit"]:
        payload["status"] = "identical"
        payload["up_to_date"] = True
    else:
        comparison = await _github_get(
            f"/repos/{repo}/compare/{local_commit}...{branch}"
        )
        if comparison:
            status = comparison.get("status", "unknown")
            payload["status"] = status if status in {"ahead", "behind", "diverged"} else "unknown"
            payload["ahead_by"] = int(comparison.get("ahead_by") or 0)
            payload["behind_by"] = int(comparison.get("behind_by") or 0)
            payload["up_to_date"] = status == "identical"
        else:
            # 比对接口失败（例如本地提交不在上游）：退化成"提交不同"。
            payload["status"] = "diverged"
            payload["up_to_date"] = False
            payload["error"] = _last_error or "无法比对提交历史，仅能确认本地与上游提交不同"

    if payload["status"] == "identical":
        payload["up_to_date"] = True
    log(
        "info",
        f"部署信息: 分支 {branch} 本地 {local['commit_short'] or '未知'} / 上游 "
        f"{payload['commit_short']} → {payload['status']}",
    )
    _upstream_cache, _upstream_at = payload, now
    return payload


async def deploy_payload(force: bool = False) -> dict:
    """Local build info merged with (cached) upstream comparison."""
    local = local_build_info()
    upstream = await check_upstream(force=force)
    return {**local, "upstream": upstream}
