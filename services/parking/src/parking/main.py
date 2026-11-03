"""Сервис parking: сборка приложения FastAPI и запуск (python -m parking.main)."""

from __future__ import annotations

import sys
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

import uvicorn
from fastapi import FastAPI

from parking import __version__
from parking.adapters.b24_client import check_transport
from parking.api import errors
from parking.api.middleware import RequestContext
from parking.api.routes import router, service_router
from parking.config import ConfigError, Settings, caller_tokens, load_settings
from parking.jsonlog import log_event, setup_logging
from parking.service import ParkingService


def create_app(settings: Settings, service: ParkingService, tokens: dict[str, str]) -> FastAPI:
    """Приложение без побочных эффектов при импорте: фоновые службы стартуют в lifespan."""

    @asynccontextmanager
    async def lifespan(_: FastAPI) -> AsyncIterator[None]:
        if settings.background:
            service.start_background()
        service.store.idempotency_cleanup()
        service.store.log("info", "app", "сервис parking запущен (автодобавление выключено)")
        try:
            yield
        finally:
            service.stop()

    app = FastAPI(
        title="parking", version=__version__, lifespan=lifespan, docs_url=None, redoc_url=None, openapi_url=None
    )
    app.state.service = service
    app.state.caller_tokens = tokens
    service.background = settings.background  # type: ignore[attr-defined]
    errors.install(app)
    app.include_router(service_router)
    app.include_router(router)
    app.add_middleware(RequestContext)
    return app


def check_startup(settings: Settings) -> tuple[list[str], dict[str, str]]:
    """Ошибки настройки (сервис не стартует) и токены вызывающих."""
    errs: list[str] = []
    tokens = caller_tokens()
    if "panel" not in tokens:
        errs.append("не задан PARKING_TOKEN_PANEL (токен панели; у панели тот же — PANEL_PARKING_TOKEN)")
    t_errs, t_warns = check_transport()
    for w in t_warns:
        log_event("WARN", w, subsystem="config")
    errs.extend(t_errs)
    return errs, tokens


def main() -> None:
    try:
        settings = load_settings()
    except ConfigError as exc:
        log_event("ERROR", f"сервис не запущен: {exc}", subsystem="config")
        sys.exit(2)
    setup_logging(settings.log_level)
    errs, tokens = check_startup(settings)
    if errs:
        for e in errs:
            log_event("ERROR", f"сервис не запущен: {e}", subsystem="config")
        sys.exit(2)
    service = ParkingService(
        settings.database,
        interval=settings.monitor_interval,
        with_plates=settings.check_with_plates,
        force_dry_run=settings.dry_run,
    )
    app = create_app(settings, service, tokens)
    log_event(
        "INFO",
        "сервис parking слушает",
        subsystem="app",
        addr=f"{settings.host}:{settings.port}",
        db=str(settings.database),
        version=__version__,
    )
    uvicorn.run(app, host=settings.host, port=settings.port, log_config=None, access_log=False)


if __name__ == "__main__":
    main()
