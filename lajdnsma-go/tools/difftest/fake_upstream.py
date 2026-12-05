"""Differential-test fake Gemini upstream.

Records every upstream request and answers deterministically according to the
last user turn's text:
  CALL_TOOL -> functionCall get_weather(city=<rest>)
  THINK     -> a thought part before the text
  FAIL_ONCE -> first request after a /__reset_fail answers HTTP 429 (RetryInfo 1s)
  FAIL_ALWAYS -> every request answers HTTP 429
  otherwise  -> "ECHO:" + text
"""
import json, threading, re
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MODELS = [
    {"name": "models/gemini-2.5-flash", "version": "2.5-flash", "displayName": "Gemini 2.5 Flash",
     "description": "fake", "inputTokenLimit": 1048576, "outputTokenLimit": 8192},
    {"name": "models/gemini-2.5-pro", "version": "2.5-pro", "displayName": "Gemini 2.5 Pro",
     "description": "fake", "inputTokenLimit": 1048576, "outputTokenLimit": 8192},
    {"name": "models/text-embedding-004", "version": "text-embedding-004", "displayName": "Embedding",
     "description": "fake", "inputTokenLimit": 2048, "outputTokenLimit": 1},
]
USAGE = {"promptTokenCount": 5, "candidatesTokenCount": 4, "totalTokenCount": 9}
KEEP_HEADERS = ("content-type", "accept", "user-agent", "x-goog-api-client", "x-goog-api-key",
                "accept-encoding", "anthropic-version", "x-api-key")
LOCK = threading.Lock()
LOG = []
STATE = {"fail_once": False}


def last_user_text(body):
    try:
        contents = body.get("contents") or []
    except AttributeError:
        return ""
    if isinstance(contents, dict):
        contents = [contents]
    for turn in reversed(contents):
        role = turn.get("role", "user") if isinstance(turn, dict) else "user"
        if role != "user":
            continue
        parts = turn.get("parts") or []
        out = []
        for p in parts:
            if isinstance(p, dict) and isinstance(p.get("text"), str) and not p.get("thought"):
                out.append(p["text"])
        return "".join(out)
    return ""


def parts_for(text):
    if "CALL_TOOL" in text:
        city = text.split("CALL_TOOL", 1)[1].strip() or "北京"
        return [{"functionCall": {"name": "get_weather", "args": {"city": city}}}], "text"
    if "THINK" in text:
        return [{"thought": True, "text": "让我想一想。"}, {"text": "ECHO:" + text}], "text"
    return [{"text": "ECHO:" + text}], "text"


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *a):  # quiet
        pass

    def _send(self, status, payload, ctype="application/json"):
        data = payload if isinstance(payload, bytes) else json.dumps(payload, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def _body(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        try:
            return json.loads(raw) if raw else None
        except ValueError:
            return {"_raw": raw.decode("utf-8", "replace")}

    def do_GET(self):
        path, _, query = self.path.partition("?")
        if path == "/__log":
            since = int(re.search(r"since=(\d+)", query).group(1)) if "since=" in query else 0
            with LOCK:
                items = LOG[since:]
            return self._send(200, {"next": since + len(items), "items": items})
        if path == "/v1beta/models" or path == "/v1/models":
            return self._send(200, {"models": MODELS})
        return self._send(404, {"error": {"code": 404, "message": "not found", "status": "NOT_FOUND"}})

    def do_POST(self):
        body = self._body()
        headers = {k: v for k, v in self.headers.items() if k.lower() in KEEP_HEADERS}
        with LOCK:
            LOG.append({"method": "POST", "path": self.path, "headers": headers, "body": body})
        path, _, query = self.path.partition("?")
        text = last_user_text(body)
        fail = "FAIL_ALWAYS" in text
        if STATE["fail_once"]:
            STATE["fail_once"] = False
            fail = True
        if fail:
            return self._send(429, {"error": {"code": 429, "message": "Quota exceeded for fake quota",
                                              "status": "RESOURCE_EXHAUSTED",
                                              "details": [{"@type": "type.googleapis.com/google.rpc.RetryInfo",
                                                           "retryDelay": "1s"}]}})
        if path.endswith(":batchEmbedContents"):
            reqs = (body or {}).get("requests") or []
            n = max(1, len(reqs))
            return self._send(200, {"embeddings": [{"values": [0.1 * (i + 1), 0.2, 0.3]} for i in range(n)]})
        model = path.split("/models/", 1)[1].split(":", 1)[0].replace("models/", "")
        parts, kind = parts_for(text)
        base = {"responseId": "fake-123", "modelVersion": model}
        if path.endswith(":streamGenerateContent"):
            first = {"candidates": [{"content": {"role": "model", "parts": [parts[0] if kind != "text" else {"text": "ECHO:"}]}}]}
            second = dict(base, candidates=[{"content": {"role": "model", "parts": parts}, "finishReason": "STOP"}],
                          usageMetadata=USAGE)
            frames = b"".join(b"data: " + json.dumps(c, ensure_ascii=False).encode() + b"\n\n" for c in (first, second))
            return self._send(200, frames, "text/event-stream")
        resp = dict(base, candidates=[{"content": {"role": "model", "parts": parts}, "finishReason": "STOP", "index": 0}],
                    usageMetadata=USAGE)
        return self._send(200, resp)


def start(port=18080):
    srv = ThreadingHTTPServer(("127.0.0.1", port), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv
