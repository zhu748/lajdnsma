"""独立 Vertex 子应用入口（可选的单独部署形态；主 app 不经此挂载）。"""
from contextlib import asynccontextmanager

from fastapi import APIRouter, Depends, FastAPI, HTTPException
from fastapi.middleware.cors import CORSMiddleware
from fastapi.security import HTTPAuthorizationCredentials, HTTPBearer

from app.config import settings
from app.utils.http_client import close_async_client
from app.utils.logging import vertex_log
from app.utils.request_reporting import RequestReportingMiddleware
from app.vertex import client_pool
from app.vertex.auth import validate_api_key
from app.vertex.credentials_manager import CredentialManager
from app.vertex.routes import chat_api, models_api
from app.vertex.vertex_ai_init import init_vertex_ai


@asynccontextmanager
async def lifespan(app):
    await startup_event()
    try:
        yield
    finally:
        await client_pool.shutdown()
        await close_async_client()


app = FastAPI(title="API", lifespan=lifespan)
app.add_middleware(RequestReportingMiddleware)
app.add_middleware(
    CORSMiddleware,
    allow_origins=settings.ALLOWED_ORIGINS if getattr(settings, "ALLOWED_ORIGINS", None) else [],
    allow_credentials=False,
    allow_methods=["GET", "POST", "OPTIONS"],
    allow_headers=["*"],
    expose_headers=["X-Request-Id"],
)

credential_manager = CredentialManager()
app.state.credential_manager = credential_manager

app.include_router(models_api.router)
app.include_router(chat_api.router)

vertex_router = APIRouter(prefix="/vertex")
security = HTTPBearer()


async def startup_event():
    """初始化 Vertex 凭据管理器并预热模型配置缓存（委托 init_vertex_ai 单次完成）。"""
    try:
        if await init_vertex_ai(credential_manager):
            vertex_log("info", "Vertex 凭证与模型配置初始化检查成功")
        else:
            vertex_log("error", "备用 Vertex 客户端初始化失败，后续请求可能不可用")
    except Exception as e:
        vertex_log("error", f"启动时初始化Vertex AI服务出错: {str(e)}")


@app.get("/")
async def root():
    return {"status": "ok"}


@vertex_router.get("/health")
async def health_check(credentials: HTTPAuthorizationCredentials = Depends(security)):
    """Authenticated health check endpoint for standalone Vertex mode."""
    token = credentials.credentials if credentials is not None else ""
    if not validate_api_key(token):
        raise HTTPException(status_code=401, detail="Invalid API key")
    return {"status": "ok"}


@vertex_router.get("/status")
async def status():
    """Public minimal status endpoint."""
    vertex_log("info", "收到服务状态检查请求")
    return {"status": "online"}


# 必须在路由装饰器定义完成后挂载，否则 /vertex/health 与 /vertex/status 不会注册到 app。
app.include_router(vertex_router)
