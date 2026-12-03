"""调试模式抓包管理端点：元数据列表 / 单条下载 / 打包下载 / 清理删除。

注意：本模块刻意不提供任何在线预览/查看详情端点；列表接口仅返回元数据，
完整上游请求与模型回复正文仅能经由带 attachment 头的下载接口导出查看。
"""
import asyncio
from datetime import datetime
import pathlib
from typing import Literal

from fastapi import Depends, HTTPException, Query, Response
from fastapi.responses import FileResponse
from starlette.background import BackgroundTask

from app.api.dashboard import runtime
from app.api.dashboard.auth import require_body_password, require_dashboard_token
from app.utils.debug_capture import (
    debug_capture_store,
    format_record_as_txt,
    is_valid_request_id,
    sanitize_filename_segment,
)
from app.utils.logging import log


def _unlink_quietly(path: pathlib.Path):
    try:
        path.unlink(missing_ok=True)
    except OSError:
        pass


def _attachment_headers(filename: str) -> dict[str, str]:
    return {
        "Content-Disposition": f'attachment; filename="{filename}"',
        "X-Content-Type-Options": "nosniff",
        "Cache-Control": "no-store",
    }


@runtime.dashboard_router.get("/debug/records")
async def list_debug_records(
    response: Response,
    _: None = Depends(require_dashboard_token),
):
    """返回调试抓包元数据列表（不含任何请求体或模型回复正文）。"""
    response.headers["Cache-Control"] = "no-store"
    return debug_capture_store.list_metadata()


@runtime.dashboard_router.get("/debug/records/{request_id}/download")
async def download_debug_record(
    request_id: str,
    export_format: Literal["json", "txt"] = Query("json", alias="format"),
    _: None = Depends(require_dashboard_token),
):
    """下载单条完整无截断调试抓包（仅作为附件下载，不可网页内联预览）。"""
    if not is_valid_request_id(request_id):
        raise HTTPException(status_code=400, detail="无效的请求编号")

    found = debug_capture_store.get_record_file(request_id)
    if found is None:
        raise HTTPException(status_code=404, detail="未找到对应的调试记录（可能已被清理或淘汰）")
    file_path, meta = found
    model_seg = sanitize_filename_segment(meta.get("model") or meta.get("requested_model"), "model")
    filename = f"debug-{model_seg}-{request_id}.{export_format}"

    if export_format == "txt":
        text = await asyncio.to_thread(format_record_as_txt, file_path)
        return Response(
            content=text.encode("utf-8"),
            media_type="text/plain; charset=utf-8",
            headers=_attachment_headers(filename),
        )

    return FileResponse(
        path=str(file_path),
        media_type="application/json; charset=utf-8",
        filename=filename,
        headers=_attachment_headers(filename),
    )


@runtime.dashboard_router.get("/debug/download-all")
async def download_all_debug_records(
    export_format: Literal["json", "txt", "both"] = Query("json", alias="format"),
    _: None = Depends(require_dashboard_token),
):
    """将当前所有调试抓包打包为 ZIP 附件下载（零截断）。"""
    zip_path, count = await asyncio.to_thread(
        debug_capture_store.build_zip_archive,
        export_format=export_format,
    )
    if count == 0:
        _unlink_quietly(zip_path)
        raise HTTPException(status_code=404, detail="当前没有可导出的调试记录")

    stamp = datetime.now().strftime("%Y%m%d-%H%M%S")
    filename = f"hajimi-debug-captures-{stamp}.zip"
    return FileResponse(
        path=str(zip_path),
        media_type="application/zip",
        filename=filename,
        headers=_attachment_headers(filename),
        background=BackgroundTask(_unlink_quietly, zip_path),
    )


@runtime.dashboard_router.post("/debug/clear")
async def clear_debug_records(
    password_data: dict = Depends(require_body_password),
):
    """清空全部已捕获的调试抓包文件与索引。"""
    cleared = await asyncio.to_thread(debug_capture_store.clear)
    log("info", f"调试抓包记录已清空（共清理 {cleared} 条）")
    return {
        "status": "success",
        "cleared": cleared,
        "message": f"已清空 {cleared} 条调试记录",
    }


@runtime.dashboard_router.post("/debug/delete")
async def delete_debug_record(
    body: dict = Depends(require_body_password),
):
    """删除单条调试抓包记录。"""
    request_id = body.get("request_id")
    if not is_valid_request_id(request_id):
        raise HTTPException(status_code=400, detail="无效的请求编号")
    deleted = await asyncio.to_thread(debug_capture_store.delete_record, request_id)
    if not deleted:
        raise HTTPException(status_code=404, detail="未找到对应的调试记录")
    return {
        "status": "success",
        "request_id": request_id,
        "message": "调试记录已删除",
    }
