"""持久登录会话（HttpOnly 签名 Cookie）与调试模式（完整无截断抓包，仅下载导出与清理）端到端契约测试。"""
import asyncio
import io
import json
from pathlib import Path
import subprocess
import sys
import zipfile

ROOT = Path(__file__).resolve().parents[1]


def _run_isolated(code: str, tmp_path: Path):
    env_code = (
        f"import os\n"
        f"os.environ['DEBUG_CAPTURE_DIR'] = {str(tmp_path / 'debug_captures')!r}\n"
        f"os.environ['ENABLE_STORAGE'] = 'false'\n"
    ) + code
    result = subprocess.run(
        [sys.executable, "-c", env_code],
        cwd=ROOT,
        capture_output=True,
        text=True,
        timeout=60,
    )
    assert result.returncode == 0, f"STDOUT:\n{result.stdout}\nSTDERR:\n{result.stderr}"


def test_persistent_browser_session_cookie_lifecycle_and_security(tmp_path):
    code = r'''
import time
from types import SimpleNamespace
from unittest.mock import patch
from fastapi.testclient import TestClient
from app.main import app
from app.api.dashboard import runtime as dashboard_runtime
from app.api.dashboard.auth import (
    DASHBOARD_SESSION_COOKIE,
    issue_session_token,
    require_body_password,
    verify_session_token,
)
from app.utils.cache import ResponseCacheManager
from app.utils.request import ActiveRequestsManager
import app.config.settings as settings

settings.WEB_PASSWORD = "my-secret-password-中文"
settings.PASSWORD = "my-secret-password-中文"
settings.DASHBOARD_SESSION_TTL_DAYS = 30
dashboard_runtime.key_manager = SimpleNamespace(api_keys=[])
dashboard_runtime.response_cache_manager = ResponseCacheManager(600, 0)
dashboard_runtime.active_requests_manager = ActiveRequestsManager()
dashboard_runtime.credential_manager = None

with patch("app.main._startup"), patch("app.main._shutdown"):
    client = TestClient(app)

    # 1. 未登录状态：探测返回 False，管理接口 401
    assert client.get("/api/auth/session").json() == {"authenticated": False}
    assert client.get("/api/dashboard-data").status_code == 401
    assert client.post("/api/clear-logs", json={}).status_code == 400

    # 2. 密码错误 / 缺失密码
    assert client.post("/api/auth/login", json={}).status_code == 400
    bad_login = client.post("/api/auth/login", json={"password": "wrong", "remember": True})
    assert bad_login.status_code == 401
    assert DASHBOARD_SESSION_COOKIE not in bad_login.cookies

    # 3. 正确密码 + 记住浏览器：签发带 Max-Age 的 HttpOnly SameSite=Lax Cookie
    ok_login = client.post(
        "/api/auth/login",
        json={"password": settings.WEB_PASSWORD, "remember": True},
    )
    assert ok_login.status_code == 200, ok_login.text
    set_cookie = ok_login.headers.get("set-cookie", "")
    assert "HttpOnly" in set_cookie
    assert "samesite=lax" in set_cookie.lower()
    assert f"Max-Age={30 * 86400}" in set_cookie
    assert "Secure" not in set_cookie  # HTTP 下不加 Secure
    cookie_val = ok_login.cookies.get(DASHBOARD_SESSION_COOKIE)
    assert cookie_val and verify_session_token(cookie_val)

    # 4. HTTPS（含反向代理头）时附加 Secure 标志；remember=False 不设 Max-Age
    https_login = client.post(
        "/api/auth/login",
        json={"password": settings.WEB_PASSWORD, "remember": False},
        headers={"X-Forwarded-Proto": "https"},
    )
    assert https_login.status_code == 200
    https_cookie_hdr = https_login.headers.get("set-cookie", "")
    assert "Secure" in https_cookie_hdr
    assert "Max-Age=" not in https_cookie_hdr

    # 5. 模拟关闭浏览器后重新打开：仅携带持久化 Cookie（无 Authorization、无 body password）
    reopened = TestClient(app)
    reopened.cookies.set(DASHBOARD_SESSION_COOKIE, cookie_val, domain="testserver.local")
    assert reopened.get("/api/auth/session").json() == {"authenticated": True}
    assert reopened.get("/api/dashboard-data").status_code == 200
    assert reopened.get("/api/runtime-data").status_code == 200
    assert reopened.get("/api/logs").status_code == 200
    assert reopened.get("/api/debug/records").status_code == 200

    # Cookie 鉴权可直接执行写操作（无需再输入密码）
    toggle = reopened.post("/api/update-config", json={"key": "debug_mode", "value": True})
    assert toggle.status_code == 200, toggle.text
    assert settings.DEBUG_MODE is True
    cleared = reopened.post("/api/clear-logs", json={})
    assert cleared.status_code == 200, cleared.text

    # 6. 安全约束：显式提交错误密码时即使有 Cookie 也必须 401
    wrong_pw = reopened.post("/api/clear-logs", json={"password": "wrong-pw"})
    assert wrong_pw.status_code == 401

    # 7. CSRF 保护：跨站 Origin / Sec-Fetch-Site 拒绝 Cookie 写操作
    cross_origin = reopened.post(
        "/api/clear-logs",
        json={},
        headers={"Origin": "https://evil.example"},
    )
    assert cross_origin.status_code == 403
    cross_site = reopened.post(
        "/api/clear-logs",
        json={},
        headers={"Sec-Fetch-Site": "cross-site"},
    )
    assert cross_site.status_code == 403

    # 8. 修改 WEB_PASSWORD 后既有会话立即失效
    old_pw = settings.WEB_PASSWORD
    settings.WEB_PASSWORD = "rotated-new-password"
    assert not verify_session_token(cookie_val)
    assert reopened.get("/api/dashboard-data").status_code == 401
    assert reopened.post("/api/clear-logs", json={}).status_code == 401
    settings.WEB_PASSWORD = old_pw

    # 9. 过期令牌自动失效
    with patch("app.api.dashboard.auth.time.time", return_value=1000):
        expired_tok, _ = issue_session_token(remember=False)
    assert not verify_session_token(expired_tok)

    # 10. 退出登录清除 Cookie
    logout_res = reopened.post("/api/auth/logout")
    assert logout_res.status_code == 200
    assert "Max-Age=0" in logout_res.headers.get("set-cookie", "")
    assert reopened.get("/api/dashboard-data").status_code == 401
    assert reopened.get("/api/auth/session").json() == {"authenticated": False}

    # 11. 既有直接 Python 调用 require_body_password 契约兼容
    import asyncio
    res = asyncio.run(require_body_password({"password": settings.WEB_PASSWORD}))
    assert res["password"] == settings.WEB_PASSWORD
'''
    _run_isolated(code, tmp_path)


