"""应用入口：lifespan 装配、中间件、全局异常处理与根路由。"""
from contextlib import asynccontextmanager
from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import FileResponse, JSONResponse
from fastapi.staticfiles import StaticFiles
from fastapi.middleware.cors import CORSMiddleware
from app.models.schemas import ErrorResponse
from app.middleware import BodySizeLimitMiddleware, ResponseHeadersMiddleware
from app.services import GeminiClient
from app.utils import (
    APIKeyManager,
    test_api_key,
    ResponseCacheManager,
    ActiveRequestsManager,
    schedule_cache_cleanup,
    shutdown_scheduler,
    handle_exception,
    log,
)
from app.config.persistence import load_settings
from app.api import router, init_router, dashboard_router, init_dashboard_router
from app.api.exception_handlers import handle_request_validation_error
from app.vertex.vertex_ai_init import init_vertex_ai
from app.vertex.credentials_manager import CredentialManager
from app.observability.redaction import format_key_hex_id
from app.utils.http_client import close_async_client
from app.utils.maintenance import install_async_exception_handler
from app.utils.request_reporting import RequestReportingMiddleware
import app.config.settings as settings
from app.config.safety import SAFETY_SETTINGS, SAFETY_SETTINGS_G2
import asyncio
import random as _random
import sys
import pathlib
import os
import webbrowser

BASE_DIR = pathlib.Path(__file__).parent
INDEX_HTML_PATH = BASE_DIR / "templates" / "index.html"

MAX_REQUEST_BODY_BYTES = 50 * 1024 * 1024  # 50 MB

# 后台任务强引用集合，防止长耗时后台任务被 GC 静默回收。
_background_tasks: set = set()


def _spawn_background_task(coro) -> asyncio.Task:
    """创建后台任务并持有强引用，防止被垃圾回收静默中断。"""
    task = asyncio.create_task(coro)
    _background_tasks.add(task)
    task.add_done_callback(_background_tasks.discard)
    return task


@asynccontextmanager
async def lifespan(app: FastAPI):
    await _startup()
    try:
        yield
    finally:
        await _shutdown()


app = FastAPI(lifespan=lifespan)
app.add_exception_handler(RequestValidationError, handle_request_validation_error)

# Pure ASGI wrappers preserve SSE cancellation and avoid BaseHTTPMiddleware overhead.
app.add_middleware(BodySizeLimitMiddleware, max_bytes=MAX_REQUEST_BODY_BYTES)
app.add_middleware(ResponseHeadersMiddleware)

if settings.ALLOWED_ORIGINS:
    app.add_middleware(
        CORSMiddleware,
        allow_origins=settings.ALLOWED_ORIGINS,
        allow_credentials=False,
        allow_methods=["GET", "POST", "OPTIONS"],
        allow_headers=["*"],
        expose_headers=["X-Request-Id"],
    )

app.add_middleware(RequestReportingMiddleware)

# --------------- 全局实例 ---------------
load_settings()
key_manager = APIKeyManager()

response_cache = {}
response_cache_manager = ResponseCacheManager(
    expiry_time=settings.CACHE_EXPIRY_TIME,
    max_entries=settings.MAX_CACHE_ENTRIES,
    cache_dict=response_cache,
)

active_requests_pool = {}
active_requests_manager = ActiveRequestsManager(requests_pool=active_requests_pool)

SKIP_CHECK_API_KEY = os.environ.get("SKIP_CHECK_API_KEY", "").lower() == "true"


def _merge_invalid_api_keys(new_invalid_keys: list[str]) -> int:
    """合并新发现的无效密钥到内存 settings.INVALID_API_KEYS（不落盘明文）。"""
    if not new_invalid_keys:
        return 0
    current = {
        k.strip() for k in (settings.INVALID_API_KEYS or "").split(",") if k.strip()
    }
    merged = current.union(new_invalid_keys)
    if merged != current:
        settings.INVALID_API_KEYS = ",".join(sorted(merged))
        return len(merged)
    return 0


async def check_remaining_keys_async(keys_to_check: list, initial_invalid_keys: list):
    """在后台异步检查剩余的 API 密钥（带随机抖动防止探测指纹）。"""
    local_invalid_keys = []
    found_valid_keys = False

    log("info", "开始在后台检查剩余 API Key 是否有效")
    for idx, key in enumerate(keys_to_check):
        is_valid = await test_api_key(key)
        if is_valid:
            if key not in key_manager.api_keys:
                key_manager.api_keys.append(key)
                found_valid_keys = True
        else:
            local_invalid_keys.append(key)
            log("warning", f"API Key {format_key_hex_id(key)} 无效")

        if idx < len(keys_to_check) - 1:
            await asyncio.sleep(_random.uniform(2.0, 5.0))

    if found_valid_keys:
        key_manager._reset_key_stack()

    _merge_invalid_api_keys(initial_invalid_keys + local_invalid_keys)
    log("info", f"密钥检查任务完成。当前总可用密钥数量: {len(key_manager.api_keys)}")


sys.excepthook = handle_exception


# --------------- 生命周期事件 ---------------


