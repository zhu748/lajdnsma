#!/usr/bin/env python3
# 生成 python_reference.json：用真实的 Python 实现产出 Go 测试的参考输出（数字 / 标识符已固定）。
# 用法：cd <lajdnsma-go> && python3 internal/protocol/openai/testdata/gen_reference.py
# 说明：OUT 指向本目录的 python_reference.json；需要同机可导入的 fastapi 与 pydantic。
"""Generate the Python reference matrix for internal/protocol/openai/openai_test.go.

Run from anywhere:  python3 /tmp/protogen/gen3.py
Writes testdata/python_reference.json next to this project's openai package.
It loads the REAL app/utils modules by path (stubbing only app.utils.logging and
app.utils.__init__) so the expected values are produced by the actual Python code.
"""
import asyncio
import importlib.util
import json
import sys
import traceback
import types
from pathlib import Path

ROOT = Path(__file__).resolve().parents[5] / "lajdnsma"  # Python 源码目录
OUT = Path(__file__).resolve().with_name("python_reference.json")

sys.path.insert(0, str(ROOT))
fake_app = types.ModuleType("app"); fake_app.__path__ = [str(ROOT / "app")]
fake_utils = types.ModuleType("app.utils"); fake_utils.__path__ = [str(ROOT / "app/utils")]
sys.modules["app"] = fake_app; sys.modules["app.utils"] = fake_utils


def load(name, rel):
    sp = importlib.util.spec_from_file_location(name, ROOT / rel)
    mod = importlib.util.module_from_spec(sp); sys.modules[name] = mod; sp.loader.exec_module(mod)
    return mod


load("app.utils.sse", "app/utils/sse.py")
stealth = load("app.utils.stealth", "app/utils/stealth.py")
stealth.gen_openai_chunk_id = lambda: "chatcmpl-FIXEDCHUNK"
stealth.gen_openai_tool_call_id = lambda name=None: "call_FIXED"
stealth.gen_openai_response_id = lambda: "resp_FIXED"
stealth.gen_openai_message_id = lambda: "msg_FIXED"
stealth.gen_anthropic_message_id = lambda: "msg_FIXED"
stealth.gen_anthropic_tool_use_id = lambda: "toolu_FIXED"
stealth.gen_responses_function_call_id = lambda: "fc_FIXED"
stealth.gen_responses_reasoning_id = lambda: "rs_FIXED"
stealth.gen_gemini_response_id = lambda: "resp_FIXEDG"
log_calls = []
fake_logging = types.ModuleType("app.utils.logging")
fake_logging.record_response_usage = lambda usage: None
fake_logging.log = lambda level, message, extra=None, **kw: log_calls.append([level, message, extra])
sys.modules["app.utils.logging"] = fake_logging
stat_calls = []
async def _update_stats(stats, endpoint=None, model=None, token=None):
    stat_calls.append([endpoint, model, token])
fake_utils.update_api_call_stats = _update_stats
resp = load("app.utils.response", "app/utils/response.py")
g = load("app.services.gemini_response", "app/services/gemini_response.py")
pc = load("app.utils.protocol_common", "app/utils/protocol_common.py")
td = load("app.utils.tool_deltas", "app/utils/tool_deltas.py")
pn = load("app.utils.protocol_nonstream", "app/utils/protocol_nonstream.py")
pv = load("app.utils.protocol_validation", "app/utils/protocol_validation.py")
errors = load("app.utils.errors", "app/utils/errors.py")
grp = load("app.utils.gemini_response_processing", "app/utils/gemini_response_processing.py")
pc._now_ts = lambda: 1700000000
pn._now_ts = lambda: 1700000000
resp.time = types.SimpleNamespace(time=lambda: 1700000000)

# wire shape through the FastAPI response_model (what the HTTP client actually receives)
from fastapi import FastAPI
from fastapi.testclient import TestClient
from app.models.schemas import ChatCompletionResponse
app = FastAPI()
PAYLOAD = {}
@app.post("/c", response_model=ChatCompletionResponse)
def _c():
    return PAYLOAD
client = TestClient(app)

out = {}

