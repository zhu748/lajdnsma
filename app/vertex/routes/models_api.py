"""Vertex 模型列表端点（含后缀变体展开）。"""
import time
from typing import Any, Dict, List

from fastapi import APIRouter, Depends, Request

import app.vertex.config as app_config
from app.utils.logging import vertex_log
from app.vertex.auth import get_api_key
from app.vertex.credentials_manager import get_credential_manager
from app.vertex.model_loader import (
    get_models_config,
    get_vertex_express_models,
    get_vertex_models,
)
from app.vertex.model_names import (
    EXPERIMENTAL_MARKER,
    EXPRESS_PREFIX,
    OPENAI_DIRECT_SUFFIX,
    PAY_PREFIX,
    SUPPORTED_FLASH_VARIANTS,
)

router = APIRouter()


@router.get("/v1/models")
async def list_models(fastapi_request: Request, api_key: str = Depends(get_api_key)):
    """列出当前可用 Vertex 模型及其协议/模式后缀变体。"""
    await get_models_config()

    credential_manager_instance = get_credential_manager(fastapi_request)
    has_sa_creds = credential_manager_instance.get_total_credentials() > 0
    has_express_key = bool(app_config.resolve_express_api_keys())

    raw_vertex_models = await get_vertex_models()
    raw_express_models = await get_vertex_express_models()

    if has_express_key and has_sa_creds:
        all_model_ids = set(raw_vertex_models + raw_express_models)
    elif has_express_key:
        all_model_ids = set(raw_express_models)
    elif has_sa_creds:
        all_model_ids = set(raw_vertex_models)
    else:
        all_model_ids = set()

    dynamic_models_data: List[Dict[str, Any]] = []
    seen_ids: set[str] = set()
    current_time = int(time.time())

    def append_model(display_id: str, root_id: str) -> None:
        if not display_id or display_id in seen_ids:
            return
        seen_ids.add(display_id)
        dynamic_models_data.append(
            {
                "id": display_id,
                "object": "model",
                "created": current_time,
                "owned_by": "google",
                "permission": [],
                "root": root_id,
                "parent": None,
            }
        )

    def add_suffix_variants(
        suffixes: List[str],
        base_model_without_prefix: str,
        current_display_prefix: str,
        is_express_model: bool,
    ) -> None:
        for suffix in suffixes:
            suffixed_model_part = f"{base_model_without_prefix}{suffix}"
            final_id = (
                f"{EXPRESS_PREFIX}{suffixed_model_part}"
                if is_express_model
                else f"{current_display_prefix}{suffixed_model_part}"
            )
            if final_id not in all_model_ids:
                append_model(final_id, base_model_without_prefix)

    for original_model_id in sorted(all_model_ids):
        current_display_prefix = ""
        is_express_model = original_model_id.startswith(EXPRESS_PREFIX)
        base_model_without_prefix = (
            original_model_id[len(EXPRESS_PREFIX) :]
            if is_express_model
            else original_model_id
        )

        if (
            not is_express_model
            and has_sa_creds
            and EXPERIMENTAL_MARKER not in original_model_id
        ):
            current_display_prefix = PAY_PREFIX

        base_display_id = (
            original_model_id
            if is_express_model
            else f"{current_display_prefix}{original_model_id}"
        )
        append_model(base_display_id, base_model_without_prefix)

        if not base_model_without_prefix.startswith("gemini-2.0"):
            add_suffix_variants(
                ["-search", "-encrypt", "-encrypt-full", "-auto"],
                base_model_without_prefix,
                current_display_prefix,
                is_express_model,
            )

        if base_model_without_prefix in SUPPORTED_FLASH_VARIANTS:
            add_suffix_variants(
                ["-nothinking", "-max"],
                base_model_without_prefix,
                current_display_prefix,
                is_express_model,
            )

    # OpenAI Direct 变体仅依赖 SA 凭证，在主循环外一次性 O(N) 追加。
    if has_sa_creds:
        for base_model_id_for_openai in raw_vertex_models:
            if EXPERIMENTAL_MARKER in base_model_id_for_openai:
                display_model_id = f"{base_model_id_for_openai}{OPENAI_DIRECT_SUFFIX}"
            else:
                display_model_id = (
                    f"{PAY_PREFIX}{base_model_id_for_openai}{OPENAI_DIRECT_SUFFIX}"
                )
            append_model(display_model_id, base_model_id_for_openai)

    vertex_log("debug", f"构建 Vertex 模型列表完成，共 {len(dynamic_models_data)} 项")
    return {
        "object": "list",
        "data": sorted(dynamic_models_data, key=lambda x: x["id"]),
    }
