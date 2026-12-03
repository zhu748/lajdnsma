import json
from pathlib import Path
from types import SimpleNamespace

import pytest


def test_protocol_label_from_path_covers_all_protocols():
    from app.utils.request_params import protocol_label_from_path

    assert protocol_label_from_path("/v1/chat/completions") == "Chat"
    assert protocol_label_from_path("/v1/responses") == "Responses"
    assert protocol_label_from_path("/v1/messages") == "Claude"
    assert protocol_label_from_path("/v1beta/models/gemini-2.5-pro:streamGenerateContent") == "Gemini"
    assert protocol_label_from_path("/v1/embeddings") == "Embedding"
    assert protocol_label_from_path("/custom", source_protocol="claude") == "Claude"


def test_extract_client_request_params_openai_chat_no_prompt_or_secret_leakage():
    from app.utils.request_params import extract_client_request_params

    secret_prompt = "TOP_SECRET_PROMPT Bearer sk-secret-12345 AIzaSySecretKey999"
    body = {
        "model": "gemini-2.5-pro-search",
        "stream": True,
        "reasoning_effort": "high",
        "max_completion_tokens": 4096,
        "temperature": 0.65,
        "top_p": 0.9,
        "seed": 42,
        "stop": ["END", "STOP"],
        "response_format": {"type": "json_object"},
        "tools": [{"type": "function", "function": {"name": "search_docs"}}],
        "tool_choice": "auto",
        "parallel_tool_calls": False,
        "messages": [
            {"role": "system", "content": secret_prompt},
            {
                "role": "user",
                "content": [
                    {"type": "text", "text": secret_prompt},
                    {"type": "image_url", "image_url": {"url": "data:image/png;base64,AAA"}},
                ],
            },
        ],
    }

    params = extract_client_request_params(body, "/v1/chat/completions")
    serialized = json.dumps(params, ensure_ascii=False)

    assert params["protocol"] == "Chat"
    assert params["stream_requested"] is True
    assert params["search_enabled"] is True
    assert params["message_count"] == 2
    assert params["has_system_prompt"] is True
    assert params["image_count"] == 1
    assert params["requested_max_output_tokens"] == 4096
    assert params["temperature"] == 0.65
    assert params["top_p"] == 0.9
    assert params["seed"] == 42
    assert params["stop_count"] == 2
    assert params["response_format"] == "json_object"
    assert params["tools_count"] == 1
    assert params["tool_choice"] == "auto"
    assert params["parallel_tool_calls"] is False
    assert params["requested_thinking"]["level"] == "high"
    assert params["requested_thinking"]["raw_field"] == "reasoning_effort"
    assert "TOP_SECRET_PROMPT" not in serialized
    assert "sk-secret-12345" not in serialized
    assert "AIzaSySecretKey999" not in serialized


def test_extract_client_request_params_responses_claude_gemini_and_embedding():
    from app.utils.request_params import extract_client_request_params

    resp_params = extract_client_request_params(
        {
            "model": "gemini-2.5-flash",
            "instructions": "You are helpful.",
            "input": [
                {"role": "user", "content": [{"type": "input_text", "text": "hello"}]},
            ],
            "reasoning": {"effort": "medium"},
            "max_output_tokens": 2048,
        },
        "/v1/responses",
    )
    assert resp_params["protocol"] == "Responses"
    assert resp_params["has_system_prompt"] is True
    assert resp_params["message_count"] == 1
    assert resp_params["requested_max_output_tokens"] == 2048
    assert resp_params["requested_thinking"]["level"] == "medium"

    claude_params = extract_client_request_params(
        {
            "model": "gemini-2.5-pro",
            "system": "System instructions",
            "messages": [{"role": "user", "content": "hi"}],
            "max_tokens": 16384,
            "thinking": {"type": "enabled", "budget_tokens": 8192},
        },
        "/v1/messages",
    )
    assert claude_params["protocol"] == "Claude"
    assert claude_params["has_system_prompt"] is True
    assert claude_params["message_count"] == 1
    assert claude_params["requested_max_output_tokens"] == 16384
    assert claude_params["requested_thinking"]["budget"] == 8192
    assert claude_params["requested_thinking"]["enabled"] is True

    gemini_params = extract_client_request_params(
        {
            "systemInstruction": {"parts": [{"text": "sys"}]},
            "contents": [
                {"role": "user", "parts": [{"text": "look"}, {"inlineData": {"mimeType": "image/jpeg", "data": "AA"}}]}
            ],
            "generationConfig": {
                "maxOutputTokens": 4096,
                "temperature": 0.4,
                "thinkingConfig": {"thinkingBudget": 1024, "includeThoughts": True},
            },
            "tools": [{"googleSearch": {}}],
        },
        "/v1beta/models/gemini-2.5-pro:streamGenerateContent",
    )
    assert gemini_params["protocol"] == "Gemini"
    assert gemini_params["api_version"] == "v1beta"
    assert gemini_params["stream_requested"] is True
    assert gemini_params["has_system_prompt"] is True
    assert gemini_params["message_count"] == 1
    assert gemini_params["image_count"] == 1
    assert gemini_params["search_enabled"] is True
    assert gemini_params["requested_max_output_tokens"] == 4096
    assert gemini_params["requested_thinking"]["budget"] == 1024
    assert gemini_params["requested_thinking"]["include_thoughts"] is True

    emb_params = extract_client_request_params(
        {"model": "text-embedding-004", "input": ["a", "b", "c"], "encoding_format": "float"},
        "/v1/embeddings",
    )
    assert emb_params["protocol"] == "Embedding"
    assert emb_params["message_count"] == 3
    assert emb_params["response_format"] == "float"