fixtures = {
    "text_only": {"candidates": [{"content": {"parts": [{"text": "Hello <b>世界</b>"}], "role": "model"}, "finishReason": "STOP"}], "usageMetadata": {"promptTokenCount": 5, "candidatesTokenCount": 2, "totalTokenCount": 7}},
    "text_thoughts": {"candidates": [{"content": {"parts": [{"thought": True, "text": "thinking..."}, {"text": "Answer"}], "role": "model"}, "finishReason": "STOP"}], "usageMetadata": {"promptTokenCount": 10, "candidatesTokenCount": 2, "thoughtsTokenCount": 3}},
    "function_call": {"candidates": [{"content": {"parts": [{"functionCall": {"name": "get_weather", "args": {"city": "北京"}}, "thoughtSignature": "sig=="}], "role": "model"}, "finishReason": "STOP"}], "usageMetadata": {"promptTokenCount": 5, "candidatesTokenCount": 1, "totalTokenCount": 6}},
    "function_call_id": {"candidates": [{"content": {"parts": [{"functionCall": {"id": "call_given", "name": "get_weather", "args": {"city": "Paris", "unit": "c"}}, "thought_signature": "sig2"}], "role": "model"}}]},
    "text_and_function": {"candidates": [{"content": {"parts": [{"text": "Calling tool"}, {"functionCall": {"name": "f", "args": {"a": [1, 2.5, None, True, "中文"]}}}], "role": "model"}, "finishReason": "STOP"}]},
    "empty_candidates": {"candidates": []},
    "no_usage": {"candidates": [{"content": {"parts": [{"text": "x"}], "role": "model"}}]},
    "max_tokens": {"candidates": [{"content": {"parts": [{"text": "cut"}], "role": "model"}, "finishReason": "MAX_TOKENS"}]},
    "tool_no_finish": {"candidates": [{"content": {"parts": [{"functionCall": {"name": "f", "args": {}}}], "role": "model"}}]},
    "weird_reason": {"candidates": [{"content": {"parts": [{"text": "y"}], "role": "model"}, "finishReason": "OTHER"}]},
    "safety_filter": {"candidates": [{"content": {"parts": [{"text": ""}], "role": "model"}, "finishReason": "SAFETY"}], "usageMetadata": {"promptTokenCount": 3}},
    "empty_text": {"candidates": [{"content": {"parts": [{"text": ""}], "role": "model"}, "finishReason": "STOP"}]},
}
ref = {}
for name, data in fixtures.items():
    rc = g.GeminiResponseWrapper(data); rc.set_model("gemini-2.5-pro")
    ns = resp.openAI_from_Gemini(rc, stream=False, created=1700000000)
    chunk = resp.openAI_from_Gemini(rc, stream=True, created=1700000000)
    st_chunk = resp.openAI_from_Gemini(rc, stream=True, include_reasoning=False, created=1700000000)
    chunk_off = resp.openAI_from_Gemini(rc, stream=True, created=1700000000, tool_index_offset=3, has_tool_calls=True)
    PAYLOAD.clear(); PAYLOAD.update(ns)
    wire = json.loads(client.post("/c").text)
    ref[name] = {"input": data, "nonstream_raw": ns, "nonstream_wire": wire, "stream_chunk": chunk,
                 "stream_chunk_no_reasoning": st_chunk, "stream_chunk_offset": chunk_off}
out["response_fixtures"] = ref

out["from_text"] = {
    "hi_stop_stream": resp.openAI_from_text(model="gpt-x", content="hi", finish_reason="stop", total_token_count=4, stream=True),
    "empty_stream": resp.openAI_from_text(model="gpt-x", content="", stream=True),
    "empty_nonstream": resp.openAI_from_text(model="gpt-x", content="", stream=False),
    "a_stop_nonstream": resp.openAI_from_text(model="gpt-x", content="a", finish_reason="stop", total_token_count=4, stream=False),
    "default_nonstream": resp.openAI_from_text(),
    "default_stream": resp.openAI_from_text(),
    "role_user": resp.openAI_from_text(model="m", content="x", role="user", stream=False),
}
out["normalize"] = [resp.normalize_finish_reason(x) for x in (None, "STOP", "stop", "Max_Tokens", "SAFETY", "other", 5)]
out["normalize_default"] = resp.normalize_finish_reason(None, default="stop")
out["gemini_from_text"] = {
    "empty": resp.gemini_from_text(""),
    "finish": resp.gemini_from_text("hi", finish_reason="STOP", total_token_count=3),
    "none_nonstream": resp.gemini_from_text(None, stream=False),
}

