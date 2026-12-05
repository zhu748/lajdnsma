"""Python/Go 差分验证：把同一批 HTTP 请求分别发给 Python 版（app/）与 Go 版（lajdnsma-go/），
两者都指向同一个本地假上游，然后逐个比较状态码、Content-Type、归一化后的响应体（JSON 或 SSE 事件）
以及两边实际发往上游的请求（方法、路径、请求头、请求体）。

用法（在仓库任意位置执行，需要 Python 项目的 .venv 与已构建的 Go 二进制）：
    cd lajdnsma-go && make build && python3 tools/difftest/harness.py            # 全部用例
    python3 tools/difftest/harness.py openai_basic claude_stream                # 只跑指定用例

环境变量：REPO_ROOT（仓库根目录，默认取本脚本的上上级目录）、GO_BIN（Go 二进制，默认 lajdnsma-go/bin/hajimi）、
PYTHON（Python 解释器，默认 <仓库>/.venv/bin/python）。
随机 ID、时间戳、运行环境相关的 User-Agent 在比较前会被归一化。
"""
import base64, difflib, http.client, json, os, re, subprocess, sys, tempfile, time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import fake_upstream as fu

UP_PORT, PY_PORT, GO_PORT = 18080, 18081, 18082
KEY_A, KEY_B = "AIzaSy" + "A" * 33, "AIzaSy" + "B" * 33
PW = "diff-password-123"
PNG = base64.b64encode(bytes.fromhex(
    "89504e470d0a1a0a0000000d49484452000000010000000108060000001f15c4890000000d4944415478da63f8ffff3f0300050001"
    "ff5ac2ae0000000049454e44ae426082")).decode()
REPO = os.environ.get("REPO_ROOT") or os.path.abspath(os.path.join(HERE, "..", "..", ".."))
GO_DIR = os.path.join(REPO, "lajdnsma-go")
GO_BIN = os.environ.get("GO_BIN") or os.path.join(GO_DIR, "bin", "hajimi")
PYTHON = os.environ.get("PYTHON") or os.path.join(REPO, ".venv", "bin", "python")
OUT = os.environ.get("DIFF_OUT") or tempfile.mkdtemp(prefix="difftest-")