def test_upstream_param_extractors_and_thinking_labels():
    from app.utils.request_params import (
        extract_gemini_upstream_params,
        extract_openai_direct_upstream_params,
        extract_request_object_params,
        extract_vertex_upstream_params,
        format_thinking_label,
        merge_request_params,
    )

    gemini_eff = extract_gemini_upstream_params(
        {
            "generationConfig": {
                "maxOutputTokens": 8192,
                "temperature": 0.5,
                "topP": 0.85,
                "thinkingConfig": {"thinkingLevel": "high", "includeThoughts": True},
            },
            "tools": [{"google_search": {}}, {"function_declarations": [{"name": "get_weather"}]}],
        },
        model="gemini-3-pro-preview",
        api_version="v1alpha",
        thinking_source="全局最高档",
        prefill_fixed=True,
    )
    merged = merge_request_params(
        {"protocol": "Chat", "requested_thinking": {"level": "low", "raw_field": "reasoning_effort"}},
        gemini_eff,
    )
    assert merged["api_version"] == "v1alpha"
    assert merged["max_output_tokens"] == 8192
    assert merged["tools_count"] == 1
    assert merged["search_enabled"] is True
    assert merged["prefill_fixed"] is True
    assert merged["thinking_label"] == "等级 high"
    assert merged["effective_thinking"]["source"] == "全局最高档"

    vertex_eff = extract_vertex_upstream_params(
        {
            "max_output_tokens": 2048,
            "temperature": 0.3,
            "thinking_config": {"thinking_budget": 0, "include_thoughts": False},
        },
        thinking_source="总闸关闭",
    )
    assert vertex_eff["max_output_tokens"] == 2048
    assert format_thinking_label(vertex_eff["effective_thinking"]) == "关闭 (0)"

    openai_eff = extract_openai_direct_upstream_params(
        {
            "max_tokens": 1024,
            "temperature": 0.2,
            "reasoning_effort": "minimal",
            "response_format": {"type": "json_schema"},
        }
    )
    assert openai_eff["max_output_tokens"] == 1024
    assert openai_eff["response_format"] == "json_schema"
    assert format_thinking_label(openai_eff["effective_thinking"]) == "等级 minimal"

    req_obj = SimpleNamespace(
        model="gemini-2.5-flash",
        stream=True,
        max_tokens=4096,
        max_completion_tokens=None,
        temperature=0.7,
        top_p=0.95,
        top_k=40,
        presence_penalty=None,
        frequency_penalty=None,
        n=1,
        seed=99,
        stop=["DONE"],
        response_format="json_object",
        tools=[{"type": "function"}],
        tool_choice="required",
        parallel_tool_calls=False,
        reasoning_effort="medium",
        thinking_budget=None,
        enable_thinking=True,
        expose_reasoning=True,
    )
    obj_params = extract_request_object_params(req_obj)
    assert obj_params["requested_max_output_tokens"] == 4096
    assert obj_params["tool_choice"] == "required"
    assert obj_params["parallel_tool_calls"] is False
    assert obj_params["requested_thinking"]["level"] == "medium"