def rec(name, fn):
    try:
        out[name] = fn()
    except Exception as e:
        out[name] = {"__error__": type(e).__name__, "msg": str(e)}

def feed_all(feeds):
    n = td.ToolDeltaNormalizer()
    steps = []
    for f in feeds:
        try:
            steps.append(n.feed(f))
        except ValueError as e:
            steps.append({"__error__": "ValueError", "msg": str(e)})
            return steps
    try:
        steps.append(n.finish())
    except ValueError as e:
        steps.append({"__error__": "ValueError", "msg": str(e)})
    return steps

out["tool_deltas"] = {
    "name_first": {"feeds": [
        [{"index": 0, "id": "call_a", "type": "function", "function": {"name": "get_weather", "arguments": ""}}],
        [{"index": 0, "function": {"arguments": '{"city"'}}],
        [{"index": 0, "function": {"arguments": ': "Paris"}'}}],
    ]},
    "args_first": {"feeds": [
        [{"index": 0, "id": "call_b", "function": {"arguments": '{"a"'}}],
        [{"index": 0, "function": {"name": "f", "arguments": ': 1}'}}],
    ]},
    "args_only_no_id": {"feeds": [[{"index": 0, "function": {"arguments": "{}"}}]]},
    "no_index_no_id": {"feeds": [
        [{"function": {"name": "x", "arguments": "{}"}}],
        [{"id": "call_x"}],
    ]},
    "two_indices_out_of_order": {"feeds": [
        [{"index": 1, "id": "c1", "function": {"name": "b", "arguments": "{}"}}, {"index": 0, "id": "c0", "function": {"name": "a", "arguments": "{}"}}],
        [{"index": 0, "function": {"arguments": ""}}, {"index": 1, "function": {"arguments": ""}}],
    ]},
    "extra_content": {"feeds": [
        [{"index": 0, "id": "c", "type": "function", "extra_content": {"google": {"thought_signature": "sig"}}, "function": {"name": "f", "arguments": "{}"}}],
        [{"index": 0, "function": {"arguments": ""}, "extra_content": {"google": {"thought_signature": "sig2"}}}],
    ]},
    "name_split": {"feeds": [
        [{"index": 0, "id": "c", "function": {"name": "get_"}}],
        [{"index": 0, "function": {"name": "weather", "arguments": "{"}}],
    ]},
    "identity_changed": {"feeds": [[{"index": 0, "id": "a", "function": {"name": "f"}}], [{"index": 0, "id": "b", "function": {"name": "g", "arguments": "{}"}}]]},
    "name_changed_after_start": {"feeds": [[{"index": 0, "id": "a", "function": {"name": "f", "arguments": "{}"}}], [{"index": 0, "function": {"name": "g", "arguments": "{}"}}]]},
    "bad_index_negative": {"feeds": [[{"index": -1}]]},
    "bad_index_bool": {"feeds": [[{"index": True}]]},
    "bad_index_float": {"feeds": [[{"index": 1.5}]]},
    "bad_index_string": {"feeds": [[{"index": "0"}]]},
    "not_a_list": {"feeds": {"a": 1}},
    "not_a_dict": {"feeds": [["x"]]},
    "bad_function": {"feeds": [[{"function": "x"}]]},
    "bad_name": {"feeds": [[{"id": "a", "function": {"name": 5}}]]},
    "bad_args": {"feeds": [[{"id": "a", "function": {"name": "f", "arguments": 5}}]]},
    "bad_extra": {"feeds": [[{"id": "a", "extra_content": "x"}]]},
    "bad_google": {"feeds": [[{"id": "a", "extra_content": {"google": None}}]]},
    "finish_no_name": {"feeds": [[{"index": 0, "id": "a", "function": {"arguments": "{}"}}]]},
    "finish_no_id_no_args": {"feeds": [[{"index": 0, "function": {"name": "f"}}]]},
    "null_function": {"feeds": [[{"index": 0, "id": "a", "function": None, "extra_content": None}]]},
}
for _name, _case in out["tool_deltas"].items():
    _case["steps"] = feed_all(_case["feeds"])

