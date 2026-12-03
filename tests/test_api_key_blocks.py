"""401/403 自动禁用登记（DISABLED_API_KEYS）契约测试。

真实场景：某枚 key 在上游返回 403（密钥无效 / 权限不足）后，网关虽然把它
拉进内存冷却表，但进程一重启就全忘了，同一枚死 key 会被重新选中、再撞一轮
403；面板上也看不出是哪几枚 key 出了问题。这里锁定：

* 401/403 会写入持久化登记（settings.DISABLED_API_KEYS，JSON 落盘）；
* 登记优先于冷却表 —— 冷却表被清空 / 进程重启后该 key 依旧不可用；
* 单键「启用」端点可以解除登记（鉴权与管理密码同级，响应不含明文）；
* dashboard-data 会把登记合并进密钥统计，供面板标注。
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
        timeout=90,
    )
    assert result.returncode == 0, f"STDOUT:\n{result.stdout}\nSTDERR:\n{result.stderr}"


def test_key_block_registry_persists_and_survives_restart(tmp_path):
    code = r'''
import asyncio
import json

import app.config.settings as settings
import app.utils.api_key as ak
from app.utils.api_key import (
    clear_all_key_blocks,
    clear_key_block,
    get_key_block,
    is_key_blocked,
    is_key_cooled_down,
    mark_key_failure,
    record_key_block,
)

KEY_403 = "AIzaSy" + "c" * 33
KEY_429 = "AQ." + "d" * 40

async def main():
    assert is_key_blocked(KEY_403) is False
    assert get_key_block(KEY_403) is None

    entry = record_key_block(KEY_403, 403, reason="PERMISSION_DENIED: no permission")
    assert entry["status"] == 403
    assert entry["at"], "登记必须带时间戳"
    assert is_key_blocked(KEY_403) is True
    assert get_key_block(KEY_403)["reason"].startswith("PERMISSION_DENIED")

    # 落盘：settings 里是合法 JSON，使用哈希键而非明文密钥
    assert KEY_403 not in settings.DISABLED_API_KEYS
    data = json.loads(settings.DISABLED_API_KEYS)
    hashed_403 = ak._block_storage_key(KEY_403)
    assert list(data) == [hashed_403]
    assert data[hashed_403]["status"] == 403

    # 密钥检测结束时会整体重置（冷却表 + 禁用登记），刚验证过的池子不背旧账
    cleared = await ak.clear_all_cooldowns()
    assert cleared == 1
    assert is_key_blocked(KEY_403) is False
    assert await is_key_cooled_down(KEY_403) is False
    assert json.loads(settings.DISABLED_API_KEYS or "{}") == {}

    # 模拟进程重启：内存清空后从 settings 重新载入（同时验证兼容历史明文格式）
    settings.DISABLED_API_KEYS = json.dumps({KEY_403: {"status": 403, "at": "t", "reason": "legacy"}})
    ak._key_blocks.clear()
    ak._key_blocks_loaded = False
    assert is_key_blocked(KEY_403) is True
    assert get_key_block(KEY_403)["reason"] == "legacy"

    # 运行时路径：mark_key_failure(403) 也会登记（真实 403 走这里）
    KEY_RUNTIME = "AIzaSy" + "e" * 33
    await mark_key_failure(KEY_RUNTIME, 403, reason="API key not valid")
    assert is_key_blocked(KEY_RUNTIME) is True
    assert KEY_RUNTIME not in settings.DISABLED_API_KEYS
    # 429 只是配额耗尽，不能进禁用名单
    await mark_key_failure(KEY_429, 429, cooldown_seconds=30)
    assert is_key_blocked(KEY_429) is False

    # 单键解除
    assert clear_key_block(KEY_403) is True
    assert is_key_blocked(KEY_403) is False
    assert await is_key_cooled_down(KEY_403) is False
    assert clear_key_block(KEY_403) is False  # 幂等
    assert hashed_403 not in json.loads(settings.DISABLED_API_KEYS)

    # 批量清空
    assert clear_all_key_blocks() == 1
    assert settings.DISABLED_API_KEYS == ""
    assert clear_all_key_blocks() == 0

asyncio.run(main())
'''
    _run_isolated(code, tmp_path)


def test_key_block_normalize_handles_legacy_shapes():
    from app.utils.api_key import _normalize_block

    assert _normalize_block({"status": 401, "at": "t", "reason": "r"}) == {
        "status": 401,
        "at": "t",
        "reason": "r",
    }
    # 手写简写 {"key": 403} 与脏数据
    assert _normalize_block(403)["status"] == 403
    assert _normalize_block({"status": "bad"})["status"] == 403
    assert _normalize_block({"at": 123, "reason": None}) == {
        "status": 403,
        "at": "",
        "reason": "",
    }
    assert _normalize_block("nonsense") is None


def test_api_key_enable_endpoint_and_dashboard_merge(tmp_path):
    code = r'''
from types import SimpleNamespace
from unittest.mock import patch

from fastapi.testclient import TestClient

from app.main import app
from app.api.dashboard import runtime as dashboard_runtime
from app.utils.request import ActiveRequestsManager
from app.utils.cache import ResponseCacheManager
from app.utils.api_key import is_key_blocked, record_key_block
import app.config.settings as settings

PASSWORD = "block-test-password-中文"
settings.WEB_PASSWORD = PASSWORD
settings.PASSWORD = PASSWORD

KEY_A = "AIzaSy" + "a" * 33
KEY_B = "AIzaSy" + "b" * 33
dashboard_runtime.key_manager = SimpleNamespace(api_keys=[KEY_A, KEY_B])
# /dashboard-data 还会读这两个运行时管理器（正常由 startup 创建），
# 这里给最小可用替身，避免只测禁用登记却要拉起整个应用。
dashboard_runtime.active_requests_manager = ActiveRequestsManager()
dashboard_runtime.response_cache_manager = ResponseCacheManager(600, 0)
dashboard_runtime.credential_manager = None

record_key_block(KEY_A, 403, reason="PERMISSION_DENIED: caller lacks permission")
assert is_key_blocked(KEY_A) is True

with patch("app.main._startup"), patch("app.main._shutdown"):
    client = TestClient(app)
    panel_id = "key#" + str(hash(KEY_A) & 0xFFFFFF)

    # 鉴权与管理密码同级
    assert client.post("/api/api-key-enable", json={"key_id": panel_id}).status_code == 400
    assert client.post(
        "/api/api-key-enable", json={"key_id": panel_id, "password": "nope"}
    ).status_code == 401
    # 缺标识 / 未知标识
    assert client.post("/api/api-key-enable", json={"password": PASSWORD}).status_code == 422
    assert client.post(
        "/api/api-key-enable", json={"key_id": "key#999999", "password": PASSWORD}
    ).status_code == 404
    # 未知标识不会误解除别的密钥
    assert is_key_blocked(KEY_A) is True

    # 面板数据：被禁用的那枚带 403 标注，另一枚不带
    data = client.get("/api/dashboard-data", params={"password": PASSWORD}).json()
    stats = {item["api_key"]: item for item in data["api_key_stats"]}
    blocked = stats[panel_id]
    assert blocked["disabled"] is True
    assert blocked["disabled_status"] == 403
    assert "PERMISSION_DENIED" in blocked["disabled_reason"]
    assert blocked["disabled_at"]
    other = stats["key#" + str(hash(KEY_B) & 0xFFFFFF)]
    assert other["disabled"] is False
    assert other["disabled_status"] is None
    assert data["disabled_key_count"] == 1

    # 启用：解除登记 + 清冷却，响应不含明文
    ok = client.post("/api/api-key-enable", json={"key_id": panel_id, "password": PASSWORD})
    assert ok.status_code == 200
    body = ok.json()
    assert body["status"] == "success"
    assert body["was_disabled"] is True
    assert KEY_A not in ok.text
    assert is_key_blocked(KEY_A) is False

    # 再查面板：标注已消失
    data = client.get("/api/dashboard-data", params={"password": PASSWORD}).json()
    stats = {item["api_key"]: item for item in data["api_key_stats"]}
    assert stats[panel_id]["disabled"] is False
    assert data["disabled_key_count"] == 0

    # 重复启用：幂等，was_disabled=False
    again = client.post("/api/api-key-enable", json={"key_id": panel_id, "password": PASSWORD})
    assert again.status_code == 200
    assert again.json()["was_disabled"] is False
'''
    _run_isolated(code, tmp_path)
