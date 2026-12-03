"""部署信息（GET /api/deploy-info）契约测试。

面板不再显示 version.txt 的语义版本号，改为显示"当前跑的是哪个分支、是不是
最新"。这里锁定：鉴权与管理密码同级、分支/提交来自构建期环境变量、上游比对
失败时降级为 unknown 而不是抛错。
"""
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]


def _run_isolated(code: str, tmp_path: Path):
    env_code = (
        f"import os\n"
        f"os.environ['ENABLE_STORAGE'] = 'false'\n"
        f"os.environ['STORAGE_DIR'] = {str(tmp_path)!r}\n"
    ) + code
    result = subprocess.run(
        [sys.executable, "-c", env_code],
        cwd=ROOT,
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert result.returncode == 0, f"STDOUT:\n{result.stdout}\nSTDERR:\n{result.stderr}"


def test_deploy_info_endpoint(tmp_path):
    code = r'''
from unittest.mock import patch
from fastapi.testclient import TestClient
from app.main import app
import app.config.settings as settings
import app.utils.deploy_info as deploy_info

# 注意：这里必须是 ASCII —— Bearer 头经 httpx 规范化，非 ASCII 会在客户端直接抛
# UnicodeEncodeError（与服务端无关）。
PASSWORD = "deploy-test-password-ascii"
settings.WEB_PASSWORD = PASSWORD
settings.PASSWORD = PASSWORD

# 模拟镜像构建期注入（镜像里没有 .git，只有这两个环境变量）
import os
os.environ["DEPLOY_BRANCH"] = "release/2.x"
os.environ["DEPLOY_COMMIT"] = "0123456789abcdef0123456789abcdef01234567"
os.environ["DEPLOY_REPO"] = "zhu748/lajdnsma"
deploy_info._local_cache = None
deploy_info._upstream_cache = None

with patch("app.main._startup"), patch("app.main._shutdown"):
    client = TestClient(app)

    # 鉴权与管理密码同级
    assert client.get("/api/deploy-info").status_code == 401
    assert client.get("/api/deploy-info", headers={"Authorization": "Bearer nope"}).status_code == 401

    local = deploy_info.local_build_info()
    assert local["branch"] == "release/2.x", local
    assert local["commit_short"] == "0123456", local
    assert local["repo"] == "zhu748/lajdnsma", local
    assert local["source"] == "build", local

    # 上游比对失败 → unknown + error，绝不 500
    async def fake_upstream(force=False):
        return {"status": "unknown", "up_to_date": None, "commit": "", "commit_short": "",
                "commit_time": "", "message": "", "ahead_by": 0, "behind_by": 0,
                "error": "无法读取 GitHub 上游分支，请检查网络或仓库地址", "checked_at": "2026-01-01T00:00:00+08:00"}

    with patch.object(deploy_info, "check_upstream", fake_upstream):
        response = client.get("/api/deploy-info", headers={"Authorization": f"Bearer {PASSWORD}"})
        assert response.status_code == 200, response.text
        data = response.json()
        assert data["branch"] == "release/2.x"
        assert data["commit_short"] == "0123456"
        assert data["upstream"]["status"] == "unknown"
        assert "上游" in data["upstream"]["error"]

    # 上游一致 → identical
    async def fake_identical(force=False):
        return {"status": "identical", "up_to_date": True, "commit": "0123456789abcdef0123456789abcdef01234567",
                "commit_short": "0123456", "commit_time": "2026-01-01T00:00:00Z", "message": "feat: x",
                "ahead_by": 0, "behind_by": 0, "error": "", "checked_at": "2026-01-01T00:00:00+08:00"}

    with patch.object(deploy_info, "check_upstream", fake_identical):
        response = client.get("/api/deploy-info?check=1", headers={"Authorization": f"Bearer {PASSWORD}"})
        assert response.status_code == 200, response.text
        assert response.json()["upstream"]["status"] == "identical"
'''
    _run_isolated(code, tmp_path)


def test_upstream_cache_ttl(tmp_path):
    """60 秒内重复调用只访问一次 GitHub；force 受 10 秒最小间隔约束。"""
    code = r'''
import asyncio
import app.utils.deploy_info as deploy_info

calls = {"n": 0}

async def fake_get(path):
    calls["n"] += 1
    if "/compare/" in path:
        return {"status": "diverged", "ahead_by": 1, "behind_by": 2}
    return {
        "sha": "a" * 40,
        "commit": {"message": "feat: upstream", "committer": {"date": "2026-01-01T00:00:00Z"}},
    }

deploy_info._github_get = fake_get
deploy_info._local_cache = {"repo": "o/r", "branch": "main", "commit": "b" * 40,
                            "commit_short": "b" * 7, "commit_time": "", "source": "build"}
deploy_info._upstream_cache = None
deploy_info._upstream_at = 0.0

first = asyncio.run(deploy_info.check_upstream())
assert first["status"] == "diverged", first
assert first["ahead_by"] == 1 and first["behind_by"] == 2, first
assert calls["n"] == 2, calls                 # commits + compare
asyncio.run(deploy_info.check_upstream())     # 缓存命中
assert calls["n"] == 2, calls
asyncio.run(deploy_info.check_upstream(force=True))  # 10 秒内强制也不打网络
assert calls["n"] == 2, calls
'''
    _run_isolated(code, tmp_path)
