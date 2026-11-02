"""Главная точка входа приложения FastAPI redline-gateway."""

from __future__ import annotations

import logging
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

import uvicorn
from fastapi import FastAPI, Request
from fastapi.exceptions import RequestValidationError
from fastapi.responses import JSONResponse

from redline_gateway.adapters.camera_pool import CameraPool
from redline_gateway.api.errors import APIProblem, problem_response
from redline_gateway.api.routes import router
from redline_gateway.api.security import get_request_id
from redline_gateway.config import (
    Settings,
    load_caller_tokens,
    load_cameras_file,
)
from redline_gateway.jsonlog import configure
from redline_gateway.store.idempotency import IdempotencyStore

logger = logging.getLogger(__name__)


@asynccontextmanager
async def lifespan(app: FastAPI) -> AsyncIterator[None]:
    """Управление жизненным циклом сервиса."""
    settings = getattr(app.state, "settings", None) or Settings()
    configure(settings.log_level)
    settings.validate_startup()

    cameras = getattr(app.state, "cameras", None) or load_cameras_file(settings.cameras_path)
    caller_tokens = getattr(app.state, "caller_tokens", None) or load_caller_tokens()

    store = getattr(app.state, "idempotency_store", None) or IdempotencyStore(settings.db_path)
    pool = getattr(app.state, "camera_pool", None) or CameraPool(settings, cameras)

    from redline_gateway.deployrole import load_deploy_role

    role_res = load_deploy_role()
    app.state.settings = settings
    app.state.caller_tokens = caller_tokens
    app.state.idempotency_store = store
    app.state.camera_pool = pool
    app.state.deploy_role = role_res.role.value

    logger.info(
        "Сервис redline-gateway успешно запущен",
        extra={
            "cameras_count": len(cameras),
            "write_mode": settings.write_mode,
            "port": settings.port,
            "deploy_role": role_res.role.value,
        },
    )
    try:
        yield
    finally:
        logger.info("Остановка сервиса redline-gateway")


def create_app(settings: Settings | None = None) -> FastAPI:
    """Создает и настраивает экземпляр FastAPI."""
    app = FastAPI(
        title="redline-gateway",
        version="1.0.0",
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
        lifespan=lifespan,
    )
    if settings is not None:
        app.state.settings = settings

    app.include_router(router)

    @app.exception_handler(APIProblem)
    async def api_problem_handler(request: Request, exc: APIProblem) -> JSONResponse:
        req_id = get_request_id(request.headers.get("X-Request-ID"))
        return problem_response(
            status_code=exc.status_code,
            code=exc.code,
            title=exc.title,
            detail=exc.detail,
            request_id=req_id,
            headers=exc.headers,
        )

    @app.exception_handler(RequestValidationError)
    async def validation_handler(request: Request, exc: RequestValidationError) -> JSONResponse:
        req_id = get_request_id(request.headers.get("X-Request-ID"))
        return problem_response(
            status_code=400,
            code="validation_failed",
            title="Ошибка валидации запроса",
            detail=str(exc),
            request_id=req_id,
        )

    @app.exception_handler(Exception)
    async def general_handler(request: Request, exc: Exception) -> JSONResponse:
        req_id = get_request_id(request.headers.get("X-Request-ID"))
        logger.error(
            "Непредвиденная ошибка обработки запроса",
            exc_info=exc,
            extra={"request_id": req_id},
        )
        return problem_response(
            status_code=500,
            code="internal",
            title="Внутренняя ошибка сервера",
            detail="Внутренняя ошибка обработки запроса",
            request_id=req_id,
        )

    return app


def main() -> None:
    """Точка запуска uvicorn."""
    settings = Settings()
    configure(settings.log_level)
    settings.validate_startup()
    uvicorn.run(
        "redline_gateway.main:create_app",
        host=settings.host,
        port=settings.port,
        factory=True,
        log_config=None,
    )


if __name__ == "__main__":
    main()