out["usage"] = {
    "extract_in": [
        {"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8, "completion_tokens_details": {"reasoning_tokens": 2, "accepted_prediction_tokens": 0}},
        {"input_tokens": 5, "output_tokens": 3},
        {"prompt_tokens": 5, "total_tokens": 9},
        {"prompt_tokens": 5, "total_tokens": 3},
        {},
        {"completion_tokens": None, "output_tokens": 4},
        {"completion_tokens_details": {"reasoning_tokens": None}},
    ],
    "merge_in": [
        [{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7, "completion_tokens_details": {"reasoning_tokens": 1}}],
        [{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {}],
        [{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {"total_tokens": 7, "prompt_tokens": 5}],
        [{"input_tokens": 5, "output_tokens": 0, "total_tokens": 0}, {"output_tokens": 2}],
        [{"input_tokens": 5, "output_tokens": 2, "total_tokens": 7}, {"total_tokens": 9}],
        [{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {"total_tokens": 7}],
    ],
    "stop_reasons_in": ["tool_calls", "function_call", "length", "max_tokens", "max_output_tokens", "stop", "stop_sequence", "end_turn", "content_filter", "safety", "recitation", "refusal", "weird", None, 5, ""],
    "completion_status_in": ["length", "MAX_TOKENS", "max_output_tokens", "content_filter", "safety", "recitation", "stop", None, "other"],
    "ensure_list_in": [None, [1], 5, {"a": 1}],
    "extract_1": pc._extract_openai_usage({"prompt_tokens": 5, "completion_tokens": 3, "total_tokens": 8, "completion_tokens_details": {"reasoning_tokens": 2, "accepted_prediction_tokens": 0}}),
    "extract_2": pc._extract_openai_usage({"input_tokens": 5, "output_tokens": 3}),
    "extract_3": pc._extract_openai_usage({"prompt_tokens": 5, "total_tokens": 9}),
    "extract_4": pc._extract_openai_usage({"prompt_tokens": 5, "total_tokens": 3}),
    "extract_5": pc._extract_openai_usage({}),
    "extract_6": pc._extract_openai_usage({"completion_tokens": None, "output_tokens": 4}),
    "extract_7": pc._extract_openai_usage({"completion_tokens_details": {"reasoning_tokens": None}}),
    "merge_1": pc._merge_stream_usage({"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7, "completion_tokens_details": {"reasoning_tokens": 1}}),
    "merge_2": pc._merge_stream_usage({"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {}),
    "merge_3": pc._merge_stream_usage({"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {"total_tokens": 7, "prompt_tokens": 5}),
    "merge_4": pc._merge_stream_usage({"input_tokens": 5, "output_tokens": 0, "total_tokens": 0}, {"output_tokens": 2}),
    "merge_5": pc._merge_stream_usage({"input_tokens": 5, "output_tokens": 2, "total_tokens": 7}, {"total_tokens": 9}),
    "merge_6": pc._merge_stream_usage({"input_tokens": 0, "output_tokens": 0, "total_tokens": 0}, {"total_tokens": 7}),
    "stop_reasons": [pc._openai_finish_reason_to_claude_stop_reason(x) for x in ["tool_calls", "function_call", "length", "max_tokens", "max_output_tokens", "stop", "stop_sequence", "end_turn", "content_filter", "safety", "recitation", "refusal", "weird", None, 5, ""]],
    "completion_status": [pc._responses_completion_status(x) for x in ["length", "MAX_TOKENS", "max_output_tokens", "content_filter", "safety", "recitation", "stop", None, "other"]],
    "ensure_list": [pc._ensure_list(x) for x in [None, [1], 5, {"a": 1}]],
}

out["validation"] = {}
def _v(name, fn):
    try:
        out["validation"][name] = {"ok": fn()}
    except ValueError as e:
        out["validation"][name] = {"error": str(e)}
_v("object_ok", lambda: pv.object_value({"a": 1}, "messages"))
_v("object_bad", lambda: pv.object_value([], "messages"))
_v("array_bad", lambda: pv.array_value({}, "tools"))
_v("array_ok", lambda: pv.array_value([1], "tools"))
_v("string_bad", lambda: pv.string_value(5, "name"))
_v("string_nonempty_blank", lambda: pv.string_value("  ", "Tool call ID", nonempty=True))
_v("string_nonempty_ok", lambda: pv.string_value(" x ", "Tool call ID", nonempty=True))
_v("args_str", lambda: pv.function_arguments('{"a": 1}'))
_v("args_str_invalid", lambda: pv.function_arguments('{'))
_v("args_str_not_obj", lambda: pv.function_arguments('[1]'))
_v("args_str_nan", lambda: pv.function_arguments('{"a": NaN}'))
_v("args_obj", lambda: pv.function_arguments({"a": [1, 2.5], "b": "中文"}))
_v("args_obj_nested", lambda: pv.function_arguments({"z": {"y": 1}, "a": True, "n": None, "f": 1e30, "g": 100.0, "h": 0.1}))
_v("args_nan", lambda: pv.function_arguments({"a": float("nan")}))
_v("args_bad", lambda: pv.function_arguments(5))
_v("meta_ok", lambda: pv.tool_metadata({"google": {"thought_signature": "sig"}}))
_v("meta_ok_sig2", lambda: pv.tool_metadata({"google": {"thoughtSignature": "sig"}, "other": 1}))
_v("meta_bad_sig", lambda: pv.tool_metadata({"google": {"thoughtSignature": 5}}))
_v("meta_bad_google", lambda: pv.tool_metadata({"google": []}))
_v("meta_bad_type", lambda: pv.tool_metadata(5))

def _reg():
    names = {}
    pv.register_call(names, "c1", "f")
    try:
        pv.register_call(names, "c1", "g")
    except ValueError as e:
        return [names, str(e)]
_v("register", _reg)
def _tr():
    names = {}
    pv.register_call(names, "c1", "f")
    try:
        return [pv.tool_result_name(names, "c1"), pv.tool_result_name(names, "zz")]
    except ValueError as e:
        return [names, str(e)]
_v("tool_result", _tr)
_v("tool_result_bad_id", lambda: pv.tool_result_name({}, ""))

chat_text = {"id": "chatcmpl-1", "object": "chat.completion", "created": 1700000000, "model": "gemini-2.5-pro", "choices": [{"index": 0, "message": {"role": "assistant", "content": "Hi"}, "finish_reason": "stop"}], "usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}}
chat_full = {"id": "chatcmpl-1", "object": "chat.completion", "created": 1700000000, "model": "gemini-2.5-pro", "choices": [{"index": 0, "message": {"role": "assistant", "content": None, "reasoning_content": "think", "extra_content": {"google": {"thought_signature": "msig"}}, "tool_calls": [{"id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\": \"Paris\"}"}, "extra_content": {"google": {"thought_signature": "sig"}}}, {"id": "", "function": {"name": "g", "arguments": "{bad"}}, "not-a-dict"]}, "finish_reason": "tool_calls"}], "usage": {"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7, "completion_tokens_details": {"reasoning_tokens": 1}}}
out["nonstream"] = {
    "inputs": {
        "resp_text": [chat_text],
        "resp_full": [chat_full, {"instructions": "be nice", "tools": [{"type": "function", "name": "x"}], "store": True, "metadata": None, "parallel_tool_calls": False}],
        "resp_err": [{"error": {"message": "nope", "code": 429, "type": "rate_limit_error"}}],
        "resp_err_no_code": [{"error": {"message": "nope", "type": "server_error"}}],
        "resp_err_no_message": [{"error": {"code": 500}}],
        "resp_length": [{"choices": [{"message": {"content": "cut"}, "finish_reason": "length"}]}],
        "resp_empty": [{}],
        "resp_no_args": [{"choices": [{"message": {"tool_calls": [{"id": "c", "function": {"name": "f"}}]}, "finish_reason": "tool_calls"}]}],
        "claude_text": [chat_text],
        "claude_full": [chat_full],
        "claude_err": [{"error": {"message": "nope", "code": 502, "type": "server_error"}}],
        "claude_bad_args": [{"model": "m", "choices": [{"message": {"tool_calls": [{"id": "c", "function": {"name": "f", "arguments": "{bad"}}]}, "finish_reason": "tool_calls"}]}],
        "claude_empty": [{}],
        "err_status": [{"code": 429}, {}, {"type": "rate_limit_exceeded"}, {"code": "abc"}, {"code": None, "type": "x"}, {"code": "429"}, {"code": 502.7}],
    },
    "resp_text": pn.openai_chat_to_response_api(chat_text),
    "resp_full": pn.openai_chat_to_response_api(chat_full, {"instructions": "be nice", "tools": [{"type": "function", "name": "x"}], "store": True, "metadata": None, "parallel_tool_calls": False}),
    "resp_err": pn.openai_chat_to_response_api({"error": {"message": "nope", "code": 429, "type": "rate_limit_error"}}),
    "resp_err_no_code": pn.openai_chat_to_response_api({"error": {"message": "nope", "type": "server_error"}}),
    "resp_err_no_message": pn.openai_chat_to_response_api({"error": {"code": 500}}),
    "resp_length": pn.openai_chat_to_response_api({"choices": [{"message": {"content": "cut"}, "finish_reason": "length"}]}),
    "resp_empty": pn.openai_chat_to_response_api({}),
    "resp_no_args": pn.openai_chat_to_response_api({"choices": [{"message": {"tool_calls": [{"id": "c", "function": {"name": "f"}}]}, "finish_reason": "tool_calls"}]}),
    "claude_text": pn.openai_chat_to_claude_response(chat_text),
    "claude_full": pn.openai_chat_to_claude_response(chat_full),
    "claude_err": pn.openai_chat_to_claude_response({"error": {"message": "nope", "code": 502, "type": "server_error"}}),
    "claude_bad_args": pn.openai_chat_to_claude_response({"model": "m", "choices": [{"message": {"tool_calls": [{"id": "c", "function": {"name": "f", "arguments": "{bad"}}]}, "finish_reason": "tool_calls"}]}),
    "claude_empty": pn.openai_chat_to_claude_response({}),
    "err_status": [pn._error_status({"code": 429}), pn._error_status({}), pn._error_status({"type": "rate_limit_exceeded"}), pn._error_status({"code": "abc"}), pn._error_status({"code": None, "type": "x"}), pn._error_status({"code": "429"}), pn._error_status({"code": 502.7})],
}
out["errors"] = {
    "openai_default": errors.openai_error_response("m"),
    "openai_429": errors.openai_error_response("m", 429, "rate_limit_error", "rate_limit"),
    "build_stream": errors.build_error_response(False, "gemini", "busy", True),
    "build_gemini": errors.build_error_response(True, "gemini", "busy", False),
    "build_openai": errors.build_error_response(False, "gemini", "busy", False),
}

# ---- finalize_gemini_response ----
class _Cache:
    def __init__(self): self.stored = []; self.fail = False
    async def store(self, key, response):
        if self.fail: raise RuntimeError("disk full")
        self.stored.append([key, response])
async def _finalize():
    results = {}
    empty = g.GeminiResponseWrapper({"candidates": [{"content": {"parts": []}, "role": "model"}]})
    c = _Cache(); log_calls.clear(); stat_calls.clear()
    results["empty"] = [await grp.finalize_gemini_response(empty, api_key="k1", request_type="chat", model="m1", response_cache_manager=c, cache_key="ck"), [list(x) for x in log_calls], [list(x) for x in stat_calls], len(c.stored)]
    ok = g.GeminiResponseWrapper({"candidates": [{"content": {"parts": [{"text": "hi"}], "role": "model"}, "finishReason": "STOP"}], "usageMetadata": {"totalTokenCount": 9}})
    c = _Cache(); log_calls.clear(); stat_calls.clear()
    st, rc = await grp.finalize_gemini_response(ok, api_key="k1", request_type="chat", model="m1", response_cache_manager=c, cache_key="ck")
    results["success"] = [st, rc.model, rc.text, [list(x) for x in log_calls], [list(x) for x in stat_calls], [k for k, _ in c.stored], rc.total_token_count]
    ok2 = g.GeminiResponseWrapper({"candidates": [{"content": {"parts": [{"text": "hi"}], "role": "model"}, "finishReason": "STOP"}]})
    c = _Cache(); c.fail = True; log_calls.clear(); stat_calls.clear()
    st, rc = await grp.finalize_gemini_response(ok2, api_key="k1", request_type="chat", model="m1", response_cache_manager=c, cache_key="ck", update_stats=False)
    results["cache_fail_no_stats"] = [st, rc is not None, [list(x) for x in log_calls], [list(x) for x in stat_calls]]
    ok3 = g.GeminiResponseWrapper({"candidates": [{"content": {"parts": [{"text": "hi"}], "role": "model"}, "finishReason": "STOP"}]})
    c = _Cache(); c.fail = True; log_calls.clear(); stat_calls.clear()
    st, rc = await grp.finalize_gemini_response(ok3, api_key="", request_type="chat", model="", response_cache_manager=c, cache_key="ck")
    results["cache_fail_empty_key_model"] = [st, [list(x) for x in log_calls], [list(x) for x in stat_calls]]
    c = _Cache(); log_calls.clear()
    st, rc = await grp.finalize_gemini_response(ok3, api_key="k", request_type="chat", model="m", response_cache_manager=None, cache_key="ck", update_stats=False)
    results["cache_none"] = [st, [list(x) for x in log_calls]]
    return results
out["finalize"] = asyncio.run(_finalize())
out["select_safety"] = {
    "g2": grp.select_safety_settings("gemini-2.5-pro", [{"category": "X", "threshold": "T"}], [{"category": "Y", "threshold": "T"}]),
    "g1": grp.select_safety_settings("gemini-1.5-pro", [{"category": "X", "threshold": "T"}], []),
}

# ---- streams ----
class Src:
    def __init__(self, frames): self.frames = list(frames)
    def __aiter__(self): return self
    async def __anext__(self):
        if not self.frames:
            raise StopAsyncIteration
        return self.frames.pop(0)
    async def aclose(self): pass

async def _collect(agen):
    return [e async for e in agen]

def sse(frames):
    try:
        return {"frames": frames, "events": asyncio.run(_collect(pc._iter_sse_json_events(Src(frames))))}
    except Exception as e:
        return {"frames": frames, "__error__": type(e).__name__, "msg": str(e)}

def chat(frames):
    return {"frames": frames, "events": asyncio.run(_collect(pc._iter_chat_stream_events(Src(frames))))}

def frame(obj):
    return ("data: " + json.dumps(obj, ensure_ascii=False) + "\n\n").encode()

DONE = b"data: [DONE]\n\n"
def ch(delta, finish=None, **extra):
    obj = {"id": "c", "object": "chat.completion.chunk", "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}
    obj.update(extra)
    return frame(obj)

out["streams"] = {
    "full": chat([ch({"role": "assistant", "content": ""}), ch({"reasoning_content": "th", "content": "He"}),
                  ch({"tool_calls": [{"index": 0, "id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": ""}}]}),
                  ch({"tool_calls": [{"index": 0, "function": {"arguments": '{"city"'}}]}),
                  ch({"tool_calls": [{"index": 0, "function": {"arguments": ': "Paris"}'}}]}),
                  ch({}, "tool_calls", usage={"prompt_tokens": 5, "completion_tokens": 2, "total_tokens": 7}), DONE]),
    "no_finish": chat([ch({"content": "a"}), ch({"content": "b"})]),
    "pending_tool": chat([ch({"tool_calls": [{"index": 0, "id": "call_1", "function": {"name": "f"}}]}), ch({}, "tool_calls"), DONE]),
    "error_passthrough": chat([frame({"error": {"message": "boom", "type": "server_error", "code": "x"}}), ch({"content": "never"})]),
    "invalid_content": chat([ch({"content": 5}), DONE]),
    "invalid_reasoning": chat([ch({"reasoning_content": 5})]),
    "trailing_usage": chat([ch({"content": "a"}, "stop"), frame({"choices": [], "usage": {"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4}}), DONE]),
    "bad_extra": chat([ch({"extra_content": {"google": {"thought_signature": "s"}}}), ch({"extra_content": {"google": 5}})]),
    "bad_extra_not_dict": chat([ch({"extra_content": "x"})]),
    "null_tool_calls": chat([ch({"tool_calls": None}), ch({"tool_calls": [{"id": "a", "function": {"name": "f", "arguments": "{}"}}]}, "stop"), DONE]),
    "not_object": chat([b"data: [1, 2]\n\n"]),
    "tool_no_finish": chat([ch({"tool_calls": [{"index": 0, "id": "a", "function": {"name": "f"}}]}), DONE]),
    "tool_two_calls": chat([
        ch({"tool_calls": [{"index": 1, "id": "c1", "function": {"name": "b", "arguments": ""}}, {"index": 0, "id": "c0", "function": {"name": "a", "arguments": ""}}]}),
        ch({"tool_calls": [{"index": 0, "function": {"arguments": "{}"}}, {"index": 1, "function": {"arguments": "{}"}}]}),
        ch({}, "tool_calls", usage={"prompt_tokens": 1, "completion_tokens": 2, "total_tokens": 3}), DONE]),
    "tool_args_only": chat([ch({"tool_calls": [{"index": 0, "function": {"arguments": "{\"a\"}}"}}]}), ch({}, "stop"), DONE]),
    "after_done_ignored": chat([ch({"content": "a"}, "stop"), DONE, ch({"content": "z"})]),
    "usage_chunk_only": chat([frame({"choices": [], "usage": {"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4}}), ch({"content": "a"}, "stop"), DONE]),
    "comment_keepalive": chat([b": keep-alive\n\n", ch({"content": "a"}, "stop"), DONE]),
    "bad_json": chat([b"data: {not json\n\n"]),
}
async def _upstream_error():
    class Bad:
        def __aiter__(self): return self
        async def __anext__(self): raise RuntimeError("boom")
    return await _collect(pc._iter_chat_stream_events(Bad()))
out["streams"]["upstream_error"] = {"raise": "RuntimeError", "events": asyncio.run(_upstream_error())}

# frames 是 bytes：转成 base64 以便写入 JSON。
import base64 as _b64
def _enc_frames(section):
    for case in section.values():
        if "frames" in case:
            case["frames"] = [_b64.b64encode(f).decode("ascii") for f in case["frames"]]
_enc_frames(out["streams"])

zhong = "中文".encode()
ev = frame({"choices": [{"delta": {"content": "中文"}, "finish_reason": None}]})
cut = ev.index(zhong) + 2
ev_crlf = ev.replace(b"\n\n", b"\r\n\r\n")
cut2 = ev_crlf.index(zhong) + 1
out["sse"] = {
    "bom_split_mb": sse([b"\xef\xbb\xbf", b": keep-alive\r\n\r\n", ev_crlf[:cut2], ev_crlf[cut2:], DONE]),
    "split_mb": sse([ev[:cut], ev[cut:]]),
    "multiline_data": sse([b': comment\nid: 5\ndata: {"a":\ndata: 1}\n\ndata: [DONE]\n\n']),
    "crlf_split": sse([b'data: {"a":1}\r', b'\n\r', b'\ndata: [DONE]\n\n']),
    "bad_utf8": sse([b'data: {"a":"' + bytes([255]) + b'"}\n\n']),
    "lone_cr": sse([b'data: {"a":1}\r\rdata: [DONE]\n\n']),
    "no_done_eof": sse([b'data: {"a":1}\n\ndata: {"b":2}\n\n']),
    "unfinished_eof": sse([b'data: {"a":1}\n\ndata: {"b":2']),
    "done_first": sse([b'data: [DONE]\n\ndata: {"a":1}\n\n']),
    "event_and_nospace": sse([b'event: x\ndata: {"a":1}\n\n', b'data:{"b":2}\n\n', b'DATA: {"c":3}\n\n', b'data:   {"d":4}\n\n', b'data: [DONE]  \n\n', b'data: {"e":5}\n\n']),
    "empty": sse([]),
    "bad_json": sse([b"data: nope\n\n"]),
    "not_object": sse([b"data: [1]\n\n"]),
    "done_with_other_lines": sse([b'event: done\ndata: {"a":1}\n\ndata: [DONE]\n\n']),
}
_enc_frames(out["sse"])

OUT.parent.mkdir(parents=True, exist_ok=True)
OUT.write_text(json.dumps(out, ensure_ascii=False, indent=1, sort_keys=True) + "\n", encoding="utf-8")
print("ok", len(out), "->", OUT)
