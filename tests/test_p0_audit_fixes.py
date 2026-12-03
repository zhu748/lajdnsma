"""回归契约测试：锁定代码深度审查 P0 级修复项（隔离进程运行，免受历史 stub 污染）。"""
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]


def _run_isolated(code: str):
    result = subprocess.run(
        [sys.executable, "-c", code],
        cwd=ROOT,
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert result.returncode == 0, f"STDOUT:\n{result.stdout}\nSTDERR:\n{result.stderr}"


def test_p0_audit_fixes():
    _run_isolated(
        r'''
import importlib
import sys
from unittest.mock import patch

# 1. error_handling.extract_retry_delay 毫秒单位分支必须可达
from app.utils.error_handling import extract_retry_delay

class FakeResp:
    headers = {}
    def json(self):
        return {"error": {"details": [{"retryDelay": "6500ms"}]}}

assert extract_retry_delay(FakeResp()) == 6.5

# 2. logging.redact_log_text 覆盖 AQ. 新格式密钥
from app.utils.logging import redact_log_text

aq_key = "AQ." + "AbCdEf0123456789_-" * 2
redacted = redact_log_text(f"upstream failed for {aq_key}")
assert aq_key not in redacted
assert "[密钥已隐藏]" in redacted

# 3. maintenance.handle_exception 对 KeyboardInterrupt 调 sys.__excepthook__ 不递归
from app.utils.maintenance import handle_exception

called = []
with patch.object(sys, "__excepthook__", lambda t, v, tb: called.append(t)):
    with patch.object(sys, "excepthook", handle_exception):
        handle_exception(KeyboardInterrupt, KeyboardInterrupt(), None)
assert called == [KeyboardInterrupt]

# 4. 四个核心模块的 __doc__ 非空
for mod_name in (
    "app.services.gemini",
    "app.services.embedding",
    "app.vertex.api_helpers",
    "app.vertex.routes.openai_direct",
):
    mod = importlib.import_module(mod_name)
    assert mod.__doc__, f"{mod_name}.__doc__ should not be None"

# 5. 独立 Vertex 入口正确注册 /vertex/health、/vertex/status 与 /v1/models
from app.vertex.main import app as vertex_app

paths = {getattr(route, "path", "") for route in vertex_app.routes}
assert "/vertex/health" in paths
assert "/vertex/status" in paths
assert "/v1/models" in paths
assert "/v1/chat/completions" in paths

# 6. deploy_info 兼容 (data, error) 元组与旧版 dict
from app.utils.deploy_info import _unpack_github_result

assert _unpack_github_result(({"sha": "abc"}, "")) == ({"sha": "abc"}, "")
assert _unpack_github_result((None, "rate limited")) == (None, "rate limited")
assert _unpack_github_result({"sha": "abc"}) == ({"sha": "abc"}, "")
assert _unpack_github_result(None) == (None, "")
'''
    )