def test_request_report_records_params_attempts_snapshot_and_log_output():
    from app.utils.logging import log_manager
    from app.utils.request_params import extract_client_request_params
    from app.utils.request_reporting import RequestReport

    scope = {"type": "http", "method": "POST", "path": "/v1/messages", "query_string": b""}
    report = RequestReport(scope)
    report.backend = "AI Studio"
    report.source = "上游"
    report.model = "gemini-2.5-pro"
    report.requested_model = "claude-3-7-sonnet"
    report.record_params(
        extract_client_request_params(
            {
                "model": "gemini-2.5-pro",
                "max_tokens": 8192,
                "thinking": {"type": "enabled", "budget_tokens": 4096},
                "messages": [{"role": "user", "content": "ping"}],
            },
            "/v1/messages",
        )
    )
    att = report.begin_attempt("AI Studio", "gemini-2.5-pro", "AIzaSySecretDemo1234", False)
    report.record_params(
        {
            "max_output_tokens": 16384,
            "effective_thinking": {"budget": 24576, "mode": "budget", "enabled": True, "source": "全局最高档"},
            "search_enabled": True,
            "prefill_fixed": True,
            "cache_key_prefix": "ab12cd34",
        },
        attempt=att,
    )
    report.status = 200
    report.complete = True
    report.finished_reason = "stop"
    report.observe_attempt(
        att,
        {
            "candidates": [{"finishReason": "STOP", "content": {"parts": [{"text": "pong"}]}}],
            "usageMetadata": {
                "promptTokenCount": 120,
                "candidatesTokenCount": 300,
                "thoughtsTokenCount": 90,
                "totalTokenCount": 510,
            },
        },
    )
    report.observe(
        {
            "choices": [{"finish_reason": "stop", "message": {"role": "assistant", "content": "pong"}}],
            "usage": {"prompt_tokens": 120, "completion_tokens": 300, "total_tokens": 510},
        }
    )
    report.end_attempt(att)

    before_count = len(log_manager.get_recent_logs(200))
    report.emit()

    snap = report.snapshot()
    assert snap["protocol"] == "Claude"
    assert snap["params"]["thinking_label"] == "预算 24,576"
    assert snap["params"]["max_output_tokens"] == 16384
    assert snap["params"]["requested_max_output_tokens"] == 8192
    assert snap["params"]["effective_thinking"]["source"] == "全局最高档"
    assert snap["params"]["cache_key_prefix"] == "ab12cd34"
    assert snap["attempts"][0]["params"]["thinking_label"] == "预算 24,576"
    assert snap["attempts"][0]["params"]["thinking_source"] == "全局最高档"
    assert snap["attempts"][0]["params"]["max_output_tokens"] == 16384

    recent = log_manager.get_recent_logs(200)
    assert len(recent) >= before_count
    entry = next(item for item in reversed(recent) if item.get("request_id") == report.request_id)
    assert "输入 120 token" in entry["message"]
    assert "思考 90 token" in entry["message"]
    assert "思考强度 预算 24,576（全局最高档）" in entry["message"]
    assert "最大输出 16384" in entry["message"]
    assert entry["protocol"] == "Claude"
    assert entry["thinking_label"] == "预算 24,576"
    assert entry["max_output_tokens"] == 16384
    assert "AIzaSySecretDemo1234" not in entry["message"]


@pytest.mark.asyncio
async def test_middleware_extracts_client_request_params_safely():
    from app.utils.request_registry import request_registry
    from app.utils.request_reporting import RequestReportingMiddleware

    before_ids = {r["request_id"] for r in request_registry.snapshot()["requests"]}

    async def fake_app(scope, receive, send):
        while True:
            msg = await receive()
            if not msg.get("more_body"):
                break
        await send({"type": "http.response.start", "status": 200, "headers": [(b"content-type", b"application/json")]})
        await send({"type": "http.response.body", "body": b'{"id":"ok"}', "more_body": False})

    middleware = RequestReportingMiddleware(fake_app)

    payload = json.dumps(
        {
            "model": "gemini-2.5-pro",
            "reasoning_effort": "high",
            "max_tokens": 2048,
            "messages": [{"role": "user", "content": "MY_PRIVATE_TEXT_SHOULD_NOT_APPEAR"}],
        }
    ).encode("utf-8")

    chunks = [
        {"type": "http.request", "body": payload[:25], "more_body": True},
        {"type": "http.request", "body": payload[25:], "more_body": False},
    ]

    async def fake_receive():
        return chunks.pop(0)

    async def fake_send(_msg):
        return None

    scope = {"type": "http", "method": "POST", "path": "/v1/chat/completions", "query_string": b""}
    await middleware(scope, fake_receive, fake_send)

    new_reqs = [r for r in request_registry.snapshot()["requests"] if r["request_id"] not in before_ids]
    assert len(new_reqs) == 1
    snap = new_reqs[0]
    assert snap["params"]["protocol"] == "Chat"
    assert snap["params"]["thinking_label"] == "等级 high"
    assert snap["params"]["max_output_tokens"] == 2048
    assert "MY_PRIVATE_TEXT_SHOULD_NOT_APPEAR" not in json.dumps(snap["params"])


