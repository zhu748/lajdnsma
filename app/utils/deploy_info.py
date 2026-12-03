"""部署信息：当前运行的分支 / 提交，以及与 GitHub 上游的领先落后关系。

面板原先显示 version.txt 里的语义版本号，但自建部署更关心"这台上跑的是哪个
分支、是不是最新"。分支与提交的取值顺序：

1. 构建期注入的环境变量（Dockerfile 里 ARG → ENV，镜像内没有 .git）；
2. 源码目录里的 .git（直接 uvicorn 运行）；
3. 都没有时退回默认分支，并把 commit 标成未知。

上游比对走 GitHub REST API：未登录只有 60 次/小时，所以结果缓存 60 秒，
只有面板上显式「检查」才绕过缓存，并保留 10 秒最小间隔防连点。

匿名调用很容易被出口 IP 的限流打中（HTTP 403），因此面板「部署信息」卡片
可以直接填写 GitHub Token：

* 优先级：环境变量 GITHUB_TOKEN / GITHUB_READ_TOKEN > 面板本次运行填写的值
  > 面板保存到存储目录的文件；
* 开启 ENABLE_STORAGE 时写入 `<STORAGE_DIR>/github_token`（权限 0600），
  不写进 settings.json；关闭时只在本次运行内有效；
* 完整 token 永不回显，接口只返回 `ghp_…abcd` 形式的提示。
"""

from __future__ import annotations

import asyncio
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


def _find_repo_root() -> Path:
    here = Path(__file__).resolve()
    for parent in here.parents:
        if (parent / "pyproject.toml").exists() or (parent / ".git").exists():
            return parent
    return here.parents[2]


_REPO_ROOT = _find_repo_root()

_CACHE_TTL = 60.0  # 正常刷新的缓存寿命
_MIN_INTERVAL = 10.0  # 强制刷新也至少间隔这么久，避免连点打爆限流

_local_cache: dict | None = None
_upstream_cache: dict | None = None
_upstream_at = 0.0

# 面板本次运行内填写的 token（未开启持久化存储时唯一存放处）。
_runtime_token = ""

_TOKEN_FILE_NAME = "github_token"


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
    token = github_token()
    if token:
        headers["Authorization"] = f"Bearer {token}"
    return headers


# ---------------------------------------------------------------------------
# GitHub Token（面板可填写，环境变量优先）
# ---------------------------------------------------------------------------


def _token_file() -> Path | None:
    """面板填写的 token 的落盘位置；未开启 ENABLE_STORAGE 时返回 None。"""
    from app.config import settings as _settings

    if not getattr(_settings, "ENABLE_STORAGE", False):
        return None
    storage_dir = str(getattr(_settings, "STORAGE_DIR", "") or "").strip()
    if not storage_dir:
        return None
    return Path(storage_dir) / _TOKEN_FILE_NAME


def _read_token_file() -> str:
    path = _token_file()
    if path is None:
        return ""
    try:
        return path.read_text(encoding="utf-8").strip()
    except OSError:
        return ""


def env_token() -> str:
    """环境变量里的 token（GITHUB_TOKEN，兼容 GITHUB_READ_TOKEN）。"""
    from app.config import settings as _settings

    return (
        (getattr(_settings, "GITHUB_TOKEN", "") or "").strip()
        or os.environ.get("GITHUB_TOKEN", "").strip()
        or os.environ.get("GITHUB_READ_TOKEN", "").strip()
    )


def github_token() -> str:
    """当前生效的 token：环境变量 > 面板本次运行 > 面板保存的文件。"""
    return env_token() or _runtime_token or _read_token_file()


def github_token_source() -> str:
    """token 来源，供面板提示（env / runtime / file / none）。"""
    if env_token():
        return "env"
    if _runtime_token:
        return "runtime"
    if _read_token_file():
        return "file"
    return "none"


def mask_token(token: str) -> str:
    """只暴露首尾各 4 位，用于面板回显。"""
    token = (token or "").strip()
    if not token:
        return ""
    if len(token) <= 12:
        return "*" * len(token)
    return f"{token[:4]}…{token[-4:]}"


def invalidate_upstream_cache() -> None:
    """清掉比对缓存，让下一次检查立刻使用新的 token / 凭据。"""
    global _upstream_cache, _upstream_at, _last_error
    _upstream_cache = None
    _upstream_at = 0.0
    _last_error = ""


