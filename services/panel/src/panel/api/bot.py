"""Раздел «Bot»: проксирование в сервис бота max-gateway (api/max-gateway.v1.yaml).

Просмотр (состояние, статистика, панели, журнал) — роли operator и admin; управление оповещениями
и тестовое сообщение — только роль admin. Каждое изменяющее действие пишется в аудит панели.
"""

from __future__ import annotations

from typing import Annotated, Any

from fastapi import APIRouter, Depends, Query, Request
from pydantic import BaseModel, ConfigDict, Field

from panel.adapters.bot import BotAdapter, BotError
from panel.api.errors import APIProblem
from panel.api.security import get_client_ip, require_admin, require_operator
from panel.auth import UserSession
from panel.jsonlog import get_current_request_id
from panel.store import Store

router = APIRouter(prefix="/api/v1/bot")


def bot_dep(request: Request) -> BotAdapter:
    return request.app.state.bot  # type: ignore[no-any-return]


def store_dep(request: Request) -> Store:
    return request.app.state.store  # type: ignore[no-any-return]


Session = Annotated[UserSession, Depends(require_operator)]
# Управление оповещениями и тестовая отправка — только роль admin.
AdminSession = Annotated[UserSession, Depends(require_admin)]
Bot = Annotated[BotAdapter, Depends(bot_dep)]
StoreDep = Annotated[Store, Depends(store_dep)]


def _call(bot: BotAdapter, session: UserSession, method: str, path: str, **kwargs: Any) -> Any:
    """Вызов max-gateway: ошибка сервиса становится ответом панели с тем же кодом и текстом."""
    try:
        return bot.request(method, path, request_id=get_current_request_id(), **kwargs)
    except BotError as exc:
        headers = {"Retry-After": exc.retry_after} if exc.retry_after else None
        raise APIProblem(exc.status, exc.code, exc.title, exc.detail, headers) from None


def _audit(store: Store, session: UserSession, req: Request, action: str, details: str = "") -> None:
    store.add_audit(
        session.user_login,
        session.role,
        get_client_ip(req),
        action,
        details=details,
        request_id=get_current_request_id(),
    )


class BotAlertsBody(BaseModel):
    """Настройки оповещений в MAX: включение и пороги подтверждения переходов."""

    model_config = ConfigDict(extra="forbid")

    enabled: bool
    # Порог «недоступна» — время молчания в секундах (порог по времени, не по числу проверок): 1 мин–24 ч.
    down_after_seconds: int = Field(ge=60, le=86400)
    confirm_ok: int = Field(ge=1, le=100)


# --- состояние и данные мониторинга ------------------------------------------------------------
@router.get("/status")
def status(session: Session, bot: Bot) -> dict[str, Any]:
    """Сводка о сервисе бота для раздела UI. Отвечает всегда 200: сбой связи — поля available/error."""
    if not bot.configured:
        return {
            "configured": False,
            "available": False,
            "info": None,
            "ready": None,
            "error": "не задан PANEL_BOT_TOKEN",
        }
    try:
        info = _call(bot, session, "GET", "/v1/info")
    except APIProblem as exc:
        return {"configured": True, "available": False, "info": None, "ready": None, "error": str(exc)}
    # Готовность — вспомогательное поле: её сбой не делает сервис «недоступным».
    ready: Any = None
    try:
        ready = _call(bot, session, "GET", "/readyz")
    except APIProblem:
        ready = None
    return {"configured": True, "available": True, "info": info, "ready": ready, "error": None}


@router.get("/stats")
def stats(session: Session, bot: Bot, days: int = Query(default=30, ge=1, le=365)) -> Any:
    return _call(bot, session, "GET", "/v1/alerts/stats", params={"days": days})


@router.get("/domophones")
def domophones(session: Session, bot: Bot) -> Any:
    return _call(bot, session, "GET", "/v1/domophones")


@router.get("/alerts")
def alerts(session: Session, bot: Bot, limit: int = Query(default=100, ge=1, le=500)) -> Any:
    return _call(bot, session, "GET", "/v1/alerts", params={"limit": limit})


@router.put("/alerts")
def set_alerts(body: BotAlertsBody, req: Request, session: AdminSession, bot: Bot, store: StoreDep) -> Any:
    # В аудит панели — только действие и новое состояние; пороги и идентификаторы чата там не бывают.
    _audit(store, session, req, "bot_alerts_update", details="on" if body.enabled else "off")
    return _call(bot, session, "PUT", "/v1/alerts", json=body.model_dump(), idempotency_action="alerts-update")


@router.post("/check")
def run_check(session: Session, bot: Bot) -> Any:
    # Занятый цикл сервис отдаёт как 409 — проходит через BotError как есть.
    return _call(bot, session, "POST", "/v1/checks", idempotency_action="check")


@router.post("/test")
def send_test(req: Request, session: AdminSession, bot: Bot, store: StoreDep) -> Any:
    _audit(store, session, req, "bot_test")
    return _call(bot, session, "POST", "/v1/alerts/test", idempotency_action="test")
