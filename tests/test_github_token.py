"""面板「部署信息」里的 GitHub Token（POST /update-config，key=github_token）。

匿名调用 GitHub API 只有 60 次/小时，出口 IP 被限流时面板会显示 403。这里锁定：
- 只有管理密码能改，格式非法直接 422；
- 完整 token 不回显（接口只给 `ghp_…abcd`），也不写进 settings.json；
- 开启 ENABLE_STORAGE 时落盘 0600，并能在重启后继续生效；
- 环境变量优先于面板保存的值。
"""
from pathlib import Path
import os
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]

VALID_TOKEN = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"


def _run_isolated(code: str, tmp_path: Path, *, storage: bool = False):
    env_code = (
        f"import os\n"
        f"os.environ['ENABLE_STORAGE'] = {'true' if storage else 'false'!r}\n"
        f"os.environ['STORAGE_DIR'] = {str(tmp_path)!r}\n"
        f"os.environ.pop('GITHUB_TOKEN', None)\n"
        f"os.environ.pop('GITHUB_READ_TOKEN', None)\n"
    ) + code
    result = subprocess.run(
        [sys.executable, "-c", env_code],
        cwd=ROOT,
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert result.returncode == 0, f"STDOUT:\n{result.stdout}\nSTDERR:\n{result.stderr}"
    return result


def test_update_github_token_endpoint(tmp_path):
    code = r'''
from unittest.mock import patch
from fastapi.testclient import TestClient
from app.main import app
import app.config.settings as settings
import app.utils.deploy_info as deploy_info

PASSWORD = "github-token-test-password-ascii"
settings.WEB_PASSWORD = PASSWORD
settings.PASSWORD = PASSWORD
deploy_info._local_cache = None
deploy_info._upstream_cache = None

VALID = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"

with patch("app.main._startup"), patch("app.main._shutdown"):
    client = TestClient(app)

    # 未带管理密码 → 400（与管理密码同级，不是公开接口）
    assert client.post("/api/update-config", json={"key": "github_token", "value": VALID}).status_code == 400
    # 错误密码 → 401
    bad = client.post("/api/update-config", json={"password": "nope", "key": "github_token", "value": VALID})
    assert bad.status_code == 401, bad.text

    # 格式校验：空格 / 非法字符 / 太短
    for invalid in ("ghp_abc def", "ghp_abc$def", "short", "  "):
        resp = client.post("/api/update-config", json={"password": PASSWORD, "key": "github_token", "value": invalid})
        if invalid.strip() == "":
            assert resp.status_code == 200, resp.text  # 空值 = 清除
        else:
            assert resp.status_code == 422, (invalid, resp.text)

    # 正常保存：只回显首尾，完整 token 不出现在响应里
    saved = client.post("/api/update-config", json={"password": PASSWORD, "key": "github_token", "value": VALID})
    assert saved.status_code == 200, saved.text
    payload = saved.json()
    assert payload["github_token_set"] is True, payload
    assert payload["github_token_hint"] == "ghp_…6789", payload
    assert VALID not in saved.text

    # 生效链路：deploy_info 读得到，Authorization 头带上 Bearer
    assert deploy_info.github_token() == VALID
    assert deploy_info.github_token_source() == "runtime"
    assert deploy_info._github_headers()["Authorization"] == f"Bearer {VALID}"

    # /api/deploy-info 只返回提示，不返回明文
    async def fake_upstream(force=False):
        return {"status": "identical", "up_to_date": True, "commit": "a" * 40, "commit_short": "aaaaaaa",
                "commit_time": "", "message": "", "ahead_by": 0, "behind_by": 0, "error": "",
                "checked_at": "2026-01-01T00:00:00+08:00"}

    with patch.object(deploy_info, "check_upstream", fake_upstream):
        info = client.get("/api/deploy-info", headers={"Authorization": f"Bearer {PASSWORD}"})
    assert info.status_code == 200, info.text
    body = info.json()
    assert body["github_token_set"] is True and body["github_token_hint"] == "ghp_…6789", body
    assert VALID not in info.text

    # 清除：回退到未配置，缓存失效（下次检查会重新走匿名调用）
    cleared = client.post("/api/update-config", json={"password": PASSWORD, "key": "github_token", "value": ""})
    assert cleared.status_code == 200, cleared.text
    assert cleared.json()["github_token_set"] is False, cleared.text
    assert deploy_info.github_token() == ""
    assert deploy_info.github_token_source() == "none"

print("OK")
'''
    _run_isolated(code, tmp_path)


def test_token_persisted_with_0600_and_survives_restart(tmp_path):
    code = r'''
from pathlib import Path
import os
import app.config.settings as settings
import app.utils.deploy_info as deploy_info

VALID = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
settings.ENABLE_STORAGE = True
settings.STORAGE_DIR = os.environ["STORAGE_DIR"]

deploy_info.save_github_token(VALID)

path = Path(settings.STORAGE_DIR) / "github_token"
assert path.exists(), "token 未落盘"
assert path.read_text(encoding="utf-8").strip() == VALID
mode = os.stat(path).st_mode & 0o777
assert mode == 0o600, oct(mode)
assert deploy_info.github_token_source() == "file"  # 已落盘，来源直接报「文件」

# 模拟重启：内存值清空后应回落到文件
deploy_info._runtime_token = ""
assert deploy_info.github_token() == VALID
assert deploy_info.github_token_source() == "file"

# 清除会同时删掉文件内容
deploy_info.save_github_token("")
deploy_info._runtime_token = ""
assert deploy_info.github_token() == ""
assert path.read_text(encoding="utf-8").strip() == ""

print("OK")
'''
    _run_isolated(code, tmp_path, storage=True)


def test_env_token_wins_over_saved_value(tmp_path):
    code = r'''
import app.config.settings as settings
import app.utils.deploy_info as deploy_info

ENV_TOKEN = "ghp_environmenttoken0123456789abcdefghij"
SAVED = "ghp_savedintodashboard0123456789abcdefgh"

settings.GITHUB_TOKEN = ENV_TOKEN
deploy_info.save_github_token(SAVED)

assert deploy_info.github_token() == ENV_TOKEN
assert deploy_info.github_token_source() == "env"
assert deploy_info._github_headers()["Authorization"] == f"Bearer {ENV_TOKEN}"

# 面板提示用环境变量的值，不能把内存里的另一个 token 泄露出去
assert deploy_info.mask_token(ENV_TOKEN).startswith("ghp_")
assert deploy_info.mask_token(ENV_TOKEN).endswith("ghij")

print("OK")
'''
    _run_isolated(code, tmp_path)