def save_github_token(token: str) -> str:
    """保存面板填写的 token，返回它当前实际生效的来源。

    空字符串表示清除。开启 ENABLE_STORAGE 时同时落盘（0600），否则只保留
    在本次运行内。
    """
    global _runtime_token
    token = (token or "").strip()
    _runtime_token = token
    invalidate_upstream_cache()

    path = _token_file()
    written = False
    if path is not None:
        try:
            path.parent.mkdir(parents=True, exist_ok=True)
            tmp = path.with_name(f"{path.name}.tmp")
            fd = os.open(str(tmp), os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
            with os.fdopen(fd, "w", encoding="utf-8") as handle:
                handle.write(f"{token}\n" if token else "")
                handle.flush()
                os.fsync(handle.fileno())
            os.chmod(tmp, 0o600)
            os.replace(tmp, path)
            written = True
        except OSError as exc:
            log("warning", f"部署信息: GitHub Token 写入文件失败: {exc}")

    if written:
        # 已经落盘：来源交给文件判断，面板才能提示「已保存到本机」，
        # 而不是永远显示「仅本次运行有效」。
        _runtime_token = ""

    return github_token_source()


async def _github_get_with_error(path: str) -> tuple[dict | None, str]:
    """GET a GitHub API path, returning (parsed_json, error_message) without shared mutable state."""
    try:
        from app.utils.http_client import get_async_client

        client = await get_async_client()
        response = await client.get(
            f"{_GITHUB_API_BASE}{path}",
            headers=_github_headers(),
            timeout=6.0,
        )
    except Exception as exc:
        log("warning", f"部署信息: 访问 GitHub API 失败（{path}）: {exc}")
        return None, f"无法访问 GitHub（{type(exc).__name__}），请检查网络或代理"
    if response.status_code == 200:
        try:
            return response.json(), ""
        except Exception:
            return None, "GitHub 返回的内容无法解析"
    if response.status_code == 404:
        log("warning", f"部署信息: GitHub API 404（{path}）——分支或仓库不存在")
        return None, "上游仓库或分支不存在（HTTP 404），请确认 DEPLOY_REPO / DEPLOY_BRANCH"
    log("warning", f"部署信息: GitHub API 返回 HTTP {response.status_code}（{path}）")
    if response.status_code in (403, 429):
        return (
            None,
            f"GitHub API 返回 HTTP {response.status_code}（匿名调用被限流），"
            "在「部署信息」卡片里填入 GitHub Token 即可恢复",
        )
    if response.status_code == 401:
        return None, "GitHub Token 无效或已过期（HTTP 401），请在「部署信息」卡片中重新设置"
    return None, f"GitHub API 返回 HTTP {response.status_code}"


async def _github_get(path: str) -> tuple[dict | None, str]:
    """GET a GitHub API path; returns (data, error)."""
    return await _github_get_with_error(path)


def _unpack_github_result(result) -> tuple[dict | None, str]:
    if isinstance(result, tuple) and len(result) == 2:
        return result[0], str(result[1] or "")
    return (result if isinstance(result, dict) else None), ""


def _now_iso() -> str:
    return datetime.now(timezone.utc).astimezone().isoformat(timespec="seconds")


async def check_upstream(force: bool = False) -> dict:
    """Compare the local commit with the GitHub branch head."""
    global _upstream_cache, _upstream_at

    now = time.monotonic()
    if _upstream_cache is not None:
        age = now - _upstream_at
        if age < (_MIN_INTERVAL if force else _CACHE_TTL):
            return _upstream_cache

    local = _local_cache if _local_cache is not None else await asyncio.to_thread(local_build_info)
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

    head, err = _unpack_github_result(await _github_get(f"/repos/{repo}/commits/{branch}"))
    if not head:
        payload["error"] = err or "无法读取 GitHub 上游分支，请检查网络或仓库地址"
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
        comparison, cmp_err = _unpack_github_result(
            await _github_get(f"/repos/{repo}/compare/{local_commit}...{branch}")
        )
        if comparison:
            status = comparison.get("status", "unknown")
            payload["status"] = status if status in {"ahead", "behind", "diverged"} else "unknown"
            payload["ahead_by"] = int(comparison.get("ahead_by") or 0)
            payload["behind_by"] = int(comparison.get("behind_by") or 0)
            payload["up_to_date"] = status == "identical"
        else:
            payload["status"] = "diverged"
            payload["up_to_date"] = False
            payload["error"] = cmp_err or "无法比对提交历史，仅能确认本地与上游提交不同"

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
    local = _local_cache if _local_cache is not None else await asyncio.to_thread(local_build_info)
    upstream = await check_upstream(force=force)
    token = github_token()
    return {
        **local,
        "github_token_set": bool(token),
        "github_token_hint": mask_token(token),
        "github_token_source": github_token_source(),
        "upstream": upstream,
    }
