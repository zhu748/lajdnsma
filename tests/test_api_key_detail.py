"""单键详情端点（POST /api/api-key-detail）契约测试。

面板列表只展示 key# 哈希标识，用户需要能看到并复制对应明文，因此新增该
端点。这里锁定：鉴权与管理密码同级、十进制/十六进制标识都能解析、未知标识
返回 404 且响应不夹带其它密钥。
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


def test_api_key_detail_endpoint(tmp_path):
    code = r'''
from types import SimpleNamespace
from unittest.mock import patch
from fastapi.testclient import TestClient
from app.main import app
from app.api.dashboard import runtime as dashboard_runtime
import app.config.settings as settings

PASSWORD = "detail-test-password-中文"
settings.WEB_PASSWORD = PASSWORD
settings.PASSWORD = PASSWORD

KEY_A = "AIzaSy" + "a" * 33
KEY_B = "AQ." + "b" * 40
dashboard_runtime.key_manager = SimpleNamespace(api_keys=[KEY_A, KEY_B])

with patch("app.main._startup"), patch("app.main._shutdown"):
    client = TestClient(app)

    panel_id = "key#" + str(hash(KEY_A) & 0xFFFFFF)
    hex_id = "key#" + format(hash(KEY_A) & 0xFFFFFF, "06x")

    # 鉴权与管理密码同级：缺密码 400、错密码 401
    assert client.post("/api/api-key-detail", json={"key_id": panel_id}).status_code == 400
    assert client.post(
        "/api/api-key-detail", json={"key_id": panel_id, "password": "nope"}
    ).status_code == 401

    # 缺少标识 → 422
    assert client.post("/api/api-key-detail", json={"password": PASSWORD}).status_code == 422

    # 面板十进制标识 → 精确返回该密钥，且不夹带其它密钥
    ok = client.post("/api/api-key-detail", json={"key_id": panel_id, "password": PASSWORD})
    assert ok.status_code == 200, ok.text
    body = ok.json()
    assert body == {"status": "success", "key_id": panel_id, "key": KEY_A}
    assert KEY_B not in ok.text

    # 日志/PVP 使用的十六进制标识同样可解析
    hex_body = client.post(
        "/api/api-key-detail", json={"key_id": hex_id, "password": PASSWORD}
    ).json()
    assert hex_body["key"] == KEY_A

    # 不带 key# 前缀也接受
    bare = client.post(
        "/api/api-key-detail", json={"key_id": panel_id[4:], "password": PASSWORD}
    ).json()
    assert bare["key"] == KEY_A

    # 未知标识 → 404
    missing = client.post(
        "/api/api-key-detail", json={"key_id": "key#zzzzzz", "password": PASSWORD}
    )
    assert missing.status_code == 404
    assert "未找到该密钥" in missing.json()["detail"]

    # 空密钥池 → 404
    dashboard_runtime.key_manager = SimpleNamespace(api_keys=[])
    assert client.post(
        "/api/api-key-detail", json={"key_id": panel_id, "password": PASSWORD}
    ).status_code == 404
'''

    _run_isolated(code, tmp_path)


def test_resolve_key_by_id_prefers_decimal_and_ignores_noise(tmp_path):
    code = r'''
from types import SimpleNamespace
from app.api.dashboard.api_keys import _resolve_key_by_id

KEY = "AIzaSy" + "c" * 33
manager = SimpleNamespace(api_keys=[KEY, None, 42])
value = hash(KEY) & 0xFFFFFF

assert _resolve_key_by_id(manager, "key#" + str(value)) == KEY
assert _resolve_key_by_id(manager, "KEY#" + format(value, "06x").upper()) == KEY
assert _resolve_key_by_id(manager, "  key#" + str(value) + "  ") == KEY
assert _resolve_key_by_id(manager, "") is None
assert _resolve_key_by_id(manager, "key#") is None
assert _resolve_key_by_id(manager, "key#nothex") is None
assert _resolve_key_by_id(SimpleNamespace(api_keys=None), "key#1") is None
'''

    _run_isolated(code, tmp_path)
