"""以原始 Python 应用（app/）对接假上游：在传输层把 generativelanguage.googleapis.com 重定向到本地假上游。
Python 版没有覆盖上游地址的配置项，因此这里用 monkeypatch（只影响本次进程）。"""
import os, sys
UP = os.environ["DIFF_UPSTREAM"]
os.environ.update({
    "PASSWORD": "diff-password-123", "WEB_PASSWORD": "diff-password-123",
    "GEMINI_API_KEYS": "AIzaSy" + "A" * 33 + ", AIzaSy" + "B" * 33,
    "SKIP_CHECK_API_KEY": "true", "ENABLE_STORAGE": "false", "RANDOM_STRING": "false", "PREFILL_FIX": "false",
    "FAKE_STREAMING": "false", "ENABLE_THINKING": "true", "MAX_THINKING": "true", "ENABLE_VERTEX": "false",
    "ENABLE_VERTEX_EXPRESS": "false", "SAFETY_MODE": "default", "SEARCH_MODE": "false", "PUBLIC_MODE": "false",
    "DEBUG_MODE": "false", "MAX_REQUESTS_PER_MINUTE": "10000", "MAX_REQUESTS_PER_DAY_PER_IP": "1000000",
    "MAX_OUTBOUND_RPM": "10000", "API_KEY_DAILY_LIMIT": "100000", "CACHE_EXPIRY_TIME": "600",
    "LOG_RESPONSE_PREVIEW_CHARS": "200",
})
sys.path.insert(0, os.getcwd())
import httpx
import app.utils.http_client as hc

_orig_build = hc.build_async_client


class Redirect(httpx.AsyncHTTPTransport):
    def handle_async_request(self, request):
        if request.url.host == "generativelanguage.googleapis.com":
            request.url = request.url.copy_with(scheme="http", host="127.0.0.1", port=int(UP.rsplit(":", 1)[1]))
        return super().handle_async_request(request)


def build(*, event_hooks=None, transport=None):
    return _orig_build(event_hooks=event_hooks, transport=transport or Redirect())


hc.build_async_client = build
hc._async_client = None

import uvicorn
from app.main import app

uvicorn.run(app, host="127.0.0.1", port=int(sys.argv[1]), log_level="warning")