async def _startup():
    install_async_exception_handler()
    load_settings()

    import app.vertex.config as vertex_config

    vertex_config.reload_config()

    credential_manager_instance = CredentialManager()
    app.state.credential_manager = credential_manager_instance

    await init_vertex_ai(credential_manager=credential_manager_instance)
    schedule_cache_cleanup(response_cache_manager, active_requests_manager)

    initial_keys = key_manager.api_keys.copy()
    first_valid_key = None
    initial_invalid_keys = []
    keys_to_check_later = []

    if SKIP_CHECK_API_KEY:
        log("info", "跳过 API 密钥启动检查")
        first_valid_key = initial_keys[0] if initial_keys else None
        key_manager._reset_key_stack()
    else:
        key_manager.api_keys = []
        for index, key in enumerate(initial_keys):
            if index > 0:
                await asyncio.sleep(_random.uniform(0.3, 0.8))
            is_valid = await test_api_key(key)
            if is_valid:
                log("info", f"找到第一个有效密钥: {format_key_hex_id(key)}")
                first_valid_key = key
                key_manager.api_keys.append(key)
                key_manager._reset_key_stack()
                keys_to_check_later = initial_keys[index + 1 :]
                break
            else:
                log("warning", f"密钥 {format_key_hex_id(key)} 无效")
                initial_invalid_keys.append(key)

    if not first_valid_key:
        log("error", "启动时未能找到任何有效 API 密钥！")
        keys_to_check_later = []
    else:
        try:
            all_models = await GeminiClient.list_available_models(first_valid_key)
            GeminiClient.AVAILABLE_MODELS = [
                model.replace("models/", "") for model in all_models
            ]
            log("info", f"使用密钥 {format_key_hex_id(first_valid_key)} 加载可用模型成功")
        except Exception as e:
            log(
                "warning",
                f"使用密钥 {format_key_hex_id(first_valid_key)} 加载可用模型失败",
                extra={"error_message": str(e)},
            )

    if not SKIP_CHECK_API_KEY:
        if keys_to_check_later:
            _spawn_background_task(
                check_remaining_keys_async(keys_to_check_later, initial_invalid_keys)
            )
        else:
            total_invalid = _merge_invalid_api_keys(initial_invalid_keys)
            if total_invalid:
                log("info", f"更新初始无效密钥列表完成，总无效密钥数: {total_invalid}")

    init_router(
        key_manager,
        response_cache_manager,
        active_requests_manager,
        SAFETY_SETTINGS,
        SAFETY_SETTINGS_G2,
        first_valid_key,
    )

    init_dashboard_router(
        key_manager,
        response_cache_manager,
        active_requests_manager,
        credential_manager_instance,
    )

    open_browser()


async def _shutdown():
    try:
        await shutdown_scheduler()
    except Exception as e:
        log("error", f"关闭后台调度器失败：{str(e)}")
    try:
        from app.vertex.routes.chat_api import close_cached_openai_clients

        await close_cached_openai_clients()
    except Exception as e:
        log("error", f"关闭 OpenAI 客户端缓存失败：{str(e)}")
    from app.vertex.client_pool import shutdown as shutdown_vertex_clients

    await shutdown_vertex_clients()
    await close_async_client()


# --------------- 异常处理 ---------------


@app.exception_handler(Exception)
async def global_exception_handler(request: Request, exc: Exception):
    """Global exception handler returning a generic 500 without leaking internals."""
    from app.utils import translate_error

    error_message = translate_error(str(exc))
    log(
        "error",
        f"未处理异常：{error_message}",
        extra={"status_code": 500, "error_message": error_message},
    )
    return JSONResponse(
        status_code=500,
        content=ErrorResponse(
            message="Internal Server Error. Please retry later.",
            type="internal_error",
        ).model_dump(),
    )


# --------------- 路由 ---------------

app.include_router(router)
app.include_router(dashboard_router)


@app.get("/health", include_in_schema=False)
async def health_check():
    return {"status": "ok"}


app.mount(
    "/assets",
    StaticFiles(directory=str(BASE_DIR / "templates" / "assets")),
    name="assets",
)

dashboard_path = f"/{settings.DASHBOARD_URL.lstrip('/')}" if settings.DASHBOARD_URL else "/"


@app.api_route(dashboard_path, methods=["GET", "HEAD"])
async def root(request: Request):
    """根路由 - 返回构建好的静态控制台 SPA HTML。"""
    return FileResponse(INDEX_HTML_PATH, media_type="text/html; charset=utf-8")


# --------------- 自动启动浏览器 ---------------
def open_browser():
    """在带桌面环境的本地运行模式下自动打开控制台页面。"""
    if os.name == "posix" and not os.environ.get("DISPLAY"):
        log("info", "检测到无 GUI 环境 (缺少 DISPLAY 环境变量)，跳过打开浏览器。")
        return

    try:
        browser = webbrowser.get()
        if browser:
            target_url = f"http://127.0.0.1:7860{dashboard_path}"
            log("info", f"找到可用浏览器: {browser.name}。准备打开 URL...")
            webbrowser.open(target_url)
            log("info", f"已发送打开浏览器指令: {target_url}")
        else:
            log("warning", "webbrowser.get() 未返回浏览器实例，跳过打开浏览器。")
    except webbrowser.Error:
        log("warning", "系统中未找到可用的浏览器，跳过自动打开。")
    except Exception as e:
        log("error", f"尝试打开浏览器时发生未知错误: {e}")
