"""从 Python 实现生成 gemini 请求体基准（golden fixture）。

用法（在 lajdnsma 仓库根目录）：
    python3 ../lajdnsma-go/internal/gemini/testdata/gen_reference.py > /dev/null
会写出 testdata/gemini_request_want.json，供 Go 侧 BuildRequestData 对比。

注意：脚本显式固定所有会影响请求体的环境变量，保证输出可复现。
"""
import json
import os
import pathlib
import sys

os.environ.setdefault("PASSWORD", "test-password")
os.environ["RANDOM_STRING"] = "false"
os.environ["ENABLE_THINKING"] = "true"
os.environ["MAX_THINKING"] = "true"
os.environ["PREFILL_FIX"] = "false"
os.environ["SAFETY_MODE"] = "default"
os.environ["SEARCH_MODE"] = "false"
os.environ.pop("MAX_THINKING_MODEL_LEVELS", None)

GO_ROOT = pathlib.Path(__file__).resolve().parents[3]
REPO_ROOT = pathlib.Path(os.environ.get("PY_REFERENCE_ROOT") or (GO_ROOT.parent / "lajdnsma"))
sys.path.insert(0, str(REPO_ROOT))

from app.models.schemas import AIRequest, ChatCompletionRequest, ChatRequestGemini  # noqa: E402
from app.services.gemini import GeminiClient  # noqa: E402
import app.config.settings as settings  # noqa: E402

OUT = pathlib.Path(__file__).resolve().parent / "gemini_request_want.json"

CASES = {
    "openai_basic": {
        "format_type": "openai",
        "payload": {
            "model": "gemini-2.5-flash",
            "messages": [
                {"role": "system", "content": "你是助手。"},
                {"role": "user", "content": "你好"},
            ],
            "temperature": 0.7,
            "max_tokens": 100,
        },
    },
    "openai_tools": {
        "format_type": "openai",
        "payload": {
            "model": "gemini-2.5-pro",
            "messages": [
                {"role": "user", "content": "北京天气"},
            ],
            "tools": [
                {
                    "type": "function",
                    "function": {
                        "name": "get_weather",
                        "description": "查询天气",
                        "parameters": {
                            "type": "object",
                            "properties": {"city": {"type": "string"}},
                            "required": ["city"],
                        },
                    },
                }
            ],
            "tool_choice": "auto",
            "stop": ["END"],
            "top_k": 5,
        },
    },
    "openai_json_schema": {
        "format_type": "openai",
        "payload": {
            "model": "gemini-2.5-flash",
            "messages": [{"role": "user", "content": "输出 JSON"}],
            "response_format": {
                "type": "json_schema",
                "json_schema": {
                    "name": "out",
                    "schema": {
                        "type": "object",
                        "properties": {"name": {"type": "string"}},
                        "required": ["name"],
                    },
                },
            },
        },
    },
    "openai_thinking": {
        "format_type": "openai",
        "payload": {
            "model": "gemini-2.5-flash",
            "messages": [{"role": "user", "content": "思考一下"}],
            "reasoning_effort": "high",
            "expose_reasoning": True,
            "thinking_budget": 4096,
        },
    },
    "openai_claude_protocol": {
        "format_type": "openai",
        "payload": {
            "model": "gemini-2.5-flash",
            "messages": [
                {"role": "system", "content": "系统提示词"},
                {"role": "user", "content": "hi"},
                {"role": "assistant", "content": "hello"},
                {"role": "user", "content": "继续"},
            ],
            "source_protocol": "claude",
        },
    },
    "gemini_native": {
        "format_type": "gemini",
        "api_version": "v1beta",
        "payload": {
            "contents": [
                {"role": "user", "parts": [{"text": "你好"}]},
                {"role": "model", "parts": [{"text": "在的"}]},
            ],
            "generationConfig": {"temperature": 0.2, "maxOutputTokens": 64},
            "systemInstruction": {"parts": [{"text": "系统提示"}]},
        },
    },
}


def build_case(name: str, case: dict) -> dict:
    payload = case["payload"]
    if case["format_type"] == "gemini":
        chat_request = AIRequest(
            payload=ChatRequestGemini(**payload),
            model=payload.get("model") or "gemini-2.5-flash",
            stream=False,
            format_type="gemini",
            api_version=case.get("api_version"),
        )
        contents, system_instruction = None, None
    else:
        chat_request = ChatCompletionRequest(**payload)
        client = GeminiClient("AIzaSyTESTKEYTESTKEYTESTKEYTESTKEYTES")
        contents, system_instruction = client.convert_messages(
            chat_request.messages,
            use_system_prompt=True,
            model=chat_request.model,
            skip_random_string=getattr(chat_request, "source_protocol", None)
            in {"claude", "responses"},
        )

    client = GeminiClient("AIzaSyTESTKEYTESTKEYTESTKEYTESTKEYTES")
    api_version, model, data = client._convert_request_data(
        chat_request, contents, None, system_instruction
    )
    return {
        "api_version": api_version,
        "model": model,
        "body": data,
    }


def main() -> None:
    from app.config.persistence import load_settings

    load_settings()
    result = {}
    for name, case in CASES.items():
        result[name] = {
            "input": case,
            "want": build_case(name, case),
        }
    OUT.write_text(json.dumps(result, ensure_ascii=False, indent=2), encoding="utf-8")
    print(f"wrote {OUT}")


if __name__ == "__main__":
    main()