def test_debug_mode_captures_untruncated_upstream_request_and_model_reply_download_only(tmp_path):
    code = r'''
import asyncio
import io
import json
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch
import zipfile
import httpx
from fastapi.testclient import TestClient

from app.main import app
from app.api import route_runtime, nonstream_handlers, stream_handlers
from app.api.dashboard import runtime as dashboard_runtime
from app.services import GeminiClient, gemini
from app.utils.auth import custom_verify_password
from app.utils.cache import ResponseCacheManager
from app.utils.debug_capture import debug_capture_store
from app.utils.request import ActiveRequestsManager
import app.config.settings as settings

settings.WEB_PASSWORD = "debug-admin-password"
settings.PASSWORD = "debug-admin-password"
settings.ENABLE_VERTEX = False
settings.PUBLIC_MODE = False
settings.NONSTREAM_KEEPALIVE_ENABLED = False
settings.FAKE_STREAMING = False
settings.MAX_RETRY_NUM = 2
settings.CONCURRENT_REQUESTS = 1
settings.MAX_EMPTY_RESPONSES = 3
settings.MAX_REQUESTS_PER_MINUTE = 1000
settings.MAX_REQUESTS_PER_DAY_PER_IP = 1000
settings.RANDOM_STRING = False
settings.DEBUG_MODE = False
settings.DEBUG_MAX_RECORDS = 10

GeminiClient.AVAILABLE_MODELS = ["gemini-2.5-pro"]
route_runtime.key_manager = None
route_runtime.response_cache_manager = ResponseCacheManager(600, 0)
route_runtime.active_requests_manager = ActiveRequestsManager()
route_runtime.safety_settings = route_runtime.safety_settings_g2 = []
dashboard_runtime.key_manager = SimpleNamespace(api_keys=[])
dashboard_runtime.response_cache_manager = route_runtime.response_cache_manager
dashboard_runtime.active_requests_manager = route_runtime.active_requests_manager
dashboard_runtime.credential_manager = None

app.dependency_overrides[custom_verify_password] = lambda: True
app.dependency_overrides[route_runtime.verify_user_agent] = lambda: True

# 构造远超 256KB 请求截断阈值与 2MB 响应截断阈值的长内容
prompt_head = "PROMPT_START_UNIQUE_MARKER_"
prompt_tail = "_PROMPT_END_UNIQUE_MARKER_中文尾部"
huge_prompt = prompt_head + ("甲乙丙丁ABCD" * 35000) + prompt_tail  # > 350KB

thinking_head = "THINKING_START_UNIQUE_"
thinking_tail = "_THINKING_END_UNIQUE"
huge_thinking = thinking_head + ("深度思考推理步骤\n" * 20000) + thinking_tail

reply_head = "MODEL_REPLY_START_UNIQUE_"
reply_tail = "_MODEL_REPLY_END_UNIQUE_绝不截断"
huge_reply_chunk = "模型回复段落0123456789中文内容\n" * 12000  # ~350KB per chunk -> 8 chunks > 2.8MB!
full_expected_reply = reply_head + (huge_reply_chunk * 8) + reply_tail

secret_upstream_key = "AIzaSySecretUpstreamKeyNeverLeak1234567890"
retry_fired = {"done": False}


async def mock_upstream(request: httpx.Request):
    url = str(request.url)
    if ":streamGenerateContent" in url:
        chunks = [
            {"candidates": [{"content": {"parts": [{"text": huge_thinking, "thought": True}]}}]},
            {"candidates": [{"content": {"parts": [{"text": reply_head}]}}]},
        ]
        for _ in range(8):
            chunks.append({"candidates": [{"content": {"parts": [{"text": huge_reply_chunk}]}}]})
        chunks.append({
            "candidates": [{"content": {"parts": [{"text": reply_tail}]}, "finishReason": "STOP"}],
            "usageMetadata": {"promptTokenCount": 90000, "candidatesTokenCount": 50000, "thoughtsTokenCount": 12000, "totalTokenCount": 152000},
        })
        sse_body = "".join(f"data: {json.dumps(c, ensure_ascii=False)}\n\n" for c in chunks)
        return httpx.Response(200, headers={"content-type": "text/event-stream"}, text=sse_body)

    # 调试模式开启后的首次非流式请求：第 1 次模拟 429 限流，第 2 次返回完整超长响应
    if settings.DEBUG_MODE and not retry_fired["done"]:
        retry_fired["done"] = True
        return httpx.Response(429, json={"error": {"code": 429, "message": "UPSTREAM_QUOTA_EXCEEDED_FULL_DETAIL"}})
    wire = {
        "candidates": [{
            "content": {
                "parts": [
                    {"text": "NONSTREAM_THINKING_FULL", "thought": True},
                    {"text": reply_head + "非流式超长回复" + ("X" * 300000) + reply_tail},
                ]
            },
            "finishReason": "STOP",
        }],
        "usageMetadata": {"promptTokenCount": 100, "candidatesTokenCount": 200, "totalTokenCount": 300},
    }
    return httpx.Response(200, json=wire)


transport = httpx.AsyncClient(transport=httpx.MockTransport(mock_upstream))
async def get_client():
    return transport
async def select_keys(**kwargs):
    return [secret_upstream_key]

with (
    patch("app.main._startup"),
    patch("app.main._shutdown"),
    patch.object(gemini, "get_async_client", get_client),
    patch.object(nonstream_handlers, "select_valid_api_keys", select_keys),
    patch.object(stream_handlers, "select_valid_api_keys", select_keys),
    patch.object(nonstream_handlers, "compute_inter_batch_backoff", lambda n: 0.001),
):
    client = TestClient(app)
    login = client.post("/api/auth/login", json={"password": settings.WEB_PASSWORD, "remember": True})
    assert login.status_code == 200

    # 1. 调试模式关闭时：发请求不会产生抓包
    r_off = client.post(
        "/v1/chat/completions",
        json={"model": "gemini-2.5-pro", "stream": False, "messages": [{"role": "user", "content": "hello off"}]},
    )
    assert r_off.status_code == 200
    meta_off = client.get("/api/debug/records").json()
    assert meta_off["enabled"] is False
    assert meta_off["count"] == 0
    assert meta_off["records"] == []

    # 2. 开启调试模式
    on_res = client.post("/api/update-config", json={"key": "debug_mode", "value": True})
    assert on_res.status_code == 200
    assert client.get("/api/dashboard-data?summary=true").json()["debug_mode"] is True

    # 3. 发送超大流式请求（>350KB 输入，>2.8MB 模型回复）
    r_stream = client.post(
        "/v1/chat/completions",
        json={
            "model": "gemini-2.5-pro",
            "stream": True,
            "messages": [
                {"role": "system", "content": "SYSTEM_PROMPT_EXACT_MARKER"},
                {"role": "user", "content": huge_prompt},
            ],
        },
    )
    assert r_stream.status_code == 200
    stream_rid = r_stream.headers["x-request-id"]

    # 4. 发送带重试的非流式请求（第 1 次 429，第 2 次成功）
    r_nonstream = client.post(
        "/v1/chat/completions",
        json={
            "model": "gemini-2.5-pro",
            "stream": False,
            "messages": [{"role": "user", "content": "NONSTREAM_PROMPT_MARKER"}],
        },
    )
    assert r_nonstream.status_code == 200
    nonstream_rid = r_nonstream.headers["x-request-id"]

    # 5. 校验「web上不能看要下载」：列表接口严格只返回元数据，不含任何正文或上游请求体
    records_resp = client.get("/api/debug/records")
    assert records_resp.status_code == 200
    records_raw_text = records_resp.text
    for forbidden in (
        prompt_head,
        prompt_tail,
        thinking_head,
        reply_head,
        reply_tail,
        "SYSTEM_PROMPT_EXACT_MARKER",
        "NONSTREAM_PROMPT_MARKER",
        secret_upstream_key,
    ):
        assert forbidden not in records_raw_text, f"敏感/正文内容泄露到列表接口: {forbidden}"
    records_json = records_resp.json()
    assert records_json["enabled"] is True
    assert records_json["count"] == 2
    ids = {r["request_id"] for r in records_json["records"]}
    assert ids == {stream_rid, nonstream_rid}

    # 6. 下载单条 JSON（带 attachment 响应头，零截断，上游密钥脱敏）
    dl_json = client.get(f"/api/debug/records/{stream_rid}/download?format=json")
    assert dl_json.status_code == 200
    assert "attachment" in dl_json.headers.get("content-disposition", "").lower()
    assert dl_json.headers.get("x-content-type-options") == "nosniff"
    assert dl_json.headers.get("cache-control") == "no-store"
    assert secret_upstream_key not in dl_json.text

    doc = dl_json.json()
    # 验证模型完整回复（>2.8MB，完全未截断）
    assert doc["model_response"]["text"] == full_expected_reply
    assert doc["model_response"]["reasoning"] == huge_thinking
    # 验证上游收到的具体请求（完整 Gemini payload，未截断）
    assert len(doc["upstream_attempts"]) == 1
    up_req = doc["upstream_attempts"][0]["request"]
    assert up_req["method"] == "POST"
    assert ":streamGenerateContent" in up_req["url"]
    assert up_req["headers"].get("x-goog-api-key") == "[REDACTED]"
    assert up_req["body"]["system_instruction"]["parts"][0]["text"] == "SYSTEM_PROMPT_EXACT_MARKER"
    assert up_req["body"]["contents"][0]["parts"][0]["text"] == huge_prompt
    # 验证上游流式原始分片未截断
    assert len(doc["upstream_attempts"][0]["response"]["raw_chunks"]) == 11
    # 验证客户端原始请求与响应未截断
    assert doc["client_request"]["body"]["messages"][1]["content"] == huge_prompt
    assert reply_tail in doc["client_response"]["raw_body"]

    # 7. 下载带重试的非流式记录：同时包含失败尝试（429 原文）和成功尝试（完整回复）
    dl_retry = client.get(f"/api/debug/records/{nonstream_rid}/download?format=json").json()
    assert len(dl_retry["upstream_attempts"]) == 2
    assert dl_retry["upstream_attempts"][0]["status_code"] == 429
    assert "UPSTREAM_QUOTA_EXCEEDED_FULL_DETAIL" in str(dl_retry["upstream_attempts"][0]["response"]["raw_error_body"])
    assert dl_retry["upstream_attempts"][1]["status_code"] == 200
    assert reply_tail in dl_retry["model_response"]["text"]
    assert dl_retry["model_response"]["reasoning"] == "NONSTREAM_THINKING_FULL"

    # 8. 下载单条 TXT（可读格式，保留真实换行且绝不截断）
    dl_txt = client.get(f"/api/debug/records/{stream_rid}/download?format=txt")
    assert dl_txt.status_code == 200
    assert "attachment" in dl_txt.headers.get("content-disposition", "").lower()
    assert dl_txt.headers.get("x-content-type-options") == "nosniff"
    assert prompt_head in dl_txt.text and prompt_tail in dl_txt.text
    assert reply_head in dl_txt.text and reply_tail in dl_txt.text
    assert thinking_head in dl_txt.text and thinking_tail in dl_txt.text
    assert secret_upstream_key not in dl_txt.text

    # 9. 打包下载全部 (.zip)
    dl_zip = client.get("/api/debug/download-all")
    assert dl_zip.status_code == 200
    assert "attachment" in dl_zip.headers.get("content-disposition", "").lower()
    with zipfile.ZipFile(io.BytesIO(dl_zip.content), "r") as zf:
        names = zf.namelist()
        assert "manifest.json" in names
        assert any(stream_rid in n and n.endswith(".json") for n in names)
        assert any(nonstream_rid in n and n.endswith(".json") for n in names)

    # 10. 路径穿越与非法 ID 防御
    assert client.get("/api/debug/records/..%2Findex/download").status_code in (400, 404)
    assert client.post("/api/debug/delete", json={"request_id": "../evil"}).status_code == 400

    # 11. 关闭调试模式后：旧记录仍可下载，新请求不再被抓取
    assert client.post("/api/update-config", json={"key": "debug_mode", "value": False}).status_code == 200
    assert client.get(f"/api/debug/records/{stream_rid}/download?format=json").status_code == 200
    r_after_off = client.post(
        "/v1/chat/completions",
        json={"model": "gemini-2.5-pro", "stream": False, "messages": [{"role": "user", "content": "after off"}]},
    )
    assert r_after_off.status_code == 200
    assert client.get("/api/debug/records").json()["count"] == 2

    # 12. 单条删除与全部清理
    del_res = client.post("/api/debug/delete", json={"request_id": nonstream_rid})
    assert del_res.status_code == 200
    assert client.get("/api/debug/records").json()["count"] == 1
    assert client.get(f"/api/debug/records/{nonstream_rid}/download").status_code == 404

    clear_res = client.post("/api/debug/clear", json={})
    assert clear_res.status_code == 200
    assert clear_res.json()["cleared"] == 1
    assert client.get("/api/debug/records").json()["count"] == 0
    assert client.get("/api/debug/download-all").status_code == 404

    # 13. 环形淘汰 + 面板热更新保存数量/容量上限（调低时立即淘汰最旧整条，绝不截断单条内容）
    assert client.post("/api/update-config", json={"key": "debug_max_records", "value": 0}).status_code == 422
    assert client.post("/api/update-config", json={"key": "debug_max_records", "value": 10001}).status_code == 422
    assert client.post("/api/update-config", json={"key": "debug_max_total_mb", "value": 5}).status_code == 422

    assert client.post("/api/update-config", json={"key": "debug_max_records", "value": 5}).status_code == 200
    assert client.post("/api/update-config", json={"key": "debug_max_total_mb", "value": 300}).status_code == 200
    dash = client.get("/api/dashboard-data?summary=true").json()
    assert dash["debug_max_records"] == 5
    assert dash["debug_max_total_mb"] == 300

    for idx in range(4):
        debug_capture_store.save(
            f"rec-{idx}",
            {"summary": {"request_id": f"rec-{idx}"}, "model_response": {"text": f"full-{idx}"}},
            {"request_id": f"rec-{idx}", "model": "m"},
        )
    assert [r["request_id"] for r in debug_capture_store.list_metadata()["records"]] == ["rec-3", "rec-2", "rec-1", "rec-0"]

    # 直接在面板调低保存数量为 2，应立即淘汰掉最旧两条并更新元数据
    shrink = client.post("/api/update-config", json={"key": "debug_max_records", "value": 2})
    assert shrink.status_code == 200
    remaining = [r["request_id"] for r in client.get("/api/debug/records").json()["records"]]
    assert remaining == ["rec-3", "rec-2"]
    assert not debug_capture_store.has_record("rec-0")
    assert not debug_capture_store.has_record("rec-1")

asyncio.run(transport.aclose())
'''
    _run_isolated(code, tmp_path)


