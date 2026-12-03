"""Gemini 上游客户端：请求体构建、流式 / 非流式调用与模型目录查询。

纯函数与子职责已拆分至同目录独立模块：
- app/services/gemini_payload.py:  Schema 净化与 thinkingBudget 裁剪
- app/services/gemini_response.py: GeminiResponseWrapper 单次遍历响应包装
- app/services/gemini_messages.py: OpenAI → Gemini 消息转换与 Prefill 修复
本模块保留完整兼容导出面。
"""
import os
from typing import Any, Dict, List, Optional, Union

import app.config.settings as settings
from app.models.schemas import ChatCompletionRequest
from app.observability.redaction import format_key_id
from app.services.gemini_messages import (
    _generate_thought_signature as _generate_thought_signature,
    apply_prefill_fix,
    convert_openai_messages,
    generate_secure_random_string as generate_secure_random_string,
)
from app.services.gemini_payload import (
    GEMINI_MAX_THINKING_BUDGET as GEMINI_MAX_THINKING_BUDGET,
    _clamp_thinking_budget,
    _guess_mime_type_from_url as _guess_mime_type_from_url,
    sanitize_gemini_payload,
    sanitize_gemini_schema,
)
from app.services.gemini_response import GeminiResponseWrapper
from app.utils.http_client import UPSTREAM_TIMEOUT, get_async_client
from app.utils.logging import log
from app.utils.model_mapping import (
    DEFAULT_PREFILL_FIX_PROMPT,
    needs_model_turn_fix,
)
from app.utils.prefill_echo import (
    PrefillEchoStreamFilter,
    build_tail_chunk,
    get_current_prefill_echo,
    set_current_prefill_echo,
)
from app.utils.sse import iter_sse_json
from app.utils.stealth import build_gemini_headers, build_key_probe_headers
from app.utils.thinking import (
    REASONING_EFFORT_BUDGETS,
    apply_thinking_override,
    sanitize_thinking_for_model,
)
from app.utils.upstream_reporting import observe_upstream

_SEARCH_SUPPORTED_PREFIXES = ("models/gemini-2", "models/gemini-3", "models/gemini-4")


def _apply_prefill_fix(contents: Optional[List[Dict[str, Any]]], model: str) -> Optional[str]:
    """兼容封装：读取 settings.PREFILL_FIX_PROMPT 并委托至 gemini_messages.apply_prefill_fix。"""
    fix_prompt = getattr(settings, "PREFILL_FIX_PROMPT", None) or DEFAULT_PREFILL_FIX_PROMPT
    return apply_prefill_fix(contents, model, fix_prompt=fix_prompt, log_fn=log)


def _log_upstream_error_summary(response, key_id: str, request_type: str, model: str):
    """非 200 响应时记录脱敏后的上游错误摘要（stream / non-stream 共享）。"""
    try:
        from app.utils.error_handling import summarize_upstream_error

        summary = summarize_upstream_error(response)
        if summary:
            log(
                "warning",
                f"上游错误 ({request_type}, HTTP {response.status_code}): {summary}",
                extra={
                    "key": key_id,
                    "request_type": request_type,
                    "model": model,
                    "status_code": response.status_code,
                },
            )
    except Exception:
        pass


def _key_log_id(api_key: str) -> str:
    return format_key_id(api_key)


def _build_function_declarations(tools: Any) -> List[Dict[str, Any]]:
    declarations: List[Dict[str, Any]] = []
    if not tools:
        return declarations
    for tool in tools:
        if tool.get("type") != "function":
            continue
        func_def = tool.get("function")
        if not func_def:
            continue
        declaration: Dict[str, Any] = {
            "name": func_def.get("name"),
            "description": func_def.get("description"),
        }
        parameters = sanitize_gemini_schema(func_def.get("parameters"))
        if parameters is not None:
            declaration["parameters"] = parameters
        declaration = {k: v for k, v in declaration.items() if v is not None}
        if declaration.get("name"):
            declarations.append(declaration)
    return declarations