ENV = {
    "PATH": os.environ["PATH"], "HOME": os.environ.get("HOME", "/root"),
    "PASSWORD": PW, "WEB_PASSWORD": PW, "GEMINI_API_KEYS": KEY_A + ", " + KEY_B,
    "SKIP_CHECK_API_KEY": "true", "ENABLE_STORAGE": "false", "RANDOM_STRING": "false", "PREFILL_FIX": "false",
    "FAKE_STREAMING": "false", "ENABLE_THINKING": "true", "MAX_THINKING": "true", "ENABLE_VERTEX": "false",
    "ENABLE_VERTEX_EXPRESS": "false", "SAFETY_MODE": "default", "SEARCH_MODE": "false", "PUBLIC_MODE": "false",
    "DEBUG_MODE": "false", "MAX_REQUESTS_PER_MINUTE": "10000", "MAX_REQUESTS_PER_DAY_PER_IP": "1000000",
    "MAX_OUTBOUND_RPM": "10000", "API_KEY_DAILY_LIMIT": "100000", "CACHE_EXPIRY_TIME": "600",
    "LOG_RESPONSE_PREVIEW_CHARS": "200", "DIFF_UPSTREAM": f"http://127.0.0.1:{UP_PORT}",
}
AUTH = {"Authorization": "Bearer " + PW, "Content-Type": "application/json"}
M = "gemini-2.5-flash"
SCHEMA = {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}
OA_TOOL = {"type": "function", "function": {"name": "get_weather", "description": "查询天气", "parameters": {
    "type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}}
CL_TOOL = {"name": "get_weather", "description": "查询天气", "input_schema": {
    "type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}
GE_TOOL = {"functionDeclarations": [{"name": "get_weather", "description": "查询天气", "parameters": SCHEMA}]}


def oa(msgs, **kw):
    return dict(model=M, messages=msgs, **kw)


def cl(msgs, **kw):
    return dict(model=M, max_tokens=1024, messages=msgs, **kw)


def ge(text, **kw):
    return dict(contents=[{"role": "user", "parts": [{"text": text}]}], **kw)


CALL = "CALL_TOOL 北京"
HIST = [
    {"role": "system", "content": "你是助手"},
    {"role": "user", "content": CALL},
    {"role": "assistant", "content": None, "tool_calls": [{"id": "call_abc123", "type": "function",
                                                          "function": {"name": "get_weather", "arguments": "{\"city\":\"北京\"}"}}]},
    {"role": "tool", "tool_call_id": "call_abc123", "content": "晴，25°C"},
    {"role": "user", "content": "总结"},
]
CASES = [
    ("openai_basic", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "你好"}])),
    ("openai_system_params", "POST", "/v1/chat/completions", AUTH, oa(
        [{"role": "system", "content": "简洁回答"}, {"role": "user", "content": "介绍自己"}],
        temperature=0.3, top_p=0.9, max_tokens=100, presence_penalty=0.1, frequency_penalty=0.2, stop=["。"], seed=42,
        response_format={"type": "json_object"})),
    ("openai_tools", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": CALL}], tools=[OA_TOOL], tool_choice="auto")),
    ("openai_tool_forced", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "随便"}], tools=[OA_TOOL],
                                                                   tool_choice={"type": "function", "function": {"name": "get_weather"}})),
    ("openai_tool_none", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": CALL}], tools=[OA_TOOL], tool_choice="none")),
    ("openai_thinking", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "THINK 1+1"}])),
    ("openai_thinking_budget", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "THINK 2+2"}], reasoning_effort="medium")),
    ("openai_history_tool", "POST", "/v1/chat/completions", AUTH, oa(HIST)),
    ("openai_image", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": [
        {"type": "text", "text": "描述图片"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64," + PNG}}]}])),
    ("openai_stream", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "流式讲个故事"}], stream=True)),
    ("openai_stream_tools", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": CALL + " 流式"}], stream=True, tools=[OA_TOOL])),
    ("openai_stream_think", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "THINK 想一下"}], stream=True)),
    ("openai_stream_usage", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "统计用量"}], stream=True, stream_options={"include_usage": True})),
    ("openai_bare_path", "POST", "/chat/completions", AUTH, oa([{"role": "user", "content": "裸路径"}])),
    ("openai_n2_error", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "x"}], n=2)),
    ("openai_bad_role", "POST", "/v1/chat/completions", AUTH, oa([{"role": "bank", "content": "x"}])),
    ("openai_no_content", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user"}])),
    ("openai_missing_model", "POST", "/v1/chat/completions", AUTH, {"messages": [{"role": "user", "content": "x"}]}),
    ("openai_bad_json", "POST", "/v1/chat/completions", AUTH, "{not json"),
    ("openai_invalid_model", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "x"}]) | {"model": "nope-model"}),
    ("openai_max_tokens_alias", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "别名"}], max_completion_tokens=77)),
    ("claude_basic", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": "你好"}])),
    ("claude_system", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": "介绍自己"}], system="简洁回答", temperature=0.4, top_p=0.9, top_k=5, stop_sequences=["。"])),
    ("claude_tools", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": CALL}], tools=[CL_TOOL])),
    ("claude_tool_forced", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": "随便"}], tools=[CL_TOOL], tool_choice={"type": "tool", "name": "get_weather"})),
    ("claude_thinking", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": "THINK 想一下"}], thinking={"type": "enabled", "budget_tokens": 1024})),
    ("claude_blocks", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": [{"type": "text", "text": "看图"}, {
        "type": "image", "source": {"type": "base64", "media_type": "image/png", "data": PNG}}]}])),
    ("claude_history_tool", "POST", "/v1/messages", AUTH, cl([
        {"role": "user", "content": CALL},
        {"role": "assistant", "content": [{"type": "tool_use", "id": "toolu_abc123", "name": "get_weather", "input": {"city": "北京"}}]},
        {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_abc123", "content": "晴"}]}, {"role": "user", "content": "总结"}])),
    ("claude_stream", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": "流式讲个故事"}], stream=True)),
    ("claude_stream_tools", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": CALL + " 流式"}], stream=True, tools=[CL_TOOL])),
    ("claude_stream_think", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": "THINK 想一下"}], stream=True)),
    ("claude_alt_path", "POST", "/anthropic/v1/messages", AUTH, cl([{"role": "user", "content": "换路径"}])),
    ("claude_no_max_tokens", "POST", "/v1/messages", AUTH, {"model": M, "messages": [{"role": "user", "content": "x"}]}),
    ("responses_basic", "POST", "/v1/responses", AUTH, {"model": M, "input": "你好"}),
    ("responses_instructions", "POST", "/v1/responses", AUTH, {
        "model": M, "instructions": "简洁回答", "input": [{"role": "user", "content": "介绍自己"}],
        "max_output_tokens": 200, "temperature": 0.5, "top_p": 0.9}),
    ("responses_tools", "POST", "/v1/responses", AUTH, {
        "model": M, "input": CALL, "tools": [dict(type="function", name="get_weather", description="查询天气", parameters=SCHEMA)]}),
    ("responses_forced_tool", "POST", "/v1/responses", AUTH, {
        "model": M, "input": "随便", "tools": [dict(type="function", name="get_weather", description="查询天气", parameters=SCHEMA)],
        "tool_choice": {"type": "function", "name": "get_weather"}}),
    ("responses_think", "POST", "/v1/responses", AUTH, {"model": M, "input": "THINK 想一下", "reasoning": {"effort": "medium"},
                                                        "include": ["reasoning.encrypted_content"]}),
    ("responses_history_tool", "POST", "/v1/responses", AUTH, {"model": M, "input": [
        {"role": "user", "content": CALL},
        {"type": "function_call", "call_id": "call_abc123", "name": "get_weather", "arguments": "{\"city\":\"北京\"}"},
        {"type": "function_call_output", "call_id": "call_abc123", "output": "晴"},
        {"role": "user", "content": "总结"}]}),
    ("responses_stream", "POST", "/v1/responses", AUTH, {"model": M, "input": "流式讲个故事", "stream": True}),
    ("responses_stream_tools", "POST", "/v1/responses", AUTH, {"model": M, "input": CALL, "stream": True,
                                                               "tools": [dict(type="function", name="get_weather", description="查询天气", parameters=SCHEMA)]}),
    ("responses_missing_input", "POST", "/v1/responses", AUTH, {"model": M}),
    ("gemini_generate", "POST", f"/v1beta/models/{M}:generateContent?key={KEY_A}", {"Content-Type": "application/json"}, ge("你好")),
    ("gemini_generate_sys", "POST", f"/v1beta/models/{M}:generateContent", dict(AUTH), ge("介绍自己", systemInstruction={"parts": [{"text": "简洁回答"}]},
        generationConfig={"temperature": 0.2, "maxOutputTokens": 64, "topK": 5, "topP": 0.8, "stopSequences": ["。"]},
        safetySettings=[{"category": "HARM_CATEGORY_HARASSMENT", "threshold": "BLOCK_NONE"}])),
    ("gemini_tools", "POST", f"/v1beta/models/{M}:generateContent", dict(AUTH), ge(CALL, tools=[GE_TOOL])),
    ("gemini_stream", "POST", f"/v1beta/models/{M}:streamGenerateContent?alt=sse&key={KEY_A}", {"Content-Type": "application/json"}, ge("讲个故事")),
    ("gemini_stream_tools", "POST", f"/v1beta/models/{M}:streamGenerateContent?alt=sse", dict(AUTH), ge(CALL, tools=[GE_TOOL])),
    ("gemini_stream_think", "POST", f"/v1beta/models/{M}:streamGenerateContent?alt=sse", dict(AUTH), ge("THINK 想一下")),
    ("gemini_v1", "POST", f"/v1/models/{M}:generateContent", dict(AUTH), ge("v1 版本")),
    ("gemini_v1alpha_prefix", "POST", f"/gemini/v1alpha/models/{M}:streamGenerateContent?alt=sse", dict(AUTH), ge("前缀路径")),
    ("gemini_model_prefix", "POST", f"/v1beta/models/models/{M}:generateContent", dict(AUTH), ge("带 models/ 前缀")),
    ("gemini_bad_version", "POST", "/v2/models/x:generateContent", dict(AUTH), ge("x")),
    ("gemini_bad_action", "POST", f"/v1beta/models/{M}:embedContent", dict(AUTH), ge("x")),
    ("gemini_search_model", "POST", f"/v1beta/models/{M}-search:generateContent", dict(AUTH), ge("联网")),
    ("gemini_stream_no_alt", "POST", f"/v1beta/models/{M}:streamGenerateContent", dict(AUTH), ge("没有 alt 参数")),
    ("models_openai", "GET", "/v1/models", AUTH, None),
    ("models_aistudio", "GET", "/aistudio/models", AUTH, None),
    ("models_claude", "GET", "/claude/v1/models", AUTH, None),
    ("models_anthropic_header", "GET", "/v1/models", dict(AUTH, **{"anthropic-version": "2023-06-01"}), None),
    ("models_gemini_native", "GET", f"/v1beta/models?key={KEY_A}", {"Content-Type": "application/json"}, None),
    ("models_gemini_header", "GET", "/v1/models", {"x-goog-api-key": KEY_A}, None),
    ("embeddings_list", "POST", "/v1/embeddings", AUTH, {"model": "text-embedding-004", "input": ["你好", "世界"]}),
    ("embeddings_str_base64", "POST", "/v1/embeddings", AUTH, {"model": "text-embedding-004", "input": "你好", "encoding_format": "base64"}),
    ("embeddings_empty", "POST", "/v1/embeddings", AUTH, {"model": "text-embedding-004", "input": []}),
    ("noauth", "POST", "/v1/chat/completions", {"Content-Type": "application/json"}, oa([{"role": "user", "content": "x"}])),
    ("wrongpw", "POST", "/v1/chat/completions", {"Content-Type": "application/json", "Authorization": "Bearer nope"}, oa([{"role": "user", "content": "x"}])),
    ("x_api_key_auth", "POST", "/v1/chat/completions", {"Content-Type": "application/json", "x-api-key": PW}, oa([{"role": "user", "content": "x 用 x-api-key"}])),
    ("openai_array_body", "POST", "/v1/chat/completions", AUTH, "[1, 2]"),
    ("openai_scalar_body", "POST", "/v1/chat/completions", AUTH, "123"),
    ("openai_null_body", "POST", "/v1/chat/completions", AUTH, "null"),
    ("openai_string_body", "POST", "/v1/chat/completions", AUTH, '"abc"'),
    ("openai_bad_json_multiline", "POST", "/v1/chat/completions", AUTH, "{\n  \"model\": \"gemini-2.5-flash\",\n  \"messages\": [\"oops\"\n}"),
    ("openai_truncated_json", "POST", "/v1/chat/completions", AUTH, "{\"model\": \"gemini-2.5-flash\", \"messages\": ["),
    ("openai_empty_body", "POST", "/v1/chat/completions", AUTH, ""),
    ("claude_array_body", "POST", "/v1/messages", AUTH, "[1]"),
    ("claude_scalar_body", "POST", "/v1/messages", AUTH, "7"),
    ("claude_string_body", "POST", "/v1/messages", AUTH, '"x"'),
    ("responses_array_body", "POST", "/v1/responses", AUTH, "[]"),
    ("responses_scalar_body", "POST", "/v1/responses", AUTH, "3"),
    ("embeddings_array_body", "POST", "/v1/embeddings", AUTH, "[]"),
    ("gemini_generate_array_body", "POST", f"/v1beta/models/{M}:generateContent", dict(AUTH), "[]"),
    ("gemini_generate_scalar_body", "POST", f"/v1beta/models/{M}:generateContent", dict(AUTH), "5"),
    ("claude_null_body", "POST", "/v1/messages", AUTH, "null"),
    ("claude_empty_body", "POST", "/v1/messages", AUTH, ""),
    ("responses_null_body", "POST", "/v1/responses", AUTH, "null"),
    ("embeddings_null_body", "POST", "/v1/embeddings", AUTH, "null"),
    ("embeddings_string_body", "POST", "/v1/embeddings", AUTH, '"x"'),
    ("gemini_generate_null_body", "POST", f"/v1beta/models/{M}:generateContent", dict(AUTH), "null"),
    ("openai_truncated_string", "POST", "/v1/chat/completions", AUTH, "{\"model\": \"abc"),
    ("openai_truncated_after_comma", "POST", "/v1/chat/completions", AUTH, "{\"model\": \"x\","),
    ("openai_truncated_colon", "POST", "/v1/chat/completions", AUTH, "{\"model\":"),
    ("openai_truncated_bare_brace", "POST", "/v1/chat/completions", AUTH, "{"),
    ("openai_truncated_bare_bracket", "POST", "/v1/chat/completions", AUTH, "["),
    ("openai_control_char", "POST", "/v1/chat/completions", AUTH, "{\"model\": \"a\nb\"}"),
    ("openai_bad_escape", "POST", "/v1/chat/completions", AUTH, "{\"model\": \"a\\q\"}"),
    ("openai_extra_data", "POST", "/v1/chat/completions", AUTH, "{} {}"),
    ("openai_whitespace_body", "POST", "/v1/chat/completions", AUTH, "   "),
    # 缓存命中：与非流式用例内容完全相同的流式请求（缓存键不含 stream）。
    ("openai_stream_cache_hit", "POST", "/v1/chat/completions", AUTH, oa([{"role": "user", "content": "你好"}], stream=True)),
    ("claude_stream_thinking_enabled", "POST", "/v1/messages", AUTH, cl([{"role": "user", "content": "THINK 流式想一下"}], stream=True, thinking={"type": "enabled", "budget_tokens": 2048})),
    ("health", "GET", "/health", {}, None),
    ("dashboard_index", "GET", "/", {}, None),
    ("unknown_path", "GET", "/nope", AUTH, None),
    ("wrong_method", "GET", "/v1/chat/completions", AUTH, None),
]

ID_RES = [(re.compile(p), r) for p, r in [
    (r"chatcmpl-[A-Za-z0-9]+", "chatcmpl-X"), (r"toolu_[A-Za-z0-9]{8,}", "toolu_X"), (r"call_[a-z0-9]{24}\b", "call_X"),
    (r"fc_[A-Za-z0-9]{24}\b", "fc_X"), (r"rs_[A-Za-z0-9]{30}\b", "rs_X"), (r"msg_01[A-Za-z0-9]{24}\b", "msg_X"),
    (r"msg_[A-Za-z0-9]{28}\b", "msg_X"), (r"resp_[A-Za-z0-9]{30}\b", "resp_X"), (r"evt_[A-Za-z0-9]{24}\b", "evt_X"),
    (r"AIzaSy[A-Za-z0-9_-]{33}", "<api-key>"),
    (r"\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z\b", "<time>"),
    (r'"responseId": "[A-Za-z0-9]{8,}"', '"responseId": "<id>"'),
    (r"google-genai-sdk/[\d.]+ gl-python/[\d.]+", "<ua>"),
]]
VOLATILE = {"created", "created_at", "system_fingerprint", "expires_in"}
UA_RE = re.compile(r"google-genai-sdk/[\d.]+ gl-python/[\d.]+")


VOLATILE_KEYS = {"responseId"}


def norm(o):
    if isinstance(o, dict):
        return {k: (0 if k in VOLATILE and isinstance(v, (int, float)) else ("<id>" if k in VOLATILE_KEYS and isinstance(v, str) else norm(v)))
                for k, v in sorted(o.items())}
    if isinstance(o, list):
        return [norm(v) for v in o]
    if isinstance(o, str):
        if o in VOLATILE:
            return "<fp>"
        for rx, rep in ID_RES:
            o = rx.sub(rep, o)
        return o
    return o


def sse_frames(raw):
    out = []
    for frame in raw.split("\n\n"):
        if not frame.strip():
            continue
        event, data = None, []
        for line in frame.split("\n"):
            if line.startswith("event:"):
                event = line[6:].strip()
            elif line.startswith("data:"):
                data.append(line[5:].lstrip())
        if not data:
            continue
        blob = "\n".join(data)
        out.append({"event": event, "data": "[DONE]" if blob.strip() == "[DONE]" else norm(json.loads(blob))})
    return out


def request(port, method, path, headers, body):
    c = http.client.HTTPConnection("127.0.0.1", port, timeout=120)
    payload = json.dumps(body, ensure_ascii=False).encode() if isinstance(body, (dict, list)) else (
        body.encode() if isinstance(body, str) else None)
    c.request(method, path, body=payload, headers=headers)
    r = c.getresponse()
    raw = r.read()
    c.close()
    return r.status, r.getheader("Content-Type") or "", raw


def describe(status, ctype, raw):
    kind = ctype.split(";")[0].strip().lower()
    if kind == "application/json":
        try:
            return status, kind, norm(json.loads(raw))
        except ValueError:
            return status, kind, {"_unparsable": raw.decode("utf-8", "replace")[:300]}
    if kind == "text/event-stream":
        return status, kind, sse_frames(raw.decode("utf-8", "replace"))
    if kind == "text/html":
        return status, kind, {"html": True, "app_div": b'<div id="app">' in raw, "bytes": len(raw)}
    text = raw.decode("utf-8", "replace")
    return status, kind, text[:400]


def upstream_since(idx):
    c = http.client.HTTPConnection("127.0.0.1", UP_PORT, timeout=10)
    c.request("GET", f"/__log?since={idx}")
    r = c.getresponse()
    data = json.loads(r.read())
    c.close()
    items = []
    for it in data["items"]:
        # 头名大小写不敏感（HTTP/2 传输时一律小写）；UA 里的 Python 补丁版本取决于运行环境。
        h = {k.lower(): UA_RE.sub("google-genai-sdk/<ver> gl-python/<ver>", norm(v)) for k, v in it["headers"].items()}
        items.append({"method": it["method"], "path": it["path"], "headers": h, "body": norm(it["body"])})
    return items, data["next"]


def wait_health(port, proc, name):
    for _ in range(150):
        if proc.poll() is not None:
            raise SystemExit(f"{name} exited early: {proc.returncode}")
        try:
            s, _, raw = request(port, "GET", "/health", {}, None)
            if s == 200:
                return
        except OSError:
            time.sleep(0.4)
    raise SystemExit(f"{name} not healthy")


def show_diff(a, b):
    sa = json.dumps(a, ensure_ascii=False, indent=1, sort_keys=True).splitlines()
    sb = json.dumps(b, ensure_ascii=False, indent=1, sort_keys=True).splitlines()
    lines = [l for l in difflib.unified_diff(sa, sb, "python", "go", lineterm="", n=1)]
    return "\n".join(lines[:60]) + (f"\n… ({len(lines)} diff lines)" if len(lines) > 60 else "")


def main():
    only = sys.argv[1:]
    fu.start(UP_PORT)
    if not os.path.exists(GO_BIN):
        raise SystemExit(f"找不到 Go 二进制 {GO_BIN}，请先在 lajdnsma-go 目录执行 make build（或设置 GO_BIN）")
    go_env = dict(ENV, GEMINI_BASE_URL=f"http://127.0.0.1:{UP_PORT}", EMBEDDING_BASE_URL=f"http://127.0.0.1:{UP_PORT}")
    py = subprocess.Popen([PYTHON, os.path.join(HERE, "run_python.py"), str(PY_PORT)], cwd=REPO, env=ENV,
                          stdout=open(os.path.join(OUT, "python.log"), "w"), stderr=subprocess.STDOUT)
    go = subprocess.Popen([GO_BIN, "-port", str(GO_PORT)], cwd=GO_DIR, env=go_env,
                          stdout=open(os.path.join(OUT, "go.log"), "w"), stderr=subprocess.STDOUT)
    print(f"日志与报告目录：{OUT}")
    report, n_ok, n_diff = [], 0, 0
    try:
        wait_health(PY_PORT, py, "python")
        wait_health(GO_PORT, go, "go")
        _, idx = upstream_since(0)
        for name, method, path, headers, body in CASES:
            if only and name not in only:
                continue
            res, ups = {}, {}
            for impl, port in (("python", PY_PORT), ("go", GO_PORT)):
                st, ct, raw = request(port, method, path, headers, body)
                res[impl] = describe(st, ct, raw)
                items, idx = upstream_since(idx)
                ups[impl] = items
            same_resp = res["python"] == res["go"]
            same_up = ups["python"] == ups["go"]
            ok = same_resp and same_up
            n_ok += ok
            n_diff += not ok
            line = f"{'OK  ' if ok else 'DIFF'} {name}: py={res['python'][0]} {res['python'][1]} go={res['go'][0]} {res['go'][1]} upstream py={len(ups['python'])} go={len(ups['go'])}"
            print(line, flush=True)
            entry = {"name": name, "ok": ok, "python": res["python"], "go": res["go"], "upstream_python": ups["python"], "upstream_go": ups["go"]}
            report.append(entry)
            if not same_resp:
                print(show_diff(res["python"], res["go"]))
            if not same_up:
                print("  -- upstream request diff --")
                print(show_diff(ups["python"], ups["go"]))
        json.dump(report, open(os.path.join(OUT, "report.json"), "w"), ensure_ascii=False, indent=1)
    finally:
        for p in (py, go):
            p.terminate()
        for p in (py, go):
            try:
                p.wait(15)
            except subprocess.TimeoutExpired:
                p.kill()
    print(f"\nSUMMARY: {n_ok} identical, {n_diff} different")


if __name__ == "__main__":
    main()