def test_debug_capture_includes_request_params_in_meta_json_and_txt(tmp_path: Path, monkeypatch):
    import app.utils.debug_capture as dc
    from app.utils.request_reporting import RequestReport

    tmp_store = dc.DebugCaptureStore()
    monkeypatch.setattr(dc, "get_capture_dir", lambda: tmp_path)
    monkeypatch.setattr(dc, "debug_capture_store", tmp_store)

    scope = {"type": "http", "method": "POST", "path": "/v1/chat/completions", "query_string": b""}
    report = RequestReport(scope)
    report.backend = "Vertex AI"
    report.source = "上游"
    report.model = "gemini-2.5-pro"
    report.status = 200
    report.complete = True
    report.finished_reason = "length"
    report.record_params(
        {
            "protocol": "Chat",
            "requested_max_output_tokens": 4096,
            "max_output_tokens": 4096,
            "effective_thinking": {"level": "high", "mode": "level", "enabled": True, "source": "模型指定覆盖"},
            "temperature": 0.5,
            "tools_count": 2,
            "search_enabled": True,
        }
    )

    cap = dc.RequestDebugCapture(request_id=report.request_id, scope=scope)
    cap.append_client_request_bytes(b'{"messages":[{"role":"user","content":"SECRET_PROMPT"}]}')
    cap.set_client_response_start(200, [(b"content-type", b"application/json")], "application/json")
    cap.append_client_response_bytes(b'{"choices":[{"finish_reason":"length","message":{"content":"SECRET_REPLY"}}]}')
    saved = cap.finalize_and_save(report_snapshot=report.snapshot())
    assert saved is True

    listing = tmp_store.list_metadata()
    assert len(listing["records"]) == 1
    meta = listing["records"][0]
    assert meta["thinking_label"] == "等级 high"
    assert meta["max_output_tokens"] == 4096
    assert meta["search_enabled"] is True
    assert "SECRET_PROMPT" not in json.dumps(meta)
    assert "SECRET_REPLY" not in json.dumps(meta)

    record_file = tmp_store.get_record_file(report.request_id)
    assert record_file is not None
    json_path, _ = record_file
    document = json.loads(json_path.read_text(encoding="utf-8"))
    assert document["summary"]["thinking_label"] == "等级 high"
    assert document["summary"]["max_output_tokens"] == 4096
    assert document["summary"]["search_enabled"] is True
    assert document["summary"]["request_params"]["tools_count"] == 2

    txt = dc.format_record_as_txt(json_path)
    assert "生成参数:" in txt
    assert "思考=等级 high (模型指定覆盖)" in txt
    assert "最大输出=4096" in txt
    assert "工具声明=2" in txt
    assert "联网搜索=开" in txt


def test_thinking_override_with_source_and_determine_source(monkeypatch):
    from app.config import settings
    from app.utils.thinking import determine_thinking_source, resolve_thinking_override_with_source

    monkeypatch.setattr(settings, "ENABLE_THINKING", False, raising=False)
    assert resolve_thinking_override_with_source("gemini-2.5-pro") == (None, "总闸关闭")
    assert determine_thinking_source("gemini-2.5-pro", None) == "总闸关闭"

    monkeypatch.setattr(settings, "ENABLE_THINKING", True, raising=False)
    monkeypatch.setattr(settings, "MAX_THINKING", False, raising=False)
    monkeypatch.setattr(settings, "MAX_THINKING_MODEL_LEVELS", {"gemini-2.5-pro": "high"}, raising=False)
    cfg, src = resolve_thinking_override_with_source("gemini-2.5-pro")
    assert src == "模型指定覆盖"
    assert cfg and determine_thinking_source("gemini-2.5-pro", cfg) == "模型指定覆盖"

    monkeypatch.setattr(settings, "MAX_THINKING_MODEL_LEVELS", {}, raising=False)
    assert determine_thinking_source("gemini-2.5-pro", {"thinkingLevel": "low"}, sanitized_budget=True) == "等级防呆换算"
    assert determine_thinking_source("gemini-2.5-pro", {"thinkingBudget": 1024}, suffix_policy=True) == "后缀策略"
    assert determine_thinking_source("gemini-2.5-pro", {"thinkingBudget": 1024}) == "请求透传"
    assert determine_thinking_source("gemini-2.5-pro", None) == "模型默认"