def _build_tool_config(choice: Any) -> Optional[Dict[str, Any]]:
    if not choice:
        return None
    mode = None
    allowed_functions = None
    if isinstance(choice, str):
        mode = {"none": "NONE", "auto": "AUTO", "required": "ANY"}.get(choice)
    elif isinstance(choice, dict):
        ctype = choice.get("type")
        if ctype == "function":
            func_name = choice.get("function", {}).get("name")
            if func_name:
                mode = "ANY"
                allowed_functions = [func_name]
        elif ctype == "function_calling_config":
            requested_mode = choice.get("mode")
            if requested_mode in {"AUTO", "ANY", "NONE"}:
                mode = requested_mode
    if not mode:
        return None
    config: Dict[str, Union[str, List[str]]] = {"mode": mode}
    if allowed_functions:
        config["allowed_function_names"] = allowed_functions
    return {"function_calling_config": config}


class GeminiClient:
    AVAILABLE_MODELS: List[str] = []
    extra_models_str = os.environ.get("EXTRA_MODELS", "")
    EXTRA_MODELS = [
        model.strip() for model in extra_models_str.split(",") if model.strip()
    ]

    def __init__(self, api_key: str):
        self.api_key = api_key

    def _convert_request_data(
        self, request, contents, safety_settings, system_instruction
    ):
        model = request.model
        format_type = getattr(request, "format_type", None)
        if format_type == "gemini":
            requested_api_version = getattr(request, "api_version", None)
            api_version = (
                requested_api_version
                if requested_api_version in {"v1", "v1beta", "v1alpha"}
                else "v1alpha"
                if "think" in request.model
                else "v1beta"
            )
            data = {}
            if request.payload:
                data = request.payload.model_dump(exclude_none=True, by_alias=True)
                if "systemInstruction" in data:
                    data.pop("system_instruction", None)
        else:
            api_version, data = self._convert_openAI_request(
                request, contents, safety_settings, system_instruction
            )

        data = sanitize_gemini_payload(data)

        if settings.search["search_mode"] and request.model.endswith("-search"):
            log(
                "INFO",
                "开启联网搜索模式",
                extra={"key": format_key_id(self.api_key), "model": request.model},
            )
            data.setdefault("tools", []).append({"google_search": {}})
            model = request.model.removesuffix("-search")

        # Prefill 补丁（原生 Gemini 路径；OpenAI 路径已在 convert_messages 完成）
        prefill_echo = None
        if (
            format_type == "gemini"
            and getattr(settings, "PREFILL_FIX", True)
            and model
            and needs_model_turn_fix(
                model,
                extra_include=getattr(settings, "PREFILL_FIX_MODELS", None) or [],
                exclude=getattr(settings, "PREFILL_FIX_EXCLUDE_MODELS", None) or [],
            )
        ):
            prefill_echo = _apply_prefill_fix(data.get("contents"), model)
        if format_type == "gemini":
            set_current_prefill_echo(prefill_echo)

        apply_thinking_override(model, data)
        sanitized_budget = sanitize_thinking_for_model(model, data)

        try:
            from app.utils.request_params import extract_gemini_upstream_params
            from app.utils.thinking import determine_thinking_source
            from app.utils.upstream_reporting import record_request_params

            final_gen = data.get("generationConfig") if isinstance(data, dict) else None
            final_tc = final_gen.get("thinkingConfig") if isinstance(final_gen, dict) else None
            thinking_source = determine_thinking_source(
                model,
                final_tc if isinstance(final_tc, dict) else None,
                sanitized_budget=bool(sanitized_budget),
            )
            record_request_params(
                extract_gemini_upstream_params(
                    data,
                    model=model,
                    api_version=api_version,
                    thinking_source=thinking_source,
                    prefill_fixed=bool(prefill_echo or get_current_prefill_echo()),
                )
            )
        except Exception:
            pass

        return api_version, model, data

    def _convert_openAI_request(
        self,
        request: ChatCompletionRequest,
        contents,
        safety_settings,
        system_instruction,
    ):
        config_params = {
            "temperature": request.temperature,
            "maxOutputTokens": request.max_tokens,
            "topP": request.top_p,
            "topK": request.top_k,
            "stopSequences": request.stop
            if isinstance(request.stop, list)
            else [request.stop]
            if request.stop is not None
            else None,
            "candidateCount": request.n,
        }
        thinking_config: Dict[str, Any] = {}
        if settings.ENABLE_THINKING:
            effort = getattr(request, "reasoning_effort", None)
            if (
                request.thinking_budget is None
                and effort
                and effort.lower() in REASONING_EFFORT_BUDGETS
            ):
                thinking_config["thinkingBudget"] = REASONING_EFFORT_BUDGETS[effort.lower()]
            if request.thinking_budget is not None:
                thinking_config["thinkingBudget"] = _clamp_thinking_budget(
                    request.thinking_budget
                )
            if getattr(request, "expose_reasoning", getattr(request, "enable_thinking", False)):
                thinking_config["include_thoughts"] = True
        if thinking_config:
            config_params["thinkingConfig"] = thinking_config

        generation_config = {k: v for k, v in config_params.items() if v is not None}
        response_format = getattr(request, "response_format", None) or {}
        if response_format.get("type") in {"json_object", "json_schema"}:
            generation_config["responseMimeType"] = "application/json"
            if response_format["type"] == "json_schema":
                generation_config["responseJsonSchema"] = response_format.get(
                    "json_schema", {}
                ).get("schema", {})

        api_version = "v1alpha" if "think" in request.model else "v1beta"
        data: Dict[str, Any] = {
            "contents": contents,
            "generationConfig": generation_config,
        }
        if safety_settings:
            data["safetySettings"] = safety_settings

        function_declarations = _build_function_declarations(request.tools)
        if function_declarations:
            data["tools"] = [{"function_declarations": function_declarations}]
            tool_config = _build_tool_config(request.tool_choice)
            if tool_config:
                data["tool_config"] = tool_config

        if system_instruction:
            data["system_instruction"] = system_instruction

        return api_version, data

    @observe_upstream("AI Studio", streaming=True)
    async def stream_chat(self, request, contents, safety_settings, system_instruction):
        extra_log = {
            "key": _key_log_id(self.api_key),
            "request_type": "stream",
            "model": request.model,
        }
        log("INFO", "流式请求开始", extra=extra_log)

        api_version, model, data = self._convert_request_data(
            request, contents, safety_settings, system_instruction
        )
        echo_filter = PrefillEchoStreamFilter(
            get_current_prefill_echo()
            if getattr(settings, "PREFILL_FIX_STRIP_ECHO", True)
            else ""
        )
        url = (
            f"https://generativelanguage.googleapis.com/{api_version}/models/"
            f"{model}:streamGenerateContent?alt=sse"
        )
        headers = build_gemini_headers(self.api_key, streaming=True)
        headers["x-goog-api-key"] = self.api_key

        from app.utils.debug_capture import (
            record_http_response_error,
            record_http_response_meta,
            record_upstream_request,
            record_upstream_response_body,
        )

        record_upstream_request(method="POST", url=url, headers=headers, body=data)

        client = await get_async_client()
        async with client.stream(
            "POST", url, headers=headers, json=data, timeout=UPSTREAM_TIMEOUT
        ) as response:
            try:
                record_http_response_meta(response)
                if response.status_code != 200:
                    await response.aread()
                    record_http_response_error(response)
                    _log_upstream_error_summary(
                        response, _key_log_id(self.api_key), "stream", request.model
                    )
                    response.raise_for_status()

                async for chunk_data in iter_sse_json(response):
                    record_upstream_response_body(chunk_data, is_stream=True)
                    echo_filter.filter_gemini_chunk(chunk_data)
                    yield GeminiResponseWrapper(chunk_data)

                tail_chunk = build_tail_chunk(echo_filter.finalize_gemini())
                if tail_chunk is not None:
                    yield GeminiResponseWrapper(tail_chunk)

            except Exception:
                if not response.is_closed:
                    await response.aread()
                raise
            finally:
                log("info", "流式请求结束")

    @observe_upstream("AI Studio")
    async def complete_chat(
        self, request, contents, safety_settings, system_instruction
    ):
        api_version, model, data = self._convert_request_data(
            request, contents, safety_settings, system_instruction
        )
        url = (
            f"https://generativelanguage.googleapis.com/{api_version}/models/"
            f"{model}:generateContent"
        )
        headers = build_gemini_headers(self.api_key, streaming=False)
        headers["x-goog-api-key"] = self.api_key

        from app.utils.debug_capture import (
            record_http_response_error,
            record_http_response_meta,
            record_upstream_request,
            record_upstream_response_body,
        )

        record_upstream_request(method="POST", url=url, headers=headers, body=data)

        client = await get_async_client()
        response = await client.post(
            url, headers=headers, json=data, timeout=UPSTREAM_TIMEOUT
        )
        record_http_response_meta(response)
        if response.status_code != 200:
            record_http_response_error(response)
            _log_upstream_error_summary(
                response, _key_log_id(self.api_key), "non-stream", request.model
            )
        response.raise_for_status()

        payload = response.json()
        record_upstream_response_body(payload, is_stream=False)
        if getattr(settings, "PREFILL_FIX_STRIP_ECHO", True):
            PrefillEchoStreamFilter(get_current_prefill_echo()).filter_complete_response(
                payload
            )
        return GeminiResponseWrapper(payload)

    def convert_messages(
        self,
        messages,
        use_system_prompt=False,
        model=None,
        skip_random_string=False,
    ):
        gemini_history, system_instruction, prefill_echo = convert_openai_messages(
            messages,
            use_system_prompt=use_system_prompt,
            model=model,
            skip_random_string=skip_random_string,
            search_config=getattr(settings, "search", None),
            random_string_enabled=bool(getattr(settings, "RANDOM_STRING", False)),
            random_string_length=int(getattr(settings, "RANDOM_STRING_LENGTH", 5)),
            prefill_fix_enabled=bool(getattr(settings, "PREFILL_FIX", True)),
            prefill_fix_prompt=getattr(settings, "PREFILL_FIX_PROMPT", None)
            or DEFAULT_PREFILL_FIX_PROMPT,
            prefill_fix_models=getattr(settings, "PREFILL_FIX_MODELS", None) or (),
            prefill_fix_exclude_models=getattr(
                settings, "PREFILL_FIX_EXCLUDE_MODELS", None
            )
            or (),
            log_fn=log,
        )
        set_current_prefill_echo(prefill_echo)
        return gemini_history, system_instruction

    @staticmethod
    async def _fetch_models_raw(api_key) -> dict:
        url = "https://generativelanguage.googleapis.com/v1beta/models"
        headers = build_key_probe_headers(api_key)
        headers["x-goog-api-key"] = api_key
        client = await get_async_client()
        response = await client.get(url, headers=headers, timeout=60)
        response.raise_for_status()
        return response.json()

    @staticmethod
    async def list_available_models(api_key) -> list:
        data = await GeminiClient._fetch_models_raw(api_key)
        models = []
        search_on = bool(settings.search.get("search_mode"))
        for model in data.get("models", []):
            name = model["name"]
            models.append(name)
            if search_on and name.startswith(_SEARCH_SUPPORTED_PREFIXES):
                models.append(name + "-search")
        models.extend(GeminiClient.EXTRA_MODELS)
        return models

    @staticmethod
    async def list_native_models(api_key):
        return await GeminiClient._fetch_models_raw(api_key)
