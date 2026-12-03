"""Сервис panel: сборка приложения FastAPI и запуск (python -m panel.main)."""

from __future__ import annotations

import contextlib
import sys
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

from types import SimpleNamespace

import uvicorn
from fastapi import FastAPI

from panel import __version__
from panel.accounts import AccountService
from panel.adapters.bot import BotAdapter
from panel.adapters.parking import ParkingAdapter
from panel.adapters.pc_admin import PcAdminAdapter
from panel.adapters.video_source import VideoApiConfig, VideoApiSource
from panel.adapters.video_source import check_config as check_video_config
from panel.api import errors
from panel.api.accounts import router as accounts_router
from panel.api.bot import router as bot_router
from panel.api.middleware import RequestContext
from panel.api.pcadmin import router as pc_admin_router
from panel.api.routes import router
from panel.auth import AuthManager
from panel.config import ConfigError, Settings, load_settings
from panel.intercom_service import IntercomService
from panel.intercom_service import check_transport as check_intercom_transport
from panel.jsonlog import log_event, setup_logging
from panel.store import Store


def create_app(
    settings: Settings,
    store: Store,
    auth: AuthManager,
    parking: ParkingAdapter,
    video: VideoApiSource,
    intercom: IntercomService,
    pc_admin: PcAdminAdapter | None = None,
    accounts: AccountService | None = None,
    bot: BotAdapter | None = None,
) -> FastAPI:
    @asynccontextmanager
    async def lifespan(_: FastAPI) -> AsyncIterator[None]:
        store.log(
            "info",
            "app",
            f"сервис panel v{__version__} запущен "
            f"(сборка {getattr(settings, 'build_version', '') or 'dev'}"
            + (", " + settings.build_date if getattr(settings, "build_date", "") else "")
            + ")",
        )
        try:
            yield
        finally:
            store.close()

    app = FastAPI(
        title="panel",
        version=__version__,
        lifespan=lifespan,
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
    )
    app.state.settings = settings
    app.state.store = store
    app.state.auth = auth
    app.state.parking = parking
    app.state.video = video
    app.state.intercom = intercom
    app.state.pc_admin = pc_admin or PcAdminAdapter(
        base_url=settings.pc_admin_url, token="", timeout=settings.pc_admin_timeout
    )
    app.state.accounts = accounts or AccountService(store, auth)
    app.state.bot = bot or BotAdapter(base_url=settings.bot_url, token="", timeout=settings.bot_timeout)

    errors.install(app)
    app.include_router(router)
    app.include_router(accounts_router)
    app.include_router(pc_admin_router)
    app.include_router(bot_router)
    app.add_middleware(RequestContext)
    return app


def check_startup(settings: Settings) -> list[str]:
    """Проверка конфигурации перед стартом сервиса."""
    errs: list[str] = []
    if not settings.parking_token:
        errs.append("не задан PANEL_PARKING_TOKEN (токен для обращения к parking)")
    v_errs, v_warns = check_video_config(probe=False)
    errs.extend(v_errs)
    for w in v_warns:
        log_event("WARN", w, subsystem="config")
    # Транспорт домофонии проверяем, только когда она включена: в теневом стеке
    # панель в Битрикс24 не ходит, и отсутствие токена шлюза — не ошибка старта.
    if settings.intercom_enabled:
        i_errs, i_warns = check_intercom_transport(probe=False)
        errs.extend(i_errs)
        for w in i_warns:
            log_event("WARN", w, subsystem="config")
    return errs


def main() -> None:
    try:
        settings = load_settings()
    except ConfigError as exc:
        log_event("ERROR", f"панель не запущена: {exc}", subsystem="config")
        sys.exit(2)

    setup_logging(settings.log_level)
    errs = check_startup(settings)
    if errs:
        for e in errs:
            log_event("ERROR", f"панель не запущена: {e}", subsystem="config")
        sys.exit(2)

    store = Store(settings.database)
    auth = AuthManager(store)
    parking = ParkingAdapter(
        base_url=settings.parking_url,
        token=settings.parking_token,
        timeout=settings.parking_timeout,
    )
    video = VideoApiSource(
        VideoApiConfig(
            url=settings.video_access_url,
            token=settings.video_access_token,
            timeout=settings.video_access_timeout,
        )
    )
    ktotam = None
    if settings.ktotam_login and settings.ktotam_password:
        try:
            from panel import intercom_service as _isvc

            _kt = getattr(_isvc, "ic_ktotam", None)
            if _kt is not None:
                ktotam = _kt.KtoTamClient(
                    base_url=settings.ktotam_url,
                    login=settings.ktotam_login,
                    password=settings.ktotam_password,
                    timeout=settings.ktotam_timeout,
                )
        except Exception:
            ktotam = None
    # Настройки шары (SMB) для автобекапов домофонов: значения из .env служат
    # начальными/запасными, рабочие задаются в панели и хранятся в базе.
    share_env = SimpleNamespace(
        host=settings.smb_host, share=settings.smb_share, base=settings.smb_path,
        user=settings.smb_user, password=settings.smb_password, domain=settings.smb_domain,
        port=settings.smb_port, timeout=settings.smb_timeout,
    )
    intercom = IntercomService(
        store=store,
        logs_dir=settings.intercom_logs_dir,
        enabled=settings.intercom_enabled,
        ktotam=ktotam,
        share_env=share_env,
    )
    # Постоянный мониторинг панелей: поднимаем, если был включён (по умолчанию — включён).
    with contextlib.suppress(Exception):
        intercom.monitor_autostart()
    # Автобекап в шару: поднимаем планировщик, если был включён.
    with contextlib.suppress(Exception):
        intercom.backup_share_autostart()

    pc_admin = PcAdminAdapter(
        base_url=settings.pc_admin_url,
        token=settings.pc_admin_token,
        timeout=settings.pc_admin_timeout,
    )
    if not pc_admin.configured:
        log_event("WARN", "не задан PANEL_PC_ADMIN_TOKEN: раздел «Администрирование ПК» недоступен", subsystem="config")

    bot = BotAdapter(
        base_url=settings.bot_url,
        token=settings.bot_token,
        timeout=settings.bot_timeout,
    )
    if not bot.configured:
        log_event("WARN", "не задан PANEL_BOT_TOKEN: раздел «Bot» недоступен", subsystem="config")

    app = create_app(settings, store, auth, parking, video, intercom, pc_admin, bot=bot)
    log_event(
        "INFO",
        "панель слушает",
        subsystem="app",
        addr=f"{settings.host}:{settings.port}",
        db=str(settings.database),
        version=__version__,
    )
    uvicorn.run(app, host=settings.host, port=settings.port, log_config=None, access_log=False)


if __name__ == "__main__":
    main()