def test_debug_mode_captures_vertex_sdk_bytes_safely(tmp_path):
    code = r'''
import asyncio
import json
from types import SimpleNamespace
import app.config.settings as settings
from app.utils.debug_capture import debug_capture_store
from app.utils.logging import _current_request_report
from app.utils.request_reporting import RequestReport
from app.utils.upstream_reporting import tracked_sdk_call

settings.DEBUG_MODE = True


class FakePart:
    def model_dump(self, **kwargs):
        return {"text": "vertex-answer-完整回复", "thought_signature": b"\x01\x02\xff"}


class FakeResponse:
    def model_dump(self, **kwargs):
        return {
            "candidates": [{
                "content": {"parts": [{"text": "vertex-think", "thought": True}, {"text": "vertex-answer-完整回复", "thoughtSignature": b"\xaa\xbb"}]},
                "finishReason": "STOP",
            }],
            "usageMetadata": {"promptTokenCount": 12, "candidatesTokenCount": 34, "totalTokenCount": 46},
        }


async def fake_generate_content(**kwargs):
    return FakeResponse()


async def main():
    report = RequestReport({"type": "http", "method": "POST", "path": "/v1/chat/completions", "headers": []})
    token = _current_request_report.set(report)
    try:
        res = await tracked_sdk_call(
            fake_generate_content,
            backend="Vertex AI",
            model="gemini-2.5-pro",
            contents=[{"role": "user", "parts": [FakePart()]}],
            config={"temperature": 0.7},
        )
        assert res is not None
        report.status = 200
        report.complete = True
        report.emit()
    finally:
        _current_request_report.reset(token)

    found = debug_capture_store.get_record_file(report.request_id)
    assert found is not None
    file_path, meta = found
    doc = json.loads(file_path.read_text(encoding="utf-8"))
    assert doc["model_response"]["text"] == "vertex-answer-完整回复"
    assert doc["model_response"]["reasoning"] == "vertex-think"
    assert doc["upstream_attempts"][0]["request"]["body"]["config"]["temperature"] == 0.7
    # bytes 字段应被安全编码为 base64 而不是抛 TypeError
    assert doc["upstream_attempts"][0]["request"]["body"]["contents"][0]["parts"][0]["thought_signature"]["__type__"] == "bytes_base64"


asyncio.run(main())
'''
    _run_isolated(code, tmp_path)
