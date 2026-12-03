"""Раздел «Bot»: проксирование в сервис бота max-gateway (api/max-gateway.v1.yaml).

Просмотр (состояние, статистика, панели, журнал) — роли operator и admin; управление оповещениями
и тестовое сообщение — только роль admin. Каждое изменяющее действие пишется в аудит панели.
"""

from __future__ import annotations

from typing import Annotated, Any

from fastapi import APIRouter, Depends, Query, Request, Response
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


@router.get("/cameras")
def cameras(session: Session, bot: Bot) -> Any:
    """Состояние камер (локальных и облачных)."""
    return _call(bot, session, "GET", "/v1/cameras")


@router.get("/registry")
def registry(session: Session, bot: Bot) -> Any:
    """Реестр камер: что мониторится и что предлагает автопоиск."""
    return _call(bot, session, "GET", "/v1/registry")


class BotRegistryBody(BaseModel):
    """Ручное добавление камеры в реестр."""

    model_config = ConfigDict(extra="forbid")

    kind: str = Field(pattern="^(camera|cloud_camera)$")
    host: str = Field(default="", max_length=253)
    devcode: str = Field(default="", max_length=128)
    label: str = Field(default="", max_length=200)
    site: str = Field(default="", max_length=200)
    entrance: str = Field(default="", max_length=200)
    enabled: bool = True


class BotRegistryUpdate(BaseModel):
    """Изменение записи реестра: включение и метка."""

    model_config = ConfigDict(extra="forbid")

    enabled: bool
    label: str | None = Field(default=None, max_length=200)


@router.post("/registry")
def registry_create(body: BotRegistryBody, session: AdminSession, bot: Bot) -> Any:
    return _call(bot, session, "POST", "/v1/registry", json=body.model_dump(), idempotency_action="registry-create")


@router.post("/registry/discover")
def registry_discover(req: Request, session: AdminSession, bot: Bot, store: StoreDep) -> Any:
    _audit(store, session, req, "bot_registry_discover")
    return _call(bot, session, "POST", "/v1/registry/discover", idempotency_action="registry-discover")


@router.put("/registry/{entry_id}")
def registry_update(
    entry_id: str, body: BotRegistryUpdate, req: Request, session: AdminSession, bot: Bot, store: StoreDep
) -> Any:
    _audit(store, session, req, "bot_registry_update", details=f"{'on' if body.enabled else 'off'} {entry_id}")
    payload: dict[str, Any] = {"enabled": body.enabled}
    if body.label is not None:
        payload["label"] = body.label
    return _call(bot, session, "PUT", f"/v1/registry/{entry_id}", json=payload, idempotency_action="registry-update")


@router.delete("/registry/{entry_id}")
def registry_delete(entry_id: str, req: Request, session: AdminSession, bot: Bot, store: StoreDep) -> Response:
    _audit(store, session, req, "bot_registry_delete", details=entry_id)
    _call(bot, session, "DELETE", f"/v1/registry/{entry_id}", idempotency_action="registry-delete")
    return Response(status_code=204)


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
